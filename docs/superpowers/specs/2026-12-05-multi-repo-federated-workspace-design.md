# OpenWiki 多仓架构升级设计规范：Wiki Workspace 联邦检索 + 二级摘要聚合（Plan 3）

**日期：** 2026-12-05（Review 修订版 v2）  
**状态：** 已完成代码级 Review 修订，可进入实施（建议在 Plan 4 引擎写保护落地后实施）  
**关联实施计划：** [`docs/superpowers/plans/2026-12-05-plan3-multi-repo-federated-workspace-and-digest-aggregation.md`](../plans/2026-12-05-plan3-multi-repo-federated-workspace-and-digest-aggregation.md)  
**前置/协同演进：**
- [Plan 1：QA 内存护栏、渐进式保底编译与单机缩容](../plans/2026-12-05-plan1-qa-memory-guardrails-and-downsizing.md)（已实施验证）
- [Plan 2：控制面主备高可用 + 分布式 Build/QA Worker 池](../plans/2026-12-05-plan2-ha-control-plane-and-distributed-workers.md)
- [Plan 4：类 Qoder 单仓自定义 Wiki 与 v0.9.0 每日增量迭代](../plans/2026-12-05-plan4-qoder-custom-wiki-pages-and-v090-daily-incremental.md)（共享 `openwiki/knowledge/` 引擎只读保护与 `builds.build_kind` 遥测枚举）

---

## 1. 现状痛点与 v0.9.0 原生能力评估

### 1.1 现有自建多仓方案（源码软链虚拟 Monorepo）的 4 大瓶颈
当前 [workspace.go](../../../deploy/unit1-orchestrator/internal/project/workspace.go) 与 [projects.go](../../../deploy/unit1-orchestrator/internal/api/projects.go) 采用**“源码软链拼大仓”**模式：将项目下 N 个成员仓库的完整源码软链进 `/data/openwiki/projects/<project_id>/<alias>`，再对整个拼装目录重新执行 `openwiki code --init/--update` 和 `qa-daemon.js`。

该模式在全行 633 仓与多机高可用场景下存在 4 个结构性硬伤：
1. **单机块盘强绑死**：同一项目的所有成员仓源码必须同时挂载在同一台宿主机本地磁盘上，阻碍 Plan 2 的分布式 Worker 拆分。
2. **重复全量扫源码，内存与 Token 暴涨**：每个成员仓明明已经独立编译出了 `openwiki/` 文档，项目级构建还要把几十个仓的原始代码再全扫一遍，极易超时或吃光内存。
3. **跨仓问答冷启动重、检索精度低**：`qa-daemon.js` 在几十个软链大仓目录里盲目 `glob`/`grep` 源码，延迟高且易上下文溢出。
4. **现网输出目录错位隐患**：旧版 `projects.go:608-658` 对 `wsDir` 运行 `openwiki code`（实际写入 `<wsDir>/openwiki/`），却对 `<wsDir>/_project_hub/openwiki/` 执行 `exportGraph` 与 `DeployVisualizer`，导致 AI 聚合产出的文档未能正确发布。

### 1.2 OpenWiki v0.9.0 原生多仓能力（Wiki Workspaces）与源码核查约束
v0.9.0 上游新增了 [wiki-workspaces.ts](../../../src/linking/wiki-workspaces.ts)、[wiki.ts](../../../src/retrieval/wiki.ts) 与 [retrieval-tools.ts](../../../src/integrations/core/retrieval-tools.ts)，确立了**“单仓独立构建 + 逻辑联邦检索”**的新范式，但经逐行核查源码发现 4 条硬性约束必须在 Plan 3 中显式满足：
1. **严格注册表校验**（`wiki-workspaces.ts:991-1446`）：
   - 每个 `workspace.wikis` 必须 **≥ 2 个**有效 Wiki（写入 1 个会触发 `invalidRegistryError()` 令**整份 `wiki-workspaces.json` 报废**）；
   - 每个 `wiki.root` 必须是经 `realpath` 解析后的真实绝对路径（`EvalSymlinks`），且目录内同时存在 **`.git`** 与 **`openwiki/.last-update.json`**；
   - `name` 必须为 `1~80` 字符无控制字符，且 Workspace `name` 必须**大小写不敏感全局唯一**。
