# OpenWiki 双态知识架构设计规范（开发态动态知识 vs 维护态静态组织资产）

- **日期**：2026-12-06
- **状态**：已评审确认（Approved · 含 P0/P1/P2 Review 修订）
- **适用模块**：`deploy/unit1-orchestrator`、`deploy/unit2-portal`、`deploy/schema.sql`

---

## 1. 背景与核心设计原则

企业多仓代码知识库中存在两类生命周期截然不同的知识：

1. **🔵 动态知识（开发态 · Dev-State）**：由 OpenWiki 调度任务扫描代码仓库自动生成的“活知识”（模块说明、调用图、代码摘要、多仓聚合文档、AI 专题页）。特点是**高频、自动、跟随代码演进**，只要调度任务扫描发现代码变更即自动更新，无需人工审批阻断。
2. **🟣 静态知识（维护态 · Governance-State）**：经过人工审核背书的组织级权威资产（核心业务规则、架构红线、ADR、清算/合规制度、跨系统契约、运维 SOP）。特点是**低频、权威、AI 绝对只读**，只能由人工审核发布或保鲜确认。

**四条架构红线**：
- **全局共享，不再逐仓配置**：全平台仅需在全局系统配置中配置 **1 个静态知识库共享 Git 仓** 和 **1 个可选动态知识库共享 Git 仓**，按约定目录自动路由映射到全行所有单仓与多仓项目（仅极少数遗留项目保留折叠式覆盖逃生舱）。
- **物理隔离，双仓双界面**：动态产物与静态资产分属两个独立 Git 仓与两套独立界面（开发态工作台 `workspace.html` + 维护态治理工作台 `governance.html`），机器自动提交绝不污染组织资产 Git 历史。
- **单向受控驱动**：动态知识变更只能作为**触发条件之一**，驱动关联的静态知识进入 `needs_review`（待人工复核）状态并提供动态 Diff 依据，**绝不允许 AI 或构建任务直接覆盖静态资产正文**。
- **消费融合，权威优先 & MCP 免 Token 开放**：阅读、联邦检索、Ask AI 与 MCP（免 Token 全员开放）同时消费两层知识，显式标注 `knowledge_tier`，当代码实现与静态红线存在差异时在回答中明确提示。

---

## 2. 双全局 Git 仓库拓扑、目录编码与零扇出约定

### 2.1 全局配置项（存储于 `system_settings` 表）

| 配置键 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `static_knowledge_git_url` | string | `""` | 🟣 全局静态知识库共享 Git 仓库地址（维护态真相源） |
| `static_knowledge_git_branch` | string | `"main"` | 静态仓分支 |
| `static_knowledge_sync_interval_min` | int | `10` | 内网主力：定时 `git fetch` 轻探测间隔（分钟，HEAD 未变零开销） |
| `static_knowledge_webhook_secret` | string | `""` | 可选 Webhook 密钥（兼容 `X-Gitlab-Token` 与 `X-Hub-Signature-256`） |
| `dynamic_knowledge_git_enabled` | bool | `false` | 🔵 是否开启全局动态知识 Git 仓自动归档（可选开关） |
| `dynamic_knowledge_git_url` | string | `""` | 全局动态知识库共享 Git 仓库地址（开发态自动归档仓） |
| `dynamic_knowledge_git_branch` | string | `"main"` | 动态仓分支 |

> **认证复用与密钥脱敏**：两个共享 Git 仓库均自动复用全局统一 Git 认证凭据（`git_credentials`）；需在 `internal/scheduler/git.go` 中补充带凭据注入与 `RedactGitSecrets` 脱敏的 `GitPullRebase`、`GitCommitAndPush`、空仓库首次初始化（`git init -b <branch>`）及连通性探测能力。
> **高级覆盖（逃生舱）**：已有 `repos.knowledge_git_url` / `projects.knowledge_git_url` 保留为高级覆盖项，在前端折叠收起，默认留空自动继承全局共享仓。

### 2.2 本地镜像、多段 `repo_id` 编码与防扇出风暴

- **静态仓本地镜像**：`/data/openwiki/knowledge-repos/static-hub/`（进程级 `sync.Mutex` 独占写锁）
- **全局公共静态工作区（零扇出设计）**：`/data/openwiki/knowledge-repos/global-static/`（`global/` 独立作为全行共享只读静态空间，直接供阅读器、联邦检索、Ask AI 与 MCP 读取，**绝不物理复制 500 份到每个单仓**，修改 `global/` 仅刷新 1 个全局索引，彻底避免 500 仓扇出风暴）
- **动态仓本地镜像**：`/data/openwiki/knowledge-repos/dynamic-hub/`（单协程 `DynamicGitPublisher` 独占写入）

