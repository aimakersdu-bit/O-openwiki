# OpenWiki 类 Qoder 单仓自定义 Wiki 页面与 v0.9.0 每日增量更新迭代设计规范（Plan 4）

**日期：** 2026-12-05（Review 修订版 v2）  
**状态：** 已完成代码级 Review 修订，建议先于 Plan 3 实施（提供引擎级 `openwiki/knowledge/` 只读保护基座）  
**关联实施计划：** [`docs/superpowers/plans/2026-12-05-plan4-qoder-custom-wiki-pages-and-v090-daily-incremental.md`](../plans/2026-12-05-plan4-qoder-custom-wiki-pages-and-v090-daily-incremental.md)  
**前置/协同计划：**
- [Plan 1：QA 内存护栏、渐进式保底编译与单机缩容](../plans/2026-12-05-plan1-qa-memory-guardrails-and-downsizing.md)（已实施验证）
- [Plan 2：控制面主备高可用 + 分布式 Build/QA Worker 池](../plans/2026-12-05-plan2-ha-control-plane-and-distributed-workers.md)
- [Plan 3：多仓联邦检索与二级摘要聚合](../plans/2026-12-05-plan3-multi-repo-federated-workspace-and-digest-aggregation.md)（共享 `/openwiki/knowledge/` 写保护、静态文档保鲜模型与 `builds.build_kind` 遥测枚举）

---

## 1. 背景与目标

升级到 OpenWiki v0.9.0 后，底层引擎已经具备三项核心新能力：
1. **`openwiki/INSTRUCTIONS.md`（`view.wikiGoal`）**：持久化仓库级自定义生成指令，即使 `--init` 重建也会由 `wiki-replacement.ts` 保留并自动注入 Planner。
2. **Scoped Update Mandate（`openwiki code --update "<定向指令>"`）**：硬性局部生成指令（`agent/index.ts:231` 自动置 `force: Boolean(userMessage?.trim())` 跳过 noop），可只生成/修改指定单页及必要导航，不触碰无关页面。
3. **Claims 证据指纹 + 页面级基线窗口（`.claims/` + `.page-manifest.json`）**：0-LLM 预检失效证据，且 `repository-run.ts:461-471` 在老仓有合法 `.last-update.json`（`status:"complete"` + 可读 `gitHead`）时自动种子化 `.page-manifest.json`，增量更新只重编代码实际波及的 1~2 页。

但经代码级核查发现 **2 处引擎级红线缺口** 与 **5 处现网调度瓶颈**：
- **引擎级红线缺口（必须先补齐，同时服务 Plan 3 & Plan 4）**：
  1. **`openwiki/knowledge/` 未在 v0.9.0 引擎排除**：`src/claims/brains/code/paths.ts:105` 的 `isGroundedWikiPage` 未排除 `/openwiki/knowledge/`，导致 AI Planner 可能改写或 `deletePages` 删除人工知识页，并且通过 `knowledge-only` 新增人工文档后会令 `repository-run.ts:487` 的 `hasCompleteBaselineCoverage` 变为 `false`，**彻底破坏 `noop` 预检**；同时 `wiki-replacement.ts:158` 在 `--init` 时会清空整个 `openwiki/`，若 Step 0.5 不从 MySQL 重灌 `human_static` 页，Portal 写入的人工静态页会在 `--init` 后丢失！
  2. **缺少结构化运行摘要输出**：`src/cli/run-log/progress.ts` 在并发模式（`pageConcurrency > 1`）与单页模式输出格式不同，且 `noop` 真实文本是 `Repository wiki is already current`，靠脆弱正则猜日志易误判 `noop` 导致跳过静态发布；应在 `repository-runner.ts` 结束时输出一行机器可读的 `OPENWIKI_RUN_SUMMARY {...}` JSON。
- **每日增量调度 5 处瓶颈**（核查 [cron.go](../../../deploy/unit1-orchestrator/internal/scheduler/cron.go)、[batch_scheduler.go](../../../deploy/unit1-orchestrator/internal/scheduler/batch_scheduler.go) 与 [pipeline.go](../../../deploy/unit1-orchestrator/internal/scheduler/pipeline.go)）：
  1. `cron.go:208` **以及全行批跑主力 `batch_scheduler.go:611`** 都是先 `AcquireSlot` 占槽再查 `GitFetchAndDiff`，大量无变更仓白白阻塞槽位。
  2. 无法区分“只改了知识目录（`.openwikirc`/`doc/knowledge`/`docs`/`wiki`）”与“改了业务源码”，纯文档提交也启动重型 LLM。
  3. 缺少真正区分“会触发重型 `fullReview` 的无有效基线老仓”与“v0.9.0 自动种子化的轻量老仓”的精准配额门控。
  4. `INSTRUCTIONS.md` 若在 `git pull` 前直接覆写到被 Git 追踪的目录，会导致 `git pull` 因工作树脏文件永久失败。
  5. 缺少走 `pipeline` 仓库互斥锁且带初始化状态校验的定向单页生成入口。