2. **双位置参数 API 契约**（`wiki.ts:507, 706`）：`searchWiki(root, { query, workspace, limit })` 与 `readWikiSections(root, { wiki, page, sections })` 均为双参数调用，且章节字段名为 `sections`（非 `anchors`）。
3. **中文检索补丁必需**（`wiki.ts:617, 1059`）：上游 FTS5 使用 `tokenize='porter unicode61'` 且未对中文切词，连续中文会整段索引为单 Token 导致查词 0 命中；Plan 3 需在 `src/retrieval/wiki.ts` 补充 CJK bigram（二元切词）索引与查询分词，同时确保 `/openwiki/knowledge/*.md` 可被只读检索。
4. **边界**：v0.9.0 官方 `WikiWorkspace` 聚焦于跨仓检索 / MCP（`runOpenWikiAgent("chat")` 本身不直接调用 `wiki-workspaces.json`），项目级聚合全景页、静态图谱和项目级 QA 需由二级摘要工作区协同补齐。

---

## 2. 目标架构：去源码软链、统一输出根、双轨协同

Plan 3 彻底废除“源码软链拼大仓”，并将项目工作区输出根统一收口到 **`<wsDir>/openwiki/`**（消除 `<wsDir>/openwiki/` 与 `_project_hub/openwiki/` 分裂），采用 **“v0.9.0 Wiki Workspace 联邦检索 + 二级 Wiki 摘要聚合”** 双轨架构：

```mermaid
flowchart LR
    DB[("MySQL\nprojects / project_repos\nproject_custom_docs / mcp_tokens")] --> Sync["Registry Syncer\n(EvalSymlinks + >=2 wikis校验)"]
    Sync --> Reg["~/.openwiki/wiki-workspaces.json\n(成员仓 + 项目中心 wsDir)"]

    R1["子仓 A\nopenwiki/*.md + .claims"] --> Reg
    RN["子仓 N\nopenwiki/*.md + .claims"] --> Reg
    Hub["项目中心 wsDir\n.git + openwiki/ + openwiki/knowledge/"] --> Reg

    Reg --> Ret["v0.9.0 联邦检索引擎\n(含 CJK bigram 中文分词)\nsearchWiki / readWikiSections"]
    Ret --> MCP["MCP 网关（Token 域鉴权）\nsearch_project_wikis\nread_project_wiki_section"]

    R1 & RN -- "仅同步纯文本 openwiki/*.md\n+ openwiki/knowledge 图片资产\n(零源码软链)" --> Digest["二级摘要工作区\nprojects/<id>/members/<alias>/openwiki/\n+ .git + openwiki/INSTRUCTIONS.md"]
    Digest --> ProjBuild["轻量项目聚合构建\n(<200MB RAM, 2~3min)\n输出至 wsDir/openwiki/"]
    Digest --> ProjQA["项目级 QA\nqa-daemon.js (读 members-manifest.json)"]
    ProjBuild --> Static["项目级静态图谱\n/data/openwiki/static/projects/<id>/"]
```

### 核心设计决策

1. **MySQL → `wiki-workspaces.json` 严格合规同步器（零手工 `openwiki link`）**：
   - 使用 `filepath.EvalSymlinks` 规范真实路径（兼容多盘软链间接层）；
   - 仅注册满足 `.git` + `openwiki/.last-update.json` 且 `role != "ignore"` 的成员仓，同时在项目中心 `<wsDir>` 就绪（具 `.git` 与 `openwiki/.last-update.json`）时将其作为 `proj-hub-<id>` 一并纳入该项目 Workspace（从而让 `search_project_wikis` 同时搜到**成员仓文档 + 项目级自定义知识**）；
   - 严格保证写入 `workspaces` 的每个项目均满足 `len(wikis) >= 2`、名称 ≤ 80 字符且大小写不敏感唯一；仅 1 个就绪仓的项目不写入无效 workspace，查询时由 `FederatedRetriever` 优雅降级为单仓 `searchWiki(root, { query })`。