**多段式 `repo_id` 编码规范（消除目录切分歧义）**：
- 为兼容形如 `bxbank/DEO/xone-auth` 的多段 `repo_id`，在双 Git 仓的 `repos/` 目录下统一采用 `EncodeRepoScopeKey(repoID)`：将 `/` 编码为 `__`（如 `bxbank__DEO__xone-auth`），保证 `repos/<encoded_repo_id>/` 恒为单层目录，正反向解析 100% 确定无歧义。

```text
🟣 openwiki-static-knowledge (全局静态共享仓)
├── global/                             # 全行级组织静态资产（独立全局索引，零扇出）
│   ├── architecture-guardrails.md
│   └── _assets/
├── repos/
│   └── <encoded_repo_id>/              # 单仓级静态资产（如 bxbank__DEO__xone-auth/rules/clearing.md）
└── projects/
    └── <project_id>/                   # 多仓项目级跨仓静态资产（联调契约、ADR、SOP）

🔵 openwiki-dynamic-wiki (全局动态归档仓，可选开启)
├── repos/
│   └── <encoded_repo_id>/              # OpenWiki 每次构建产出的动态 Markdown 与 .last-update.json
└── projects/
    └── <project_id>/                   # 多仓 Digest 聚合产出的动态架构 Wiki
```

**物化路径隔离与镜像清理（消除幽灵文档）**：
- 代码仓内置目录 `doc/knowledge/` 或 `docs/` → 物化至 `openwiki/knowledge/in-repo/`（向后兼容）；
- 全局静态仓 `repos/<encoded_repo_id>/`（或 `projects/<project_id>/`）→ **镜像同步**至 `openwiki/knowledge/org-static/`（源仓已删除/重命名的旧文件同步清理，绝不触碰 `in-repo/`）；
- 同步扫描索引时，对磁盘已消失的 `static_knowledge_docs` 记录执行软删/清理，并将关联未关闭的 `static_review_tasks` 自动置为 `dismissed`。

---

## 3. 静态知识标准化 Frontmatter 治理契约

静态共享仓中的每篇 `.md` 文档支持标准 YAML Frontmatter；若外部 PR 或批量上传的文件未写 Frontmatter，系统解析与发布时自动补齐默认值：

```yaml
---
title: 资金清算核心红线与状态机
owner: zhangsan
status: approved                   # approved | needs_review | stale
review_cycle_days: 90              # 定期保鲜周期（天），默认 90
last_reviewed_at: 2026-12-06       # 最近人工审校/保鲜日期
watch_mode: auto                   # strict | auto | off（防告警风暴开关）
watch_repos: [pay-core, ledger-svc]
watch_paths: ["src/clearing/**", "api/settle/**"]
watch_dynamic_docs: ["architecture.md", "clearing-flow.md"]
---
```

---

## 4. 核心工作流与软件设计图

### 4.1 开发态（动态知识）全自动构建与漂移触发流水线

```mermaid
sequenceDiagram
    autonumber
    participant Code as 业务代码仓
    participant Pipe as BuildPipeline
    participant SMat as StaticMaterializer
    participant CLI as OpenWiki CLI
    participant DPub as DynamicGitPublisher
    participant DGit as 🔵 动态知识 Git 仓
    participant Drift as DriftTriggerEngine
    participant DB as static_review_tasks

    Code->>Pipe: 定时扫描 / 手动触发 / 批跑 Slot
    Pipe->>Pipe: TryFastSkip & GitDiff (提取 changed_files 与 Commit 范围)
    alt 源码无变更且静态无变更
        Pipe-->>Pipe: 0-Token 快速跳过
    else 源码发生变更 (BuildModeFull)
        Pipe->>SMat: 从本地 static-hub 镜像同步 repos/encoded_id 到 openwiki/knowledge/org-static/
        SMat-->>Pipe: 同步完成并记录 SHA-256 基线
        Pipe->>CLI: 增量扫描生成动态 Wiki + 图谱 (静态区只读)
        CLI-->>Pipe: 产出动态产物与 PagesUpdated 统计
        Pipe->>Pipe: VerifyStaticKnowledgeIntegrity (静态资产零篡改校验)
        Pipe->>Pipe: 发布静态站 + MarkProjectsDigestDirtyByRepo
        opt 开启了动态知识 Git 仓 (dynamic_knowledge_git_enabled=true)
            Pipe->>DPub: 投递异步 PublishEvent (非阻塞)
            DPub->>DGit: 单协程 5s 合并批处理: pull --rebase -> copy -> commit -> push
            DGit-->>DPub: 提取动态 Markdown Diff 摘要 (裁剪 <= 16KB)
        end
        Pipe->>Drift: 触发 EvaluateDrift(target, commit, changed_files, diff)
        Drift->>DB: 按 watch_mode 匹配静态文档 -> 标为 needs_review 并合并落库复核任务
    end
```

