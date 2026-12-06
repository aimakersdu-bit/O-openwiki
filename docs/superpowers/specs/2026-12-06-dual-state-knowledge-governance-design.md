# OpenWiki 双态知识架构设计规范（开发态动态知识 vs 维护态静态组织资产）

- **日期**：2026-12-06
- **状态**：待审阅（Spec Review）
- **适用模块**：`deploy/unit1-orchestrator`、`deploy/unit2-portal`、`deploy/schema.sql`

---

## 1. 背景与核心设计原则

企业多仓代码知识库中存在两类生命周期截然不同的知识：

1. **🔵 动态知识（开发态 · Dev-State）**：由 OpenWiki 调度任务扫描代码仓库自动生成的“活知识”（模块说明、调用图、代码摘要、多仓聚合文档、AI 专题页）。特点是**高频、自动、跟随代码演进**，只要调度任务扫描发现代码变更即自动更新，无需人工审批阻断。
2. **🟣 静态知识（维护态 · Governance-State）**：经过人工审核背书的组织级权威资产（核心业务规则、架构红线、ADR、清算/合规制度、跨系统契约、运维 SOP）。特点是**低频、权威、AI 绝对只读**，只能由人工审核发布或保鲜确认。

**四条架构红线**：
- **全局共享，不再逐仓配置**：全平台仅需在全局系统配置中配置 **1 个静态知识库共享 Git 仓** 和 **1 个可选动态知识库共享 Git 仓**，按约定目录自动路由映射到全行所有单仓与多仓项目（仅极少数遗留项目保留覆盖逃生舱）。
- **物理隔离，双仓双界面**：动态产物与静态资产分属两个独立 Git 仓与两套独立界面（开发态工作台 `workspace.html` + 维护态治理工作台 `governance.html`），机器自动提交绝不污染组织资产 Git 历史。
- **单向受控驱动**：动态知识变更只能作为**触发条件之一**，驱动关联的静态知识进入 `needs_review`（待人工复核）状态并提供动态 Diff 依据，**绝不允许 AI 或构建任务直接覆盖静态资产正文**。
- **消费融合，权威优先 & MCP 免 Token 开放**：阅读、联邦检索、Ask AI 与 MCP（免 Token 全员开放）同时消费两层知识，显式标注 `knowledge_tier`，当代码实现与静态红线存在差异时在回答中明确提示。

---

## 2. 双全局 Git 仓库拓扑与目录路由规范

### 2.1 全局配置项（存储于 `system_settings` 表）

| 配置键 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `static_knowledge_git_url` | string | `""` | 🟣 全局静态知识库共享 Git 仓库地址（维护态真相源） |
| `static_knowledge_git_branch` | string | `"main"` | 静态仓分支 |
| `static_knowledge_sync_interval_min` | int | `10` | 定时 `git pull` 轮询同步间隔（分钟），同时支持 Webhook 实时触发 |
| `dynamic_knowledge_git_enabled` | bool | `false` | 🔵 是否开启全局动态知识 Git 仓自动归档（可选开关） |
| `dynamic_knowledge_git_url` | string | `""` | 全局动态知识库共享 Git 仓库地址（开发态自动归档仓） |
| `dynamic_knowledge_git_branch` | string | `"main"` | 动态仓分支 |

> **认证复用**：两个共享 Git 仓库均自动复用系统已配置的全局统一 Git 认证凭据（`git_credentials`）。
> **高级覆盖（逃生舱）**：已有 `repos.knowledge_git_url` / `projects.knowledge_git_url` 保留为高级覆盖项；默认为空时自动路由至全局静态共享仓。

### 2.2 本地持久化镜像与目录映射约定

- **静态仓本地镜像**：`/data/openwiki/knowledge-repos/static-hub/`（受进程级 `sync.Mutex` 互斥锁保护，防止并发写冲突）
- **动态仓本地镜像**：`/data/openwiki/knowledge-repos/dynamic-hub/`（仅由单协程异步推送器 `DynamicGitPublisher` 独占写入）

