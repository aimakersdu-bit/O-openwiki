# OpenWiki 内存治理缩容与去单点高可用架构设计规范

**日期：** 2026-12-05  
**状态：** 已评审定稿（拆分为 Plan 1 与 Plan 2 两份独立实施计划）  
**关联实施计划：**
- Plan 1（单机内存止血与降配）：[`docs/superpowers/plans/2026-12-05-plan1-qa-memory-guardrails-and-downsizing.md`](../plans/2026-12-05-plan1-qa-memory-guardrails-and-downsizing.md)
- Plan 2（去单点高可用与分布式 Worker）：[`docs/superpowers/plans/2026-12-05-plan2-ha-control-plane-and-distributed-workers.md`](../plans/2026-12-05-plan2-ha-control-plane-and-distributed-workers.md)

---

## 1. 问题背景与代码级诊断

当前生产环境为消除 NAS 性能瓶颈，将多块块存储（Block Storage）挂载在单台宿主机上，以 All-in-One 容器形态运行 `Nginx + unit2-portal + unit1-orchestrator + Node.js (openwiki CLI / qa-daemon.js)`，MySQL 已外置。因 Node.js 内存消耗大，宿主机被迫扩容至 **24c48g**，带来两个核心痛点：

1. **资源严重过配**：Go 控制面（`unit1-orchestrator`、`unit2-portal`）与 Nginx 自身消耗不足 1C / 512MB，48G 内存主要被偶发峰值和常驻 Node.js 进程占用。
2. **架构单点（SPOF）**：块存储仅能单机挂载，Portal、Orchestrator、MCP、QA 与构建全耦合在一台宿主机上，单机故障即全站不可用。

### 1.1 代码级 Review 暴露的 5 个真实约束

对照 `4940d47`（v0.9.0 大仓稳定性改造）与 `deploy/unit1-orchestrator` 现网源码，识别出 5 个不可忽略的工程事实：

1. **v0.9.0 仅治理了构建进程，遗漏了 `qa-daemon.js` 内存黑洞**：
   - `internal/scheduler/builder.go:231-287` 已注入 `--max-old-space-size=2048`、`OPENWIKI_SUMMARY_TRIGGER_TOKENS=75000`、`OPENWIKI_SUMMARY_KEEP_TOKENS=15000`、`OPENWIKI_RECURSION_LIMIT=400` 与 `OPENWIKI_SCAN_EXCLUDE_DIRS`。
   - 但 `internal/qa/manager.go:222-302` 拉起的 `scripts/qa-daemon.js` **未设置任何 V8 堆上限、未注入 v0.9.0 上下文收敛参数、未经过 `LLMProxy`、且 `m.workers` 无最大数量上限与 LRU 淘汰、空闲 TTL 高达 `7200s`（2 小时）**。2 小时内被提问 15 个仓库就会常驻 15 个无上限 Node.js 进程。
2. **`unit1-orchestrator` 存在 4 处强单机内存态，不可直接做“控制面双活”**：
   - `internal/mcp/session.go`：`SessionManager.sessions` 存在进程内存里，双活无粘性会话会导致 `/mcp/sse` 与 `/mcp/messages` 跨节点 404。
   - `internal/scheduler/cron.go` + `batch_scheduler.go` + `api/router.go (projQueue)`：Cron 触发器、`runningBuilds`、`activeSlots`、`pauseCond`、`sseChans` 全为进程内状态，双活会重复触发构建、暂停/取消失灵、进度流断裂。
   - `internal/llmproxy/limiter.go`：全局 TPM/RPM 滑动窗口限流与 429 自动降并发回调为单机内存态。
   - `internal/storage/volume.go` + `internal/project/workspace.go`：深度依赖本地块盘目录与软链。
3. **跨节点 QA 仅靠 `git clone` 无法工作**：
   - 构建生成的 `openwiki/*.md` 通常不回写业务 Git 仓库。Worker 冷启动 QA 时，除 `git clone/fetch` 源码外，**必须同步拉取该仓库最新构建产出的 `openwiki/` 文档包**。
   - `qa-daemon.js` 在本地 `.qa_homes` 保存 SQLite 多轮会话 checkpoint，同一 `session_id` 必须粘性路由至同一 Worker。