**并发推送防冲突机制（`DynamicGitPublisher`）**：
- 批跑并发可达 1~100 Slots；构建完成仅向进程内有界 channel 投递 `PublishEvent`，主构建流水线立即返回，不受远端 Git 网络抖动影响。
- 单后台协程以 5 秒防抖窗口合并多个已完成仓库的产物，执行一次 `git pull --rebase` → 拷贝变更 Markdown → `git commit` → `git push`；推送失败按指数退避重试（最多 3 次）并记录脱敏告警日志。

### 4.2 动态变更 → 静态资产漂移触发引擎（`DriftTriggerEngine`）

**三层降噪策略与安全限额**：
1. `watch_mode == "off"`：跳过动态触发，仅参与定期保鲜巡检。
2. `watch_mode == "strict"`：仅当 `changed_files` 命中 `watch_paths`（glob）或更新的动态页命中 `watch_dynamic_docs` 时触发。
3. `watch_mode == "auto"`（默认）：若声明了 `watch_paths`/`watch_dynamic_docs` 按精确规则匹配；否则仅当归属 `repo_id`（或项目成员仓）在本次动态构建中实际更新了动态页面（`PagesUpdated > 0`）时触发。
4. **任务合并去重**：同一 `doc_id` 已存在 `state='open'` 的动态触发任务时，追加最新 `trigger_commit` 与裁剪后 `dynamic_diff_excerpt`（上限 **16 KB**），不重复创建多条未处理任务。
5. **可选 AI 参谋（按需触发）**：审校者点击「生成修订建议草稿」时才调用 LLM 输出非破坏性建议草稿，绝不自动改写正文。

### 4.3 维护态（静态知识）双向 GitOps、分级权限与防回环流程

**严格的 RBAC 权限矩阵**：
- **Portal 强制登录 Guard**：在 `deploy/unit2-portal/internal/api/router.go` 为 `/api/knowledge/*`（除 `/api/knowledge/static/webhook`）增加强制 Session 拦截，防止未登录请求透传到 Orchestrator 触发非 HMAC 模式的默认 `super_admin` 回退！
- **`scope_type == "global"`（全行红线资产）**：仅 `super_admin` 可直接发布或审批；`group_leader` 与普通成员提交一律进入待审队列，由 `super_admin` 审批入仓。
- **`scope_type == "repo"` / `"project"`**：`super_admin` 全局可直接发布/审批；`group_leader` **仅对其 `authorized_domains` 授权业务域内**的仓库/项目可直接发布与审批（跨域提交降级进待审队列，跨域审批返回 403）；普通成员提交进入待审队列。
- **上传安全限额**：单文件上限 `2 MB`，单次批量上传上限 `100` 篇，严格拦截路径穿越（`..` 与绝对路径）。
- **防 Webhook 回环（Self-Push Loop）**：`StaticGitOpsManager` 缓存 `lastPublishedSHA`，Webhook 回调比对 `after == 本地已物化 HEAD` 时直接幂等返回 `200 skipped`。