```text
🟣 openwiki-static-knowledge (全局静态共享仓)
├── global/                        # 全行级组织静态资产（架构红线、术语词典、合规制度）
│   ├── architecture-guardrails.md
│   └── _assets/
├── repos/
│   └── <repo_id>/                 # 单仓级静态资产（支持任意多级子目录与图片）
│       ├── rules/clearing.md
│       └── ops/runbook.md
└── projects/
    └── <project_id>/              # 多仓项目级跨仓静态资产（联调契约、ADR、SOP）
        └── contracts/payment-flow.md

🔵 openwiki-dynamic-wiki (全局动态归档仓，可选开启)
├── repos/
│   └── <repo_id>/                 # OpenWiki 每次构建产出的动态 Markdown 与 .last-update.json
└── projects/
    └── <project_id>/              # 多仓 Digest 聚合产出的动态架构 Wiki
```

**物化路径互不覆盖约定（100% 兼容旧代码仓内 `docs/`）**：
- 代码仓自身目录 `doc/knowledge/` 或 `docs/` → 物化至 `openwiki/knowledge/in-repo/`
- 全局静态仓 `repos/<repo_id>/`（或 `projects/<project_id>/`）→ 物化至 `openwiki/knowledge/org-static/`
- 全局静态仓 `global/` → 按需挂载至 `openwiki/knowledge/org-global/`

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
        Pipe->>SMat: 从本地 static-hub 同步 global + repos/id
        SMat-->>Pipe: 拷贝至 openwiki/knowledge/ 并记录 SHA-256 基线
        Pipe->>CLI: 增量扫描生成动态 Wiki + 图谱 (静态区只读)
        CLI-->>Pipe: 产出动态产物与 PagesUpdated 统计
        Pipe->>Pipe: VerifyStaticKnowledgeIntegrity (静态资产零篡改校验)
        Pipe->>Pipe: 发布静态站 + MarkProjectsDigestDirtyByRepo
        opt 开启了动态知识 Git 仓 (dynamic_knowledge_git_enabled=true)
            Pipe->>DPub: 投递异步 PublishEvent (非阻塞)
            DPub->>DGit: 单协程 5s 合并批处理: pull --rebase -> copy -> commit -> push
            DGit-->>DPub: 提取动态 Markdown Diff 片段
        end
        Pipe->>Drift: 触发 EvaluateDrift(target, commit, changed_files, diff)
        Drift->>DB: 按 watch_mode 匹配静态文档 -> 标为 needs_review 并落库复核任务
    end