Plan 4 围绕 **“Engine Foundation（引擎写保护 + 结构化遥测）+ Part A（类 Qoder 每仓自定义 Wiki）+ Part B（每日增量五级漏斗）”** 形成完整闭环。

---

## 2. Engine Foundation：v0.9.0 引擎层 2 处外科手术补丁（共享给 Plan 3）

1. **`/openwiki/knowledge/` 引擎级 AI 只读红线**：
   - 在 `src/claims/brains/code/paths.ts` 将 `/openwiki/knowledge/` 排除出 `isGroundedWikiPage()`（AI Planner 不将其纳入规划/删除，不建 `.claims/`，**绝不阻塞 `hasCompleteBaselineCoverage` 与 `noop` 预检**）；
   - 同时保留 `ClaimsStore.discoverRetrievablePages()` 与 `buildGraph()` 对 `/openwiki/knowledge/*.md` 的只读索引能力，确保静态站点与 Plan 3 联邦检索均可查阅。
2. **机器可读运行摘要 `OPENWIKI_RUN_SUMMARY`**：
   - 在 `src/agent/repository-runner.ts` 结束时输出一行单行 JSON：`OPENWIKI_RUN_SUMMARY {"status":"noop|updated|partial","mode":"init|update","pages_updated":N,"pages_deferred":M,"pages_deleted":K}`，彻底消除多并发日志格式变化引起的遥测误判。

---

## 3. Part A：类 Qoder 单仓自定义 Wiki 页面设计

为 Portal 中每一个仓库提供独立的 **「自定义 Wiki」管理面板**（所有接口**统一使用 query 参数** `?repo_id=...`，兼容含多级斜杠的 `repo_id` 如 `bxbank/DEO/xone-auth`；Portal 与 Orchestrator 双端校验 `super_admin` 或所属域 `group_leader` 权限）：

### 3.1 仓库级生成指令（Git-Pull 安全的 `openwiki/INSTRUCTIONS.md`）
- 后管在线编辑并保存至 MySQL `repos.custom_instructions`（内置 4 套行内模板一键填充）。
- **防 `git pull` 脏树冲突机制**：每次构建先检查 `openwiki/INSTRUCTIONS.md` 是否受 Git 追踪——若是则先 `git checkout -- openwiki/INSTRUCTIONS.md` 保证 `git pull` 干净执行，**在 `git pull` 完成后、CLI 启动前**由 `pipeline/builder` 将非空的 `repos.custom_instructions` 原子同步至 `<repo>/openwiki/INSTRUCTIONS.md`（若 DB 为空且文件由 Git 追踪则保留仓库自带文件，不误删）。

### 3.2 自定义 AI 专题页（类似 Qoder Custom Pages）
- 用户配置 `doc_path`（规范至 `/openwiki/<rel>.md`，禁止 `..` 与保留文件及 `/openwiki/knowledge/`）、`title`、`seed_paths`、`prompt`、`kind="ai_dynamic"`。
- 点击 **「立即生成此页」**：
  - 统一经由 **`pipeline.ExecuteScopedPage(ctx, repo, page)`** 执行（**复用 `runningBuilds` 仓库级互斥锁 + `limiter.AcquireSlot`**，杜绝与定时/批跑任务并发写坏 `.run.json`）；
  - **前置状态门控**：若 `!IsWikiComplete(wikiDir)` 或 `HasInterruptedInitRun(wikiDir)`，直接返回 `409 Conflict` 提示先完成基础初始化（避免触发 `repository-run.ts:656` 冲突报错）；
  - 构造硬性 Scoped Update Mandate 调用 `openwiki code --update --print --language <lang> "<scopedPrompt>"`：1~2 分钟内仅生成该单页并落盘 `.claims/*.json`，**后续只要关注代码改动，每日增量会自动保鲜此页**！

### 3.3 人工静态专题页（与 Plan 3 统一保鲜模型 + `--init` 永不丢失）
- `kind = "human_static"` 存入 `repo_custom_pages`（**补齐 `owner`、`reviewed_at`、`review_cycle_days`（默认 90 天）**，与 Plan 3 `project_custom_docs` 保鲜模型完全统一）。
- 落盘至 `<repo>/openwiki/knowledge/<rel>`，受引擎级 AI 只读红线保护；保存后立即走 `BuildModeKnowledgeOnly`（0 LLM Token，2 秒发布）。
- **`--init` 防丢保障**：`builder.go` Step 0.5 在每次构建（包括 `--init`、`--update`、`knowledge-only`）时，除灌入 Git `doc/knowledge/` 外，同步从 MySQL 重物化该仓所有 `repo_custom_pages(kind='human_static')`，彻底消除 `wiki-replacement.ts` 清空 `openwiki/` 导致静态页丢失的风险。

---

## 4. Part B：每日增量更新逻辑 v0.9.0 深度迭代

将夜间每日更新流水线（**同时覆盖 `cron.go` 单仓定时 与 `batch_scheduler.go` 633 仓夜间批跑**）升级为 **“五级零浪费漏斗（5-Stage Funnel）”**：