4. **MCP 文档查询依赖 `openwiki/*.md`**：
   - `internal/mcp/server.go:604-740`（`list_repository_docs` / `read_repository_doc`）直接读取 `targetRepo.LocalPath/openwiki`，去本地大块盘后必须改为从产物缓存读取。
5. **Portal 静态页面读本地 `static/`**：
   - `unit2-portal` 与 `nginx.conf` 直接读取本地 `/data/openwiki/static`，多活 Portal 需具备从产物中心按需/定期同步静态产物的能力。

---

## 2. 分期演进目标架构

本设计拆分为两个可独立上线、风险隔离的阶段：

### Phase 1（对应 Plan 1）：单机 Node 内存护栏、渐进式保底编译与安全缩容（24c48g → 8c16g）

不改变单机部署形态，完成两部分低风险改造：

#### A. Node.js 内存护栏与安全缩容（24c48g → 8c16g）

快速补齐 `qa.Manager` 与 `qa-daemon.js` 内存护栏，使单机峰值内存被硬上限锁死在 12~14GB 内：

- `qa-daemon.js` 强制注入 `--max-old-space-size=1024`（可通过 `QA_NODE_MAX_OLD_SPACE_MB` 配置）。
- `qa-daemon.js` 注入与 `builder.go` 一致的 v0.9.0 上下文收敛参数，并默认走本地 `LLMProxy` 受全局 TPM/RPM 与重试保护。
- `qa.Manager` 引入 `InFlight` 引用计数、`LastUsedAt` 与 **LRU 淘汰机制**（默认最多常驻 `QA_MAX_ACTIVE_WORKERS=4` 个活跃守护进程，绝不驱逐正在响应请求中的 Worker；默认空闲超时 `QA_IDLE_TIMEOUT_SEC` 从 `7200s` 降至 `1800s`）。
- 暴露 `/api/qa/workers` 与增强 `/api/health` 输出当前活跃 QA Worker 数与进程 RSS 统计，提供降配压测与验证基线。

**缩容内存预算核算（8c16g 宿主机）：**
- 批量构建并发槽位 2~3：`3 × 2GB = 6GB`（受 `--max-old-space-size=2048` 硬约束）
- 常驻 QA 守护进程上限 4：`4 × 1GB = 4GB`（受 `--max-old-space-size=1024` + LRU 硬约束）
- Go (`orchestrator` + `portal`) + Nginx + OS 缓存：`< 2.5GB`
- **理论最坏峰值 ≤ 12.5GB**，在 **8c16g** 机器上具备充足余量。

#### B. 渐进式框架优先编译、局部失败保底静态化与夜间增量细化（提升构建成功率）

**现状痛点（代码核查结论）：**
1. `src/generation/page-jobs.ts:192-197` 与 `src/agent/repository-runner.ts:661-681` 当前把 `/openwiki/quickstart.md` 排到**最后**生成；一旦大仓在中间某个子文档超长/超时/OOM，整个入口框架文档根本还没产出。
2. `src/agent/repository-runner.ts:893-1055` 虽支持单页 `skipRepositoryPage`，但**缺少单页超时（Per-Page Timeout）和整次构建软时间预算（Run Soft Budget）**，单个超长子页容易拖满整次构建超时触发强杀（SIGKILL），导致 `finishRepositoryRun` 没机会落盘。
3. `deploy/unit1-orchestrator/internal/scheduler/builder.go:473-484` 在 `--init` 失败时直接 `return result`（`Success=false`），**即使前面已经产出了框架文档，也跳过 Step 2~5 静态化抽离与原子发布**。
4. `deploy/unit1-orchestrator/internal/scheduler/builder.go:1021-1025` 的 `IsWikiDirComplete` 只判断 `.last-update.json` 文件非空，未检查其 `"status"` 字段（v0.9.0 跳过子页时会写入 `"status": "interrupted"`）。这导致 `pipeline.go:206-225` 和 `cron.go:272-285` 在夜间增量编译且代码无新提交时**误判已完成并 0-token 跳过**，子文档永远得不到补全。