2. **二级摘要工作区（Digest Workspace）+ 统一输出根 `<wsDir>/openwiki/`**：
   - 清理旧版根级源码软链，执行 `git init`（确保 v0.9.0 CLI 与 `isWikiRepository` 合规），仅拷贝成员仓 `openwiki/*.md` 及 `openwiki/knowledge/` 静态图片资产至 `members/<alias>/openwiki/`，写入 `members-manifest.json`（同时兼容 `qa-daemon.js`）。
   - **修复旧版输出目录分裂**：项目级聚合构建与静态导出统一使用 `<wsDir>/openwiki/`；`digest` 模式跳过仅扫原始代码的 `linker.js`（避免把 `members/` 误判成单一服务节点），改由 AI 聚合基于各子仓 `integrations/*.md` 生成 `<wsDir>/openwiki/architecture/topology.md` 与 `quickstart.md`。
   - **`.openwikiignore` 不屏蔽人工知识**：仅忽略 `.git/` 与 `node_modules/`，确保 AI 聚合可读取参考 `<wsDir>/openwiki/knowledge/*`；AI 写保护由 v0.9.0 引擎层（`paths.ts` 将 `/openwiki/knowledge/` 排除出 `isGroundedWikiPage`，与 Plan 4 共享）从根源强制执行。
   - **项目专属提示词直通 `INSTRUCTIONS.md`**：将 `projects.custom_prompt` 与成员角色清单写入 `<wsDir>/openwiki/INSTRUCTIONS.md`（v0.9.0 原生 `view.wikiGoal`），彻底废除无效环境变量假设。
3. **v0.9.0 中文检索增强 + 零 LLM MCP 工具**：
   - 在 `src/retrieval/wiki.ts` 为 SQLite FTS5 增加 CJK bigram 切词，并开放 `/openwiki/knowledge/*.md` 只读检索；
   - 通过轻量 Node 桥接脚本 `scripts/federated-retrieval.mjs` 按正确双参数签名调用 `searchWiki` / `readWikiSections`，向 MCP 暴露 `search_project_wikis` 与 `read_project_wiki_section`。
4. **项目级 QA (`qa-daemon.js`) 轻量适配**：
   - 改造 `qa-daemon.js` 优先读取 `members-manifest.json`（回退兼容旧 `.project-meta.json`），将提示词路径指向 `members/<alias>/openwiki/` 与 `openwiki/knowledge/`，在 150~200MB 内存内完成跨仓问答。
5. **零风险灰度切换与一键回退**：
   - 全局默认 `PROJECT_WORKSPACE_MODE=digest`（单项目可覆盖 `digest` | `symlink`），支持一键回退旧软链模式。

---

## 3. 历史数据兼容与平滑迁移策略

- **MySQL 零停机增量演进**：现有 `projects`、`project_repos`、`project_qa_sessions`、`builds` 表保持向后兼容；新增列由 `sqlite.go` `migrate()` 幂等执行（忽略 MySQL Error 1060），新表联合唯一索引列收紧为 `VARCHAR(191)` 兼容 MySQL 5.7 `utf8mb4` 索引长度上限。
- **启动自动生成联邦注册表**：Orchestrator 启动完成后自动扫描存量项目与就绪成员仓，生成合规的 `~/.openwiki/wiki-workspaces.json`，**历史项目升级后零重跑即可立刻支持 v0.9.0 联邦检索**。
- **磁盘目录惰性无损迁移**：
  - 历史上已发布的 `/data/openwiki/static/projects/<id>/` 静态图谱原样保留可读；
  - 首次运行 `PrepareDigestWorkspace` 时自动移除根目录遗留源码软链，并将历史 `_project_hub/openwiki/knowledge/*` 惰性拷贝至 `<wsDir>/openwiki/knowledge/`（不删旧目录，防止数据丢失）。

---

## 4. 多仓自定义知识 MD 维护与 AI 只读红线

完整打通并保留 3 类自定义知识来源，统一受引擎层写保护：