```mermaid
flowchart TD
    T["夜间错峰 Cron (01:00~05:00) / BatchScheduler 批跑"] --> S1["Stage 1: Pre-Slot 轻量预检 (受仓库锁 + 并发上限8保护, 不占重槽位)\npipeline.TryFastSkip(repo)"]
    S1 -- "无提交 & 完整 & 无待细化" --> Skip0["0-Token 毫秒跳过 (<1s, 不占 Slot)"]
    S1 -- "有提交 / 待细化 (复用 GitStatus 不二次 fetch)" --> S2["Stage 2: Git Diff 动态路径分类\nClassifyGitDiff(changedFiles, FindKnowledgeSourceDir)"]
    S2 -- "仅知识目录变更" --> KnowOnly["BuildModeKnowledgeOnly\n(0 LLM Token, 2s 刷新静态页)"]
    S2 -- "仅非代码/忽略目录变更" --> MetaAdvance["推进 gitHead / 走 v0.9.0 0-LLM noop 跳过\n(防止次日重复 diff)"]
    S2 -- "业务代码变更 / 待细化" --> S3["Stage 3: 精准重型迁移配额门控\nNeedsHeavyBaselineMigration() vs daily_baseline_migration_cap"]
    S3 -- "无有效 gitHead 基线且今晚配额已满" --> Defer["顺延明晚迁移 (防 LLM 雪崩, 计数持久化防重启清零)"]
    S3 -- "已有有效基线(含自动种子化) 或 拿到迁移配额" --> S4["Stage 4: 抢占构建槽位 + 同步 INSTRUCTIONS.md + v0.9.0 精准增量\nopenwiki code --update"]
    S4 --> S5["Stage 5: 解析 OPENWIKI_RUN_SUMMARY 机器摘要\nnoop 且静态完好则跳过重导出; 真实更新后通知 Plan 3 标记项目 dirty"]
```

### 5 项核心改造点
1. **双入口 Pre-Slot 零阻塞预检（防竞态、不二次 `git fetch`）**：
   - 封装 `pipeline.TryFastSkip(ctx, repo)`（内含轻型每仓 `preflightMu` + 检查 `runningBuilds` + `max 8` 并发 `git fetch` 信号量），在 **`cron.go` 和 `batch_scheduler.go` 调用 `AcquireSlot` 之前**统一执行；无变更仓库 1 秒内记 `skipped` 零占槽；有变更则把预检得到的 `*GitStatus` 透传进 `ExecuteWithOptions` 避免重复 `git fetch`。
2. **Git Diff 动态路径分流**：
   - 调用现成的 `FindKnowledgeSourceDir(repo.LocalPath)`（兼容 `.openwikirc` → `doc/knowledge/` → `docs/` → `wiki/`）解析真实知识目录；
   - `DiffKnowledgeOnly`（且 `!enrichmentPending`）→ 自动降级为 `BuildModeKnowledgeOnly`（0 LLM Token、2 秒静态发布）；
   - `DiffNonCodeOnly`（仅改 `openwiki/`、`.github/`、`.gitignore`、`*.lock` 等且 `!enrichmentPending`）→ `git pull` 后直接推进 `.last-update.json`（或交由 v0.9.0 0-LLM `noop` 推进 `gitHead`），防止次日反复命中同一提交；
   - `DiffCodeChanged` → 进入 Stage 3/4。
3. **精准重型老仓基线迁移配额（对齐 v0.9.0 自动种子化机制）**：
   - `NeedsHeavyBaselineMigration(repoPath, wikiDir)` 仅当仓库既无 `.page-manifest.json` **且** `.last-update.json` 缺少 `status=="complete"` 或其 `gitHead` 不可读（即真正会触发重型 `fullReview` / `--init`）时返回 `true`；拥有合法 `.last-update.json` 的老仓由 v0.9.0 原生 `seedRepositoryPageManifest` 自动无痛增量，不浪费迁移配额！
   - 仅在通过 Stage 1/2 即将消耗 LLM 时才扣减日配额（`daily_baseline_migration_cap`，默认 `20`，`0`=不限），`cron` 与 `batch_scheduler` 共享配额并持久化当日计数至 `system_settings` 防重启清零。
4. **结构化遥测解析与统一 `build_kind` 枚举**：
   - 优先解析 `OPENWIKI_RUN_SUMMARY {...}`，回退兼容真实 `progress.ts` 单/并发日志；
   - 统一 `builds.build_kind` 枚举覆盖单仓与多仓：`init` / `incremental` / `enrichment` / `scoped_custom` / `knowledge_only` / `noop` / `migration` / `project_digest` / `project_knowledge_only`。
5. **与 Plan 1 / Plan 3 闭环协同**：
   - 若单晚因 `OPENWIKI_RUN_SOFT_BUDGET_SEC` 产生 `pages_deferred > 0`，次日仍被 `IsWikiEnrichmentPending` 放行继续补全；
   - 当 `pages_updated > 0` 或 `knowledge_only` 完成时，触发回调通知 Plan 3 同步 `wiki-workspaces.json` 并标记所属多仓项目 `digest_dirty=1`。