**闭环设计：**
1. **框架优先（Skeleton-First）**：通过 `OPENWIKI_SKELETON_FIRST=true`，将 `/openwiki/quickstart.md` 及浅层顶层架构页（按路径深度升序）排在最前面优先编译，保证前几分钟即可产出可用骨架。
2. **单页超时 + 整次软预算优雅收敛**：
   - `OPENWIKI_PAGE_TIMEOUT_SEC`（默认 `600s`）：单页 Worker 绑定 `AbortSignal.timeout`，超长或卡死的子页自动触发 `skipRepositoryPage` 跳过，绝不拖垮整次任务。
   - `OPENWIKI_RUN_SOFT_BUDGET_SEC`（Orchestrator 默认按 `build_timeout_sec * 75%` 注入，或显式配置）：达到软预算且已有框架文档提交后，主动跳过剩余未开始的子页，**正常进入 `finishRepositoryRun`** 完成索引同步、链接检查与 `.last-update.json`（`status: "interrupted"`）持久化。
   - 可选 `OPENWIKI_MAX_PAGES_PER_RUN`（默认 `0` 不限）：首轮大仓批跑可限制单轮最多生成 N 个核心页，快速出站。
3. **`builder.go` 异常抢救（Salvageable Partial Commit）**：即便 `--init` 因极端 OOM/外部中断非零退出，只要 `HasSalvageableWikiDocs(wikiDir)` 检测到已产出实质性框架文档，就补齐 `"status": "interrupted"` 标记并**继续走完 Step 0.5（自定义知识接入）与 Step 2~5（`graph.json` 导出、静态化资产拷贝、原子发布）**，标记 `result.Success = true, result.Partial = true`，保证门户和 MCP/QA 立即有骨架可用。
4. **夜间增量自动细化（Enrichment Loop）**：
   - 新增 `IsWikiEnrichmentPending(wikiDir)` 解析 `.last-update.json`：只要 `status != "complete"`（如 `"interrupted"`），就判定仍需夜间增量细化。
   - 在 `pipeline.go` 与 `cron.go` 的无变更跳过守卫中增加 `!enrichmentPending` 条件：夜间触发增量编译时，**即便 Git HEAD 没有新提交，也不跳过**，自动执行 `openwiki code --update` 逐晚补全/细化之前跳过的子文档；直到所有子页完成、`.last-update.json` 变为 `"status": "complete"` 后，后续无代码变更才恢复 0-token 跳过。

---

### Phase 2（对应 Plan 2）：控制面主备 + Portal 双活 + 分布式 Build/QA Worker 池

保留块存储高 IOPS 优势（**不使用 NAS/NFS**），彻底消除单点并彻底淘汰 24c48g 大单机：

```mermaid
flowchart TB
    SLB["内网 SLB / 入口 Nginx"]
    SLB --> P1["Portal + Nginx #1 (2c4g, 双活)"]
    SLB --> P2["Portal + Nginx #2 (2c4g, 双活)"]
    SLB --> C1["Orchestrator Control #1 (2c4g, Active)"]
    SLB -. "Active 挂掉 10s 自动切主" .-> C2["Orchestrator Control #2 (2c4g, Standby)"]

    P1 --> AS["产物中心 ArtifactStore\n(S3/MinIO 或 MySQL 零中间件模式)"]
    P2 --> AS
    C1 --> MySQL[("外置 MySQL\n(元信息/任务队列/租约/Worker注册)")]
    C2 -.-> MySQL
    C1 --> AS

    C1 -- "HMAC HTTP/SSE 粘性路由 QA" --> W1["Worker #1 (4c8g/8c16g)\n本地高速块盘 (热点仓 LRU)"]
    C1 -- "HMAC HTTP/SSE 粘性路由 QA" --> W2["Worker #2 (4c8g/8c16g)\n本地高速块盘 (热点仓 LRU)"]
    W1 -- "抢占构建任务 + 心跳" --> MySQL
    W2 -- "抢占构建任务 + 心跳" --> MySQL
    W1 -- "上传 static + openwiki 包" --> AS
    W2 -- "上传 static + openwiki 包" --> AS
    W1 -- "LLM 请求统一经控制面限流" --> C1
    W2 -- "LLM 请求统一经控制面限流" --> C1
```

#### 核心架构决策