1. **单仓自带专题知识**（子仓 `openwiki/knowledge/*`）：`PrepareDigestWorkspace` 同步拷贝 `.md` 及静态图片资产（`.png/.jpg/.jpeg/.gif/.svg/.webp/.pdf`）至 `members/<alias>/openwiki/knowledge/`。
2. **项目级架构述评**（`projects.architecture_md`）：由域组长在后管维护，落盘至 `<wsDir>/openwiki/knowledge/architecture.md`。
3. **项目级跨仓自定义知识 MD**（跨系统业务规则、联调契约、SOP 等），双入口统一落盘到 `<wsDir>/openwiki/knowledge/`：
   - **入口 A（GitOps，推荐多人审校）**：项目配置 `knowledge_git_url` + `knowledge_branch`（或将某一成员仓 `role` 标记为 `knowledge`），拉取后经 `IngestKnowledgeDocs` 汇入 `<wsDir>/openwiki/knowledge/`。
   - **入口 B（后管 Web 直传/在线编辑）**：新增 `project_custom_docs` 表与 CRUD 接口，保存后触发 **`BuildModeKnowledgeOnly`（0 LLM Token，2 秒刷新静态图谱并确保 `openwiki/.last-update.json` 存在，同步进 `wiki-workspaces.json`，立即可被 `search_project_wikis` 搜到）**。
- **引擎级写保护红线**：与 Plan 4 共享 `src/claims/brains/code/paths.ts` 保护规则（`/openwiki/knowledge/` 排除出 AI 可写与 Claims 托管区）+ 构建后完整性校验；AI 聚合仅可读参考，绝不可改写、删除，且不会破坏 v0.9.0 的 `noop` 基线覆盖检查。

---

## 5. 静态知识 vs 动态知识分层与保鲜机制

| 分层 | 范围 | 所有权 | 更新触发 | 保鲜机制 |
|---|---|---|---|---|
| **静态知识（人工权威层）** | ① 单仓 `openwiki/knowledge/*`<br>② 项目 `<wsDir>/openwiki/knowledge/architecture.md`<br>③ 项目 `<wsDir>/openwiki/knowledge/*` | **人工拥有（引擎强制 AI 只读不可写）** | 人工改 Git 文档或在后管提交编辑（`knowledge-only` 秒级刷新静态页） | 表字段记录 `owner`、`reviewed_at`、`review_cycle_days`（默认 90 天，与 Plan 4 `repo_custom_pages` 完全统一）；超期或关联核心仓发生重大代码变更时，后管标黄提醒人工复核 |
| **动态知识（代码驱动层）** | ① 单仓 `quickstart.md`、`architecture/*`、`concepts/*`、`workflows/*`、`integrations/*`、`operations/*` + `.claims/*`<br>② 项目 `<wsDir>/openwiki/quickstart.md`、`architecture/topology.md` 与 AI 聚合全景页 | **AI 生成（代码即真源）** | 代码变更触发 Git diff 或 v0.9.0 `.claims` 证据失效时自动增量更新 | 依赖 Git HEAD + `.claims` 文件行号指纹自动保鲜，无变更 0-token 跳过 |

---

## 6. 权限控制设计（RBAC + 可见性 + 全链路堵漏）

针对 Review 识别出的 4 条权限旁路，形成端到端闭环鉴权：

1. **管理维护权限**：沿用 Portal RBAC（`super_admin` 全局管理；`group_leader` 仅管理授权 `business_domain` 下的项目、自定义知识与配置），透传 HMAC 头给 Orchestrator 二次校验；新增配置项 `ORCHESTRATOR_REQUIRE_HMAC=true|false`（生产建议开启，禁止非受信外部直连默认提权为 `super_admin`）。
2. **项目可见性与 Nginx 静态/QA 堵漏**：
   - `projects` 新增 `visibility` 字段（`public` 全行可读，默认；`domain` 仅授权业务域用户可读）。
   - **封堵 `/wiki/projects/` 静态直出旁路**：在 `deploy/nginx.conf` 对 `location ^~ /wiki/projects/` 接入 Portal `auth_request /portal/internal/project-auth`（`public` 项目 200 零感知放行，`domain` 项目校验当前登录用户 `AuthorizedDomains`）；
   - **封堵 `/qa/` 直连旁路**：将 `/qa/` 经由 Portal 鉴权代理（透传 HMAC 身份头），Orchestrator `handleChat` 对项目问答校验 `AuthorizeProjectAccess`。