```

**并发推送防冲突机制（`DynamicGitPublisher`）**：
- 批跑并发可达 1~100 Slots；构建完成只向进程内有界 channel 投递 `PublishEvent`，主构建流水线立即返回成功，不受远端 Git 网络抖动影响。
- 单后台协程以 5 秒防抖窗口合并多个已完成仓库的产物，执行一次 `git pull --rebase` → 拷贝变更 Markdown → `git commit` → `git push`；推送失败按指数退避重试（最多 3 次）并记录告警日志。

### 4.2 动态变更 → 静态资产漂移触发引擎（`DriftTriggerEngine`）

**三层降噪策略（避免告警风暴）**：
1. `watch_mode == "off"`：跳过动态触发，仅参与定期保鲜巡检（适合行政/流程类纯 SOP）。
2. `watch_mode == "strict"`：仅当 `changed_files` 命中 `watch_paths`（glob）或本次更新的动态页面命中 `watch_dynamic_docs` 时触发。
3. `watch_mode == "auto"`（默认）：
   - 若声明了 `watch_paths` / `watch_dynamic_docs`，按精确规则匹配；
   - 若未声明，则仅当归属的 `repo_id`（或项目任一成员仓）在本次动态构建中实际更新了动态页面（`PagesUpdated > 0`）时触发。
4. **任务合并去重**：同一 `doc_id` 若已存在 `state='open'` 的动态触发复核任务，则追加最新 `trigger_commit` 与 `dynamic_diff_excerpt` 并更新 `updated_at`，不重复生成多条未处理任务。
5. **可选 AI 参谋（按需触发）**：审校者在复核页面点击「生成修订建议草稿」时，才调用 LLM 对比「静态原文 + 动态 Diff」生成非破坏性建议草稿，绝不自动改写文档。

### 4.3 维护态（静态知识）双向 GitOps 与人工审校流程

```mermaid
flowchart TD
    subgraph WEB["维护态工作台 (governance.html)"]
        W1["新建/编辑静态文档 或 批量多文件/目录上传"]
        W2{"操作人角色?"}
        W3["写入 static_change_requests (pending)"]
        W4["域管理员 / 超管 审校 Diff"]
        W5{"审核结论?"}
        W6["标记 rejected 并记录批注"]
    end

    subgraph DRIFT["保鲜与漂移复核台"]
        D1["打开 needs_review / stale 任务"]
        D2["左右对照: 静态原文 vs 动态变更 Diff"]
        D3{"人工决策?"}
        D4["一键确认保鲜 (刷新 last_reviewed_at)"]
        D5["在线修订正文"]
    end

    subgraph EXT["外部 Git 原生 PR"]
        G1["研发在 GitLab/GitHub 提 PR 合并至 main"]
        G2["Webhook 或定时轮询 git pull"]
    end

    subgraph OPS["StaticGitOpsManager (sync.Mutex 独占写)"]
        S1["git pull --rebase 同步远端"]
        S2{"合并冲突?"}
        S3["git rebase --abort 保持干净, 标记 conflict 提示重试"]
        S4["写入文件 & 更新 Frontmatter -> git commit & push"]
        S5["diff 计算受影响的 global / repos / projects"]
        S6["触发 BuildModeKnowledgeOnly (0-Token 秒级刷新图谱与索引)"]
    end

    W1 --> W2
    W2 -->|"viewer / 普通成员"| W3 --> W4 --> W5
    W2 -->|"super_admin / group_leader (直接发布)"| S1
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
    [*] --> pending_review : 普通成员 Web 提交编辑/批量上传
    [*] --> approved : 管理员直接发布 或 外部 Git PR 合并拉取
    pending_review --> approved : 审核通过 (Commit & Push 静态仓)
    pending_review --> rejected : 审核驳回

    approved --> needs_review : 触发1 - 动态知识变更命中监听规则
    approved --> stale : 触发2 - 超过 review_cycle_days 未保鲜
    approved --> pending_review : 触发3 - 普通成员发起修订

    needs_review --> approved : 人工一键确认保鲜 (更新 last_reviewed_at)
    needs_review --> approved : 管理员对照 Diff 修订并直接发布
    needs_review --> pending_review : 普通成员对照 Diff 修订提审

    stale --> approved : 人工巡检一键保鲜 或 管理员修订发布
```

---

## 5. 数据模型设计（增量 DDL）

在 `deploy/schema.sql` 与 `deploy/unit1-orchestrator/internal/db/sqlite.go` 中新增 3 张表（兼容 SQLite 与 MySQL）：

```sql
CREATE TABLE IF NOT EXISTS static_knowledge_docs (
    id VARCHAR(128) PRIMARY KEY,
    scope_type VARCHAR(32) NOT NULL,           -- global | repo | project
    scope_id VARCHAR(128) NOT NULL DEFAULT '', -- '' | repo_id | project_id
    rel_path VARCHAR(512) NOT NULL,            -- e.g. rules/clearing.md
    title VARCHAR(255) NOT NULL DEFAULT '',
    owner VARCHAR(128) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'approved', -- approved | needs_review | stale
    review_cycle_days INTEGER NOT NULL DEFAULT 90,
    last_reviewed_at VARCHAR(64) NOT NULL DEFAULT '',
    watch_mode VARCHAR(16) NOT NULL DEFAULT 'auto', -- strict | auto | off
    watch_repos_json TEXT NOT NULL DEFAULT '[]',
    watch_paths_json TEXT NOT NULL DEFAULT '[]',
    watch_dynamic_docs_json TEXT NOT NULL DEFAULT '[]',
    git_commit_sha VARCHAR(64) NOT NULL DEFAULT '',
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS static_review_tasks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    doc_id VARCHAR(128) NOT NULL,
    trigger_type VARCHAR(32) NOT NULL,         -- dynamic_update | cycle_expired | manual
    trigger_repo_id VARCHAR(128) NOT NULL DEFAULT '',
    trigger_commit VARCHAR(64) NOT NULL DEFAULT '',
    changed_files_json TEXT NOT NULL DEFAULT '[]',
    dynamic_diff_excerpt TEXT NOT NULL DEFAULT '',
    state VARCHAR(32) NOT NULL DEFAULT 'open', -- open | confirmed | revised | dismissed
    resolved_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    resolved_at DATETIME
);