1. **Orchestrator 控制面采用 MySQL Lease Active-Standby（`2c4g × 2`），而非双活**：
   - 基于 MySQL `cluster_leases` 表实现 10 秒租约抢占与续约（3 秒心跳）。
   - Active 节点运行 Cron、BatchScheduler、MCP Server、LLMProxy、QA Router；`/api/health?role=active` 返回 `200`。
   - Standby 节点保持待命，不运行 Cron/Batch/MCP；`/api/health?role=active` 返回 `503`。SLB/Nginx 根据该探针将全部控制面流量路由至唯一 Active 节点。
   - **直接消除** MCP SSE 内存会话分裂、Cron 重复触发、Batch 状态不一致、LLMProxy 限流失真 4 大顽疾，同时无需改动大量既有单机逻辑。
2. **控制面彻底无 Node.js、无大块盘**：
   - 控制面不再挂载 `repos/` 块存储，只保留轻量本地缓存目录（几 GB 以内）用于缓存产物中心同步下来的 `openwiki/*.md`（供 MCP `list/read_repository_doc` 读取）。
3. **产物中心 `ArtifactStore` 双后端可插拔（兼容有/无对象存储内网环境）**：
   - 每次构建完成后，Worker 将 `static/<repoID>/` 与 `openwiki/*.md` 分别打为 gzip 归档包上传（纯文本/HTML/JSON，单仓通常 1~10MB，全行 633 仓总量仅数 GB）。
   - 支持 **S3/MinIO 后端**（`ARTIFACT_STORE_TYPE=s3`）与 **MySQL 零中间件后端**（`ARTIFACT_STORE_TYPE=mysql`，存入 `wiki_artifacts` 表，不引入新基础设施）。
4. **Worker Pool（`4c8g` 或 `8c16g × 2~3`，每台挂本地高速块盘）统一承接 Build + QA**：
   - **构建任务**：Worker 通过 `SELECT ... FOR UPDATE SKIP LOCKED`（兼容 MySQL 8.0，并支持 5.7 乐观锁降级）从 `build_dispatch_queue` 原子抢占任务，在本地块盘高速 `git clone/fetch` + Node.js 构建，LLM 请求统一经 Active 控制面的 `/internal/llm/v1/build/<id>` 走全局限流与 Token 记账，完成后上传产物包并刷新 `worker_repo_cache`。
   - **问答任务（Portal Chat + MCP `ask_repository` / `ask_project`）**：
     - 控制面 `qa.RemoteRouter` 按优先级选择 Worker：① 同一 `session_id` 最近命中的活跃 Worker → ② `worker_repo_cache` 已缓存该仓且空闲内存充足的 Worker → ③ 空闲内存最多的健康 Worker。
     - Worker 收到请求若本地缺少该仓或 `openwiki/` 过期，自动在本地块盘 `git clone/fetch` 并从 `ArtifactStore` 下载最新 `openwiki/` 包，再由本地 `qa.Manager`（带 Plan 1 的堆上限与 LRU）流式返回 SSE。
     - 虚拟项目问答路由至持有成员仓最多的 Worker，缺失成员仓按需补齐并在本地创建项目软链工作区。
   - **本地块盘容量保护**：Worker 定时巡检本地块盘水位，超过阈值（默认 80%）按 LRU 清理未在构建且无活跃 QA 的仓库缓存目录。
5. **Portal（`unit2-portal` + Nginx）无状态双活（`2c4g × 2`）**：
   - Portal 后台按版本号（`artifact_version`）同步或首次访问按需拉取 `static/<repoID>` 到本地缓存盘，Nginx 直接服务静态页面，彻底消除门户单点。

---

## 3. 风险与回滚策略

- **Plan 1 回滚**：全部护栏均由环境变量与配置项驱动（`QA_NODE_MAX_OLD_SPACE_MB=0`、`QA_MAX_ACTIVE_WORKERS=0`、`QA_IDLE_TIMEOUT_SEC=7200` 即可一键退回原行为），零破坏性。
- **Plan 2 灰度与兼容**：`unit1-orchestrator` 通过 `--mode=standalone|control|worker` 保留 `standalone`（单机默认模式），老部署完全不受影响；切换分布式时先部署 `control + worker` 旁路验证构建与 MCP/QA，确认无误后再切 SLB 流量并下线 24c48g 宿主机。