3. **MCP 网关全工具鉴权 + Token 生命周期管理**：
   - 新增 `mcp_tokens` 表与 **Token 管理 API / 后管界面**（`GET/POST/DELETE /api/mcp/tokens`，支持管理员按域签发、查看与吊销），支持 `MCP_AUTH_REQUIRED=true|false` 灰度开启。
   - **全工具覆盖（杜绝旁路）**：`list_projects`、`list_repositories`（过滤受限项目）、`ask_project`、`ask_repository`（fallback 到项目时）、`search_project_wikis`、`read_project_wiki_section` 均执行 `AuthorizeProjectAccess(caller, project)`，且 `read_project_wiki_section` 严格校验 `wiki_id` 归属该授权项目。
   - **修复 Legacy SSE 上下文丢失**：`HandleLegacyMessages` 异步 goroutine 必须透传调用者 `CallerIdentity`（不可裸传 `context.Background()`）。

---

## 7. 全局默认 + 单项目自定义配置

- **全局热配置（`system_settings` + 后管系统设置）**：
  - `project_workspace_mode`：`digest`（默认）/ `symlink`
  - `project_auto_aggregate`：是否允许批跑/单仓更新后自动触发项目聚合（默认 `true`）
- **单项目自定义覆盖（`projects` 扩展列 + Portal `PortalProject` 全字段透传 + 后管项目编辑弹窗）**：
  - `workspace_mode`：空值继承全局，可单项目指定 `digest` 或 `symlink`
  - `visibility`：`public` / `domain`
  - `knowledge_git_url` / `knowledge_branch`：项目级自定义知识 Git 源
  - `custom_prompt`：项目专属聚合指导提示词（自动写入 `<wsDir>/openwiki/INSTRUCTIONS.md`）
  - 成员仓 `role` 支持 `core` / `gateway` / `service` / `knowledge` / `ignore`（`ignore` 同时在注册表与摘要工作区中被跳过降噪，`knowledge` 作为项目静态知识源）

---

## 8. 多仓与单仓的联动更新时机（`digest_hash` 防抖）

1. **联邦检索 & 跨仓问答（`search_project_wikis` / `ask_project`）—— 实时跟随（零延迟、0 Token）**：
   - 底层直接读取各成员仓最新的 `openwiki/` 与 `.claims`，任意成员仓构建完成自动触发一次轻量的 `SyncAllProjectWorkspacesRegistry()` 即刻生效。
2. **项目级聚合总览与静态图谱（`<wsDir>/openwiki/`）—— 指纹防抖 + 4 种触发时机**：
   - `PrepareDigestWorkspace` 对所有有效成员仓 `openwiki/*.md` 及项目静态知识计算确定性 SHA-256 指纹 **`last_digest_hash`** 存入 `projects` 表。
   - **时机 ① 夜间批跑汇总触发**：修复 `handleBatchCompletedProjects`，仅收集 `completed`/`success`（**排除 `skipped`**）且实际改写了文档（`pages_updated > 0` 或 `knowledge_only`）的成员仓，非强制构建前比对 `digest_hash == proj.LastDigestHash`，一致则 0-token 跳过；
   - **时机 ② 单仓 Cron 每日更新联动（补齐缺口）**：单仓 Cron 实际完成更新后标记所属项目为 `digest_dirty`；每日凌晨 `05:30`（错开单仓 `01:00~05:00` 错峰窗）由统一汇总定时器按 `digest_hash` 防抖批量聚合受影响项目；
   - **时机 ③ 静态自定义知识变更（即时秒级）**：后管编辑 `architecture_md` 或增删改 `project_custom_docs` 时，自动触发 `BuildModeKnowledgeOnly` 秒级刷新静态图谱与注册表（`build_kind="project_knowledge_only"`，0 LLM Token）；
   - **时机 ④ 人工手工触发**：域组长在后管点击「立即构建」强制重算（`build_kind="project_digest"`）。