CREATE TABLE IF NOT EXISTS static_change_requests (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scope_type VARCHAR(32) NOT NULL,           -- global | repo | project
    scope_id VARCHAR(128) NOT NULL DEFAULT '',
    title VARCHAR(255) NOT NULL DEFAULT '',
    submitter VARCHAR(128) NOT NULL DEFAULT '',
    files_json TEXT NOT NULL,                  -- [{rel_path, content, action: upsert|delete, frontmatter}]
    commit_message VARCHAR(512) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'pending', -- pending | approved | rejected | conflict
    reviewer VARCHAR(128) NOT NULL DEFAULT '',
    review_comment TEXT NOT NULL DEFAULT '',
    published_commit_sha VARCHAR(64) NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    reviewed_at DATETIME
);
```

---

## 6. REST API 与 Webhook 契约

| 方法与路径 | 权限 | 用途 |
| :--- | :--- | :--- |
| `GET /api/knowledge/repos-config` | 登录用户 | 获取全局静态仓 + 动态仓配置及最近同步状态 |
| `PUT /api/knowledge/repos-config` | `super_admin` | 保存全局静态仓/动态仓地址、分支、定时周期与开关 |
| `POST /api/knowledge/static/sync` | `super_admin` / `group_leader` | 手动触发一次全局静态仓 `git pull`、解析索引并增量刷新受影响目标 |
| `POST /api/knowledge/static/webhook` | Webhook Token / 内网 | 接收 GitLab/GitHub Push Webhook，实时触发增量拉取与 0-Token 刷新 |
| `GET /api/knowledge/static/docs` | 登录用户 | 查询静态资产树（支持按 `scope_type`、`scope_id`、`status` 过滤） |
| `GET /api/knowledge/static/doc` | 登录用户 | 读取单篇静态文档正文、Frontmatter 与关联的动态变更记录 |
| `POST /api/knowledge/static/publish` | 登录用户 | 提交单篇或批量多文件/目录变更：`super_admin`/`group_leader` 直接 Commit & Push 发布，普通成员写入 `static_change_requests` |
| `GET /api/knowledge/static/changes` | 登录用户 | 查询待审/历史变更单列表 |
| `POST /api/knowledge/static/changes/{id}/approve` | `super_admin` / `group_leader` | 审核通过变更单并 Commit & Push 至静态 Git 仓 |
| `POST /api/knowledge/static/changes/{id}/reject` | `super_admin` / `group_leader` | 驳回变更单并附修改意见 |
| `GET /api/knowledge/static/reviews` | 登录用户 | 查询待复核与保鲜队列（`open` 状态的 `needs_review` / `stale` 任务） |
| `POST /api/knowledge/static/reviews/{id}/confirm` | `super_admin` / `group_leader` | 一键确认保鲜：仅更新 Frontmatter `last_reviewed_at` 并 Commit & Push |
| `POST /api/knowledge/static/reviews/{id}/suggest` | 登录用户 | 按需调用 LLM 基于「静态原文 + 动态 Diff」生成修订建议草稿（不落盘） |
| `POST /api/knowledge/static/migrate-legacy` | `super_admin` | 一键将旧表 `repo_custom_pages (human_static)` 与 `project_custom_docs` 导出并 Commit 至静态共享仓 |

---

## 7. 两套前端界面设计与消费层融合

### 7.1 顶部一级模式导航
所有页面顶部导航清晰呈现三大入口：
1. **🔵 开发态工作台（`workspace.html`）**：面向代码阅读、实时 3D 图谱、Ask AI、⌘K 联邦检索（显式展示 `🟣 静态权威` / `🔵 动态扫描` 徽章）、Scope 范围体检与 AI 动态专题规划、动态扫描演化流水。
2. **🟣 维护态工作台（新增独立页面 `governance.html` + `js/governance.js`）**：面向组织静态知识资产治理，包含 3 个子视图：
   - **组织资产树与批量导入**：左侧按 `全局 (global)` / `单仓 (repos)` / `多仓项目 (projects)` 浏览目录树，右侧支持 Markdown 编辑器 + 可视化 Frontmatter 治理表单（Owner、保鲜周期、`watch_mode`、`watch_paths`）+ **多文件/整目录批量上传**（管理员显示「🚀 直接发布入仓」，普通成员显示「📨 提交审核」）。
   - **保鲜与漂移复核台**：集中列出 `needs_review`（动态变更触发）与 `stale`（周期超期）任务；点开即进入左右对照视图（左：静态资产原文；右：触发它的动态代码/文档 Diff 摘要），提供「✅ 一键确认保鲜」「🤖 AI 辅助生成修订建议」「✏️ 修订并发布」。
   - **审校发布队列**：域管理员/超管查看普通成员提交的单文件或批量上传变更单，逐文件预览内容后点击「✅ 批准并入仓」或「❌ 驳回」。
3. **⚙️ 运维管理后台（`admin.html`）**：
   - **「📚 全局知识库Git配置」独立页签**：重构为全局双仓配置页（只需配 1 次全局静态仓 + 可选全局动态仓 + 同步状态 + 一键同步 + 历史静态数据迁移按钮），不再要求每个仓库逐一配置地址。
   - **「🧩 多仓策略与MCP」独立页签**：保持多仓默认策略 + 免 Token 全员开放 MCP 接入信息。

### 7.2 消费层融合（Ask AI 与 MCP）
- 检索索引与 MCP 工具（`list_repository_docs`、`search_project_wikis`、`ask_repository`、`ask_project`）返回 `knowledge_tier` 字段（`static_approved` / `static_needs_review` / `dynamic_auto`）。
- 问答提示词注入仲裁规则：静态组织资产代表组织规范与业务红线，动态扫描文档代表当前代码实际行为；若两者存在冲突，回答中必须同时指出“规范定义”与“代码现状偏差”。

---

## 8. 测试与验收标准

1. **单元测试（Go）**：
   - `internal/knowledge/frontmatter_test.go`：Frontmatter 解析、自动补齐、保鲜时间戳回写幂等性。
   - `internal/knowledge/gitops_test.go`：使用本地 bare Git 仓库测试双向 `pull --rebase` + `commit & push`、并发锁串行化、冲突自动 `rebase --abort`。
   - `internal/knowledge/drift_test.go`：`watch_mode` (`strict`/`auto`/`off`)、glob 路径匹配、同文档复核任务合并去重、定期保鲜超期扫描。
   - `internal/knowledge/dynamic_publisher_test.go`：多协程并发投递 `PublishEvent` 合并批量推送到 bare 动态 Git 仓无冲突。
2. **集成与 API 测试**：
   - 验证普通成员调用 `POST /api/knowledge/static/publish` 进审校队列，管理员审批后成功 Push 到静态 bare Git 仓并触发 `BuildModeKnowledgeOnly`（0 Token）。
   - 验证管理员调用 `POST /api/knowledge/static/publish` 直接 Push 入仓。
   - 验证 `BuildPipeline` 完成代码变更构建后，自动异步 Push 动态仓并触发关联静态文档转为 `needs_review`。
3. **ECS 端到端实测**：
   - 在 ECS（`i-0jle27a6ly22jmi67ybd`）创建临时静态/动态 bare Git 仓完成完整双态闭环实测，并验证 `workspace.html`、`governance.html`、`admin.html` 界面及免 Token MCP 访问正常。
