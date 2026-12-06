# OpenWiki 实施计划与架构演进归档 (Implementation Plans)

本目录维护 OpenWiki 的各项技术方案实施计划（Implementation Plans）及历史演进版本。

---

## 目录索引

### 1. 全行 633 仓基线批跑、多盘存储与组长权限体系（重点演进方案）

当前生效的最新实施计划：
👉 **[2026-10-29-openwiki-batch-scheduler.md](2026-10-29-openwiki-batch-scheduler.md)**（当前生效，V8 终审定稿版）

完整版本演进链条（共 8 个版本）：

| 版本 | 文件名 | 核心定位与设计重点 | 关键决策与变更说明 |
| :--- | :--- | :--- | :--- |
| **V1** | [2026-10-29-openwiki-batch-scheduler-v1.md](2026-10-29-openwiki-batch-scheduler-v1.md) | 初始草案 | 全行 500+ 代码库基线批量导入、Token 漏桶限流、夜间时间窗口控制与无变更跳过 |
| **V2** | [2026-10-29-openwiki-batch-scheduler-v2.md](2026-10-29-openwiki-batch-scheduler-v2.md) | 动态并发与 ETA 版 | 引入运行时并发动态热调整、实时进度与高精度 ETA 预估、飞书多维表格报表同步 |
| **V3** | [2026-10-29-openwiki-batch-scheduler-v3.md](2026-10-29-openwiki-batch-scheduler-v3.md) | 生产级加固版 | 统一单仓构建流水线 `ExecuteBuildPipeline`（消除 Cron/批跑并发冲突）、真实 Token 采集（方案 A）、基于条件变量 `sync.Cond` 的 `DynamicRateLimiter` 与 `SlotPool` |
| **V4** | [2026-11-03-openwiki-batch-scheduler-v4.md](2026-11-03-openwiki-batch-scheduler-v4.md) | 633 仓多盘硬挂载版 | 四级算力防打穿熔断体系、全行 633 仓存储量化测算（$\ge 1.2\text{TB} \sim 1.5\text{TB}$）、多磁盘硬挂载分片与跨盘虚拟 Monorepo 软链聚合、公有云主备虚拟机云盘自动漂移 HA 架构 |
| **V5** | [2026-11-03-openwiki-batch-scheduler-v5.md](2026-11-03-openwiki-batch-scheduler-v5.md) | 纯 deploy 零侵入版 | 确立“100% 仅改 `deploy/`，OpenWiki 源码零侵入”准则；回滚 `src/` 与 `test/`；引入独立 TPM 令牌桶限流；规划 633 仓实时静态页面落盘 `disk0/static/` 物理读写隔离 |
| **V6** | [2026-11-03-openwiki-batch-scheduler-v6.md](2026-11-03-openwiki-batch-scheduler-v6.md) | 独立日志盘版 | 将日志从 `disk0` 剥离，挂载专用独立日志盘 `disk_log`（100~200GB），彻底阻断日志打满冲垮 SQLite 核心库与 Web 页面的级联故障；配合 `deploy/logrotate.conf` 实现零风险清理与自动滚存 |
| **V7** | [2026-11-03-openwiki-batch-scheduler-v7.md](2026-11-03-openwiki-batch-scheduler-v7.md) | 私有云修正版 | 纠正公有云 API 漂移假设，改为私有云本地硬挂载方案；放弃令牌环/一致性哈希，确立“持久化映射 + 容量与负载感知加权最少负载放置算法”；设计单仓 7 态在线迁移状态机与逻辑路径软链间接层；设计 RBAC 组长业务域授权 |
| **V8** | [2026-11-03-openwiki-batch-scheduler-v8.md](2026-11-03-openwiki-batch-scheduler-v8.md) | 终审定稿版 | 确认私有云单机多盘硬挂载且无共享存储，本期去除双机 HA/DRBD 复杂度；确认行内私有化 OpenAI 协议，在后管提供 TPM/RPM 动态配置项与 429 自适应退避；组长按 `business_domain` 授权管理虚拟 Monorepo；SQLite `WAL + synchronous=FULL` 单机高可靠保障 |

---

### 2. 内存治理缩容与去单点高可用架构演进（2026-12-05 定稿）

总体架构评审与设计规范：
👉 **[2026-12-05-memory-downsizing-and-ha-architecture-design.md](../specs/2026-12-05-memory-downsizing-and-ha-architecture-design.md)**

拆分为四份可独立实施的计划文档：