```mermaid
flowchart TD
    subgraph WEB["维护态工作台 (governance.html)"]
        W1["新建/编辑静态文档 或 批量多文件/目录上传 (<=2MB/篇, <=100篇/批)"]
        W2{"RBAC 权限判定?"}
        W3["写入 static_change_requests (pending)"]
        W4["授权审批人审校 Diff (global仅超管, 域内含group_leader)"]
        W5{"审核结论?"}
        W6["标记 rejected 并记录批注"]
    end

    subgraph DRIFT["保鲜与漂移复核台"]
        D1["打开 needs_review / stale 任务"]
        D2["左右对照: 静态原文 vs 动态变更 Diff (<=16KB)"]
        D3{"人工决策?"}
        D4["一键确认保鲜 (刷新 last_reviewed_at)"]
        D5["在线修订正文"]
    end

    subgraph EXT["外部 Git 原生 PR"]
        G1["研发在 GitLab/GitHub 提 PR 合并至 main"]
        G2["定时 fetch 轻探测 / Webhook (独立Secret校验 + 防回环)"]
    end

    subgraph OPS["StaticGitOpsManager (sync.Mutex 独占写)"]
        S1["git pull --rebase (空白仓自动初始化分支)"]
        S2{"合并冲突?"}
        S3["git rebase --abort 保持干净, 标记 conflict 提示重试"]
        S4["写入文件 & 更新 Frontmatter -> git commit & push (记录 lastPublishedSHA)"]
        S5["diff 计算受影响的 global / repos / projects 并镜像清理已删文档"]
        S6["global刷全局索引(零扇出); repo/project触发 BuildModeKnowledgeOnly (0-Token)"]
    end

    W1 --> W2
    W2 -->|"普通成员 / 跨域 / 非超管改global"| W3 --> W4 --> W5
    W2 -->|"super_admin 或 域内 group_leader"| S1
    W5 -->|"驳回"| W6
    W5 -->|"批准"| S1

    D1 --> D2 --> D3
    D3 -->|"确认依然有效"| D4 --> S1
    D3 -->|"需要修订"| D5 --> W2

    S1 --> S2
    S2 -->|"是"| S3
    S2 -->|"否"| S4 --> S5 --> S6

    G1 --> G2 --> S5
```

### 4.4 静态知识资产状态机

```mermaid
stateDiagram-v2
    [*] --> pending_review : 非直接发布权限成员提交编辑/批量上传
    [*] --> approved : 授权管理员直接发布 或 外部 Git PR 合并拉取
    pending_review --> approved : 授权审批人批准 (Commit & Push 静态仓)
    pending_review --> rejected : 审批驳回

    approved --> needs_review : 触发1 - 动态知识变更命中监听规则
    approved --> stale : 触发2 - 超过 review_cycle_days 未保鲜
    approved --> pending_review : 触发3 - 普通成员发起修订

    needs_review --> approved : 授权管理员一键确认保鲜 或 修订直发
    needs_review --> pending_review : 普通成员对照 Diff 修订提审

    stale --> approved : 人工巡检一键保鲜 或 管理员修订发布
    approved --> deleted : 外部 Git PR 或维护态删除文档 (镜像清理 + 关闭 open 任务)
```

---

## 5. 数据模型设计（MySQL 兼容增量 DDL）

与现有 [sqlite.go](file:///Users/bigc/openwiki/deploy/unit1-orchestrator/internal/db/sqlite.go) 保持 100% MySQL 严格模式兼容（`INT AUTO_INCREMENT PRIMARY KEY`、`TEXT` 列不设 `DEFAULT` 值，由 Go 层兜底空串/`[]`）：

```sql
CREATE TABLE IF NOT EXISTS static_knowledge_docs (
    id VARCHAR(128) PRIMARY KEY,
    scope_type VARCHAR(32) NOT NULL,           -- global | repo | project
    scope_id VARCHAR(191) NOT NULL DEFAULT '', -- '' | repo_id | project_id
    rel_path VARCHAR(512) NOT NULL,            -- e.g. rules/clearing.md
    title VARCHAR(255) NOT NULL DEFAULT '',
    owner VARCHAR(128) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'approved', -- approved | needs_review | stale
    review_cycle_days INT NOT NULL DEFAULT 90,
    last_reviewed_at VARCHAR(64) NOT NULL DEFAULT '',
    watch_mode VARCHAR(16) NOT NULL DEFAULT 'auto', -- strict | auto | off
    watch_repos_json TEXT,
    watch_paths_json TEXT,
    watch_dynamic_docs_json TEXT,
    git_commit_sha VARCHAR(64) NOT NULL DEFAULT '',
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    INDEX idx_static_docs_scope (scope_type, scope_id),
    INDEX idx_static_docs_status (status)
);

CREATE TABLE IF NOT EXISTS static_review_tasks (
    id INT AUTO_INCREMENT PRIMARY KEY,
    doc_id VARCHAR(128) NOT NULL,
    trigger_type VARCHAR(32) NOT NULL,         -- dynamic_update | cycle_expired | manual
    trigger_repo_id VARCHAR(191) NOT NULL DEFAULT '',
    trigger_commit VARCHAR(64) NOT NULL DEFAULT '',
    changed_files_json TEXT,
    dynamic_diff_excerpt MEDIUMTEXT,           -- 裁剪上限 16KB
    state VARCHAR(32) NOT NULL DEFAULT 'open', -- open | confirmed | revised | dismissed
    resolved_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    resolved_at DATETIME NULL,
    INDEX idx_review_tasks_doc_state (doc_id, state),
    INDEX idx_review_tasks_state (state)
);

CREATE TABLE IF NOT EXISTS static_change_requests (
    id INT AUTO_INCREMENT PRIMARY KEY,
    scope_type VARCHAR(32) NOT NULL,           -- global | repo | project
    scope_id VARCHAR(191) NOT NULL DEFAULT '',
    title VARCHAR(255) NOT NULL DEFAULT '',
    submitter VARCHAR(128) NOT NULL DEFAULT '',
    files_json MEDIUMTEXT NOT NULL,            -- [{rel_path, content, action: upsert|delete, frontmatter}]
    commit_message VARCHAR(512) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'pending', -- pending | approved | rejected | conflict
    reviewer VARCHAR(128) NOT NULL DEFAULT '',
    review_comment TEXT,
    published_commit_sha VARCHAR(64) NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    reviewed_at DATETIME NULL,
    INDEX idx_change_req_status (status),
    INDEX idx_change_req_scope (scope_type, scope_id)
);
```

---

## 6. REST API 与 Webhook 契约

| 方法与路径 | Portal/后端鉴权 | 用途 |
| :--- | :--- | :--- |
| `GET /api/knowledge/repos-config` | 登录用户（Portal Guard） | 获取全局静态仓 + 动态仓配置及最近同步状态（敏感信息脱敏） |
| `PUT /api/knowledge/repos-config` | `super_admin` | 保存全局静态仓/动态仓地址、分支、周期、Webhook 密钥与开关 |
| `POST /api/knowledge/repos-config/test` | `super_admin` | 测试静态仓/动态仓的 Git 连通性与读写权限 |
| `POST /api/knowledge/static/sync` | `super_admin` / `group_leader` | 手动触发全局静态仓 `git pull`、镜像清理、索引同步与受影响目标刷新 |
| `POST /api/knowledge/static/webhook` | 独立 `static_knowledge_webhook_secret` | 接收 GitLab/GitHub Push Webhook，防回环校验后实时增量刷新 |
| `GET /api/knowledge/static/docs` | 登录用户 | 查询静态资产树（按 `scope_type`/`scope_id`/`status` 筛选） |
| `GET /api/knowledge/static/doc` | 登录用户 | 读取单篇静态文档正文、Frontmatter 与关联动态变更记录 |
| `POST /api/knowledge/static/publish` | 登录用户（按域与 `global` 分级） | 单篇/批量上传（≤2MB/篇，≤100篇/批）：授权管理员直接 Commit & Push；其余写 `static_change_requests` |
| `GET /api/knowledge/static/changes` | 登录用户 | 查询待审/历史变更单 |
| `POST /api/knowledge/static/changes/{id}/approve` | `super_admin` 或同域 `group_leader`（`global` 仅超管） | 批准变更单并 Commit & Push 至静态仓 |
| `POST /api/knowledge/static/changes/{id}/reject` | 同上 | 驳回变更单并记录批注 |
| `GET /api/knowledge/static/reviews` | 登录用户 | 查询待复核与保鲜队列（`needs_review` / `stale`） |
| `POST /api/knowledge/static/reviews/{id}/confirm` | `super_admin` 或同域 `group_leader`（`global` 仅超管） | 一键确认保鲜：更新 Frontmatter `last_reviewed_at` 并 Commit & Push |
| `POST /api/knowledge/static/reviews/{id}/suggest` | 登录用户 | 按需调用 LLM 基于「静态原文 + 动态 Diff」生成修订建议草稿（不落盘） |
| `POST /api/knowledge/static/migrate-legacy` | `super_admin` | 一键将旧表 `repo_custom_pages (human_static)` 与 `project_custom_docs` 导出提交至静态共享仓 |

---

## 7. 两套前端界面设计与旧入口清理策略

### 7.1 顶部一级模式导航
1. **🔵 开发态工作台（`workspace.html`）**：
   - Tab 1：沉浸式阅读器 + Ask AI（展示 `🟣 静态权威` / `🔵 动态扫描` 分层徽章）
   - Tab 2：知识中心 & ⌘K 联邦检索（含全行 `global/` 静态红线层）
   - Tab 3：自定义 AI 专题页 & Scope 范围体检
   - Tab 4（**替换旧逐仓 Git 表单**）：**📊 动态演化流水 & 维护态直达入口**（查看近期动态扫描构建与触发的静态复核提醒，并提供直达 `governance.html` 按钮）
2. **🟣 维护态工作台（新增独立页面 `governance.html` + `js/governance.js`）**：
   - 视图 1：**组织资产树与批量导入**（按 `全局 global` / `单仓 repos` / `多仓项目 projects` 浏览，在线编辑器 + Frontmatter 规则表单 + 多文件/目录批量上传；按当前角色自动切换「🚀 直接发布入仓」或「📨 提交审核」）
   - 视图 2：**保鲜与漂移复核台**（`needs_review` / `stale` 列表 + 左右对照「静态原文 vs 动态变更 Diff」+「一键保鲜」「AI 建议草稿」「修订发布」）
   - 视图 3：**审校发布队列**（审批成员提交单，逐文件查看变更并一键批准入仓或驳回）
3. **⚙️ 运维管理后台（`admin.html`）**：
   - **「📚 全局知识库Git配置」独立页签**：重构为全局双仓配置（静态仓 + 可选动态仓 + 连通性测试 + 一键全量同步 + 历史静态资产一键迁移），彻底替代逐仓配置表单；
   - **单仓/项目原有弹窗清理**：`#projectKnowledgeModal` 与 `#customWikiModal` Tab 3 中的独立 Git 地址折叠进「⚙️ 高级：独立仓库覆盖（默认继承全局仓）」，默认收起不干扰主流程；
   - **「🧩 多仓策略与MCP」独立页签**：保持多仓默认策略与免 Token 全员开放 MCP 接入信息。

### 7.2 消费层融合（Ask AI 与 MCP）
- MCP 工具（`list_repository_docs`、`search_project_wikis`、`ask_repository`、`ask_project`）与 Portal 检索统一返回 `knowledge_tier`（`static_approved` / `static_needs_review` / `dynamic_auto`），并将全行 `global/` 静态资产纳入全局可读上下文；
- QA System Prompt 注入仲裁规则：静态组织资产代表组织规范红线，动态文档反映当前代码实现，若存在冲突须在回答中同时指出规范与代码现状偏差。

---

## 8. 测试与验收标准

1. **单元测试（Go）**：
   - `internal/knowledge/frontmatter_test.go`：Frontmatter 解析、自动补齐、保鲜时间回写幂等性、`EncodeRepoScopeKey`/`DecodeRepoScopeKey` 多段 `repo_id` 编解码测试。
   - `internal/knowledge/gitops_test.go`：本地 bare Git 仓双向 `pull --rebase` + `commit & push`、空白远端仓首次初始化、并发互斥锁、冲突自动 `rebase --abort`、镜像删除清理、Webhook 自推防回环。
   - `internal/knowledge/drift_test.go`：`watch_mode` (`strict`/`auto`/`off`)、glob 路径匹配、同文档复核任务合并去重、16KB Diff 裁剪、定期保鲜超期扫描。
   - `internal/knowledge/dynamic_publisher_test.go`：多协程并发投递 `PublishEvent` 合并推送无冲突。
   - `internal/api/knowledge_governance_test.go`：RBAC 分级鉴权（`global` 仅超管、同域 `group_leader` 直发/跨域拒审、普通成员进待审队列、Portal Guard 拦截未登录请求）。
2. **ECS 端到端实测**：
   - 在 ECS（`i-0jle27a6ly22jmi67ybd`）创建临时静态/动态 bare Git 仓，完整验证：
     - 全局双仓配置 → 普通成员提审 & 管理员审批入静态仓（`git log` 可见提交）→ 管理员直接发布入静态仓 → 动态扫描更新自动异步 Push 动态仓并触发关联静态文档转为 `needs_review` → 维护态一键保鲜写回静态仓 → 删除静态文档镜像清理 → 免 Token MCP 读取与分层标注。