| 阶段 | 文件名 | 目标规格变化 | 核心内容 |
| :--- | :--- | :--- | :--- |
| **Plan 1** | [2026-12-05-plan1-qa-memory-guardrails-and-downsizing.md](2026-12-05-plan1-qa-memory-guardrails-and-downsizing.md) | 24c48g → **8c16g**（单机止血 + 提成功率） | **Part A**：补齐 `qa.Manager` / `qa-daemon.js` V8 堆上限（1024MB）、v0.9.0 上下文收敛、LLMProxy 路由、InFlight 安全 LRU 淘汰（上限 4）、TTL 7200s→1800s 与 `/api/qa/workers` 监控；**Part B**：渐进式框架优先编译（`OPENWIKI_SKELETON_FIRST`）、单页超时与整次软预算优雅跳过、`--init` 框架抢救静态化发布，以及夜间增量自动细化（修复 `status: "interrupted"` 误跳过） |
| **Plan 2** | [2026-12-05-plan2-ha-control-plane-and-distributed-workers.md](2026-12-05-plan2-ha-control-plane-and-distributed-workers.md) | 淘汰 24c48g → **Portal 2c4g×2 + 控制面主备 2c4g×2 + Worker 4c8g/8c16g×N** | 保留本地高速块存储（不用 NAS），落地 MySQL Lease 控制面主备、可插拔产物中心（S3/MinIO 或 MySQL 零中间件）、分布式 Build/QA Worker 池与粘性 SSE 路由、Portal 双活静态同步 |
| **Plan 3** | [2026-12-05-plan3-multi-repo-federated-workspace-and-digest-aggregation.md](2026-12-05-plan3-multi-repo-federated-workspace-and-digest-aggregation.md) | 多仓构建/QA **< 250MB RAM**，彻底去单机源码软链 | 基于 v0.9.0 原生 `WikiWorkspace`（[设计规范 v2](../specs/2026-12-05-multi-repo-federated-workspace-design.md)）：MySQL 幂等扩展与 `VARCHAR(191)` 索引安全、FTS5 中文 CJK bigram 分词增强、严格合规 `wiki-workspaces.json` 同步（`EvalSymlinks`/`>=2` wikis/纳入项目中心）、统一 `<wsDir>/openwiki/` 摘要工作区与 `qa-daemon.js` 适配、全链路权限堵漏（Nginx `auth_request` + `/qa/` + MCP 全工具与 Token 管理）及批跑/单仓 Cron 双路径 `digest_hash` 防抖 |
| **Plan 4** | [2026-12-05-plan4-qoder-custom-wiki-pages-and-v090-daily-incremental.md](2026-12-05-plan4-qoder-custom-wiki-pages-and-v090-daily-incremental.md) | 单仓每日增量耗时下降 **80%~95%** + Qoder 级自定义 Wiki（推荐先于 Plan 3 实施） | 基于 v0.9.0 原生能力（[设计规范 v2](../specs/2026-12-05-qoder-custom-wiki-and-v090-incremental-update-design.md)）：**Engine 基座**（`/openwiki/knowledge/` 引擎只读防覆写且不破坏 `noop` + `OPENWIKI_RUN_SUMMARY` 结构化摘要）；**Part A** 类 Qoder 单仓自定义 Wiki（Git-Pull 安全 `INSTRUCTIONS.md`、仓库锁保护 `ExecuteScopedPage`、防 `--init` 丢静态页与保鲜复核）；**Part B** `cron` + `batch_scheduler` 双入口 Pre-Slot 预检、动态 Diff 分流、对齐 v0.9.0 自动种子化的持久化迁移配额与 Plan 3 联动 |
| **Plan 5** | [2026-12-06-plan5-lingma-qoder-wiki-ux-and-scope-planner.md](2026-12-06-plan5-lingma-qoder-wiki-ux-and-scope-planner.md) | 物理双轨隔离（老交互零破坏 + 一键切换新版）对齐灵码 / Qoder 交互 | 基于 [Plan 5 设计规范 v2](../specs/2026-12-06-lingma-qoder-wiki-ux-and-scope-planner-design.md)：**Task 1-3** `src/visualize/` 双态阅读器（Classic 图谱 / v2 文档双栏+TOC）+ 真实 `.claims/` 源码溯源 + 修正 `builder.go` 离线资产优先级 + 对齐 `POST /api/chat` 的划词追问 + 角色感知定向重生成/复核 + `.zip` 干净导出；**Task 4** 单进程批量 `search_multi` + 缓存版 `/api/search`；**Task 5** 带 50k 上限护栏的 `.openwikiignore` 体检与专题推荐；**Task 6** 独立 `workspace.html` 新版工作台与经典版顶栏切换按钮 |

---

### 3. 其它专项计划

- [2026-10-09-mcp-true-streaming.md](2026-10-09-mcp-true-streaming.md)：MCP 协议真正流式响应改造计划
- [2026-10-09-portal-qa-mermaid-links-admin-pagination.md](2026-10-09-portal-qa-mermaid-links-admin-pagination.md)：Portal 问答 Mermaid 流程图链接与后台分页实施计划
- [2026-10-16-virtual-project-workspace-qa.md](2026-10-16-virtual-project-workspace-qa.md)：虚拟多仓项目工作区与项目级 QA 问答实施计划
