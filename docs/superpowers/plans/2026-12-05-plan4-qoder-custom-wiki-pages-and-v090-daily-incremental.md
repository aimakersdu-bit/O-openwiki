# Plan 4: 类 Qoder 单仓自定义 Wiki 页面与 v0.9.0 每日增量更新深度迭代 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** （1）在 v0.9.0 引擎层补齐 `/openwiki/knowledge/` AI 只读红线（不阻断 `noop`）与结构化 `OPENWIKI_RUN_SUMMARY` 输出（同时作为 Plan 3 基座）；（2）基于 v0.9.0 原生 `openwiki/INSTRUCTIONS.md` 与 Scoped Update Mandate，为每个仓库打造类 Qoder 自定义生成规范、受仓库互斥锁保护的按需单页 AI 专题生成与防 `--init` 丢失的人工静态知识保鲜面板；（3）围绕 v0.9.0 的 `.claims/`、`.page-manifest.json` 自动种子化机制，将 `cron.go` 与 `batch_scheduler.go` 双入口重构为“Pre-Slot 零阻塞预检 → 动态 Git Diff 分流 → 精准重型迁移配额 → 结构化遥测与 `noop` 零开销跳过”五级漏斗。

**Architecture:**
- **Engine Foundation（Task 1）**：在 `src/claims/brains/code/paths.ts` 将 `/openwiki/knowledge/` 排除出 `isGroundedWikiPage`（AI 不可写/删且不破坏 `hasCompleteBaselineCoverage`），在 `src/agent/repository-runner.ts` 输出单行机器摘要 `OPENWIKI_RUN_SUMMARY {...}`；
- **Part A（Tasks 2~4，类 Qoder 每仓自定义 Wiki）**：幂等扩展 MySQL `repos.custom_instructions`、`builds` 统一遥测列与 `repo_custom_pages` 表（`VARCHAR(191)` 索引安全 + 补齐 `reviewed_at` / `review_cycle_days` 与 Plan 3 保鲜模型统一）；`INSTRUCTIONS.md` 在 `git pull` 之后、CLI 之前安全同步防止脏树阻塞拉代码；定向单页生成经 `pipeline.ExecuteScopedPage` 复用仓库互斥锁与限流槽，并校验基础初始化状态；`builder.go` Step 0.5 每次构建（含 `--init`）自动从 MySQL 重物化 `human_static` 页防丢；所有接口统一采用 `?repo_id=...` query 参数兼容含斜杠的 `repo_id` 并执行双端 RBAC 域校验；
- **Part B（Tasks 5~8，每日增量五级漏斗）**：封装受每仓 `preflightMu` + 并发上限 8 保护的 `pipeline.TryFastSkip`，接入 `cron.go` 与 `batch_scheduler.go` 双入口且复用预检 `*GitStatus` 消除二次 `git fetch`；`ClassifyGitDiff` 调用 `FindKnowledgeSourceDir` 动态识别知识目录并明确处理 `DiffNonCodeOnly`；`NeedsHeavyBaselineMigration` 对齐 v0.9.0 `seedRepositoryPageManifest` 自动种子化逻辑，仅对无合法 `gitHead` 基线的重型老仓启用持久化日配额；`v090_telemetry.go` 优先解析 `OPENWIKI_RUN_SUMMARY`（回退兼容真实 `progress.ts` 单/并发文本）并联动通知 Plan 3。

**Tech Stack:** TypeScript/Node.js v22 ESM (`src/claims/brains/code/paths.ts`, `src/agent/repository-runner.ts`), Go (`deploy/unit1-orchestrator`, `deploy/unit2-portal`), MySQL 5.7+/8.0+, Vanilla JS/HTML (`admin.html`, `admin.js`), `pnpm test`, `go test`.

**关联设计文档:** [`docs/superpowers/specs/2026-12-05-qoder-custom-wiki-and-v090-incremental-update-design.md`](../specs/2026-12-05-qoder-custom-wiki-and-v090-incremental-update-design.md)  
**实施顺序建议:** 优先实施 Plan 4，再实施 Plan 3（Plan 3 复用本计划 Task 1 的引擎层 `/openwiki/knowledge/` 只读保护与 `builds.build_kind` 枚举）。

---

## 文件改造清单

| 路径 | 动作 | 职责 |
|---|---|---|
| `src/claims/brains/code/paths.ts` & `test/claims/` | Modify | 将 `/openwiki/knowledge/` 排除出 `isGroundedWikiPage`（AI 只读不可写/删，且不破坏 `hasCompleteBaselineCoverage` 与 `noop`） |
| `src/agent/repository-runner.ts` & `test/agent/` | Modify | 运行结束时向 stdout 输出单行机器摘要 `OPENWIKI_RUN_SUMMARY {"status":"...","mode":"...","pages_updated":...,"pages_deferred":...}` |
| `deploy/schema.sql` & `deploy/unit1-orchestrator/internal/db/sqlite.go` | Modify | `sqlite.go` `migrate()` 幂等扩展 `repos.custom_instructions`、`builds` 统一遥测列；新建 `repo_custom_pages`（联合索引 `VARCHAR(191)`，含 `reviewed_at` / `review_cycle_days`） |
| `deploy/unit1-orchestrator/internal/db/custom_pages.go` & `_test.go` | Create | `repo_custom_pages` CRUD、路径安全规范化、静态页复核与 `UpdateRepoCustomInstructions` / `UpdateBuildTelemetry` DAO |
| `deploy/unit1-orchestrator/internal/scheduler/builder.go` & `builder_test.go` | Modify | 新增 `BuildRepoScoped`、Git-Pull 安全 `SyncRepoInstructionsFile`、Step 0.5 钩子每次构建（含 `--init`）重物化 MySQL `human_static` 页防丢失 |
| `deploy/unit1-orchestrator/internal/scheduler/pipeline.go` & `pipeline_test.go` | Modify | 新增 `TryFastSkip`（带每仓预检锁 + 并发上限 8 + 复用 `*GitStatus`）、`ExecuteScopedPage`（带仓库互斥锁与初始化状态门控）、Diff 分流、`noop` 跳过静态导出与遥测落库 |
| `deploy/unit1-orchestrator/internal/api/repo_custom_wiki.go` & `_test.go` & `router.go` | Create/Modify | 统一 query 参数端点（`/api/repos/instructions`、`/api/repos/custom-pages`、`/api/repos/custom-pages/generate`、`/api/repos/custom-pages/review`）与域鉴权；`/api/settings/llm-quota` 新增 `daily_baseline_migration_cap` |
| `deploy/unit1-orchestrator/internal/scheduler/diff_classifier.go` & `_test.go` | Create | 结合 `FindKnowledgeSourceDir` 动态识别 `DiffNone` / `DiffNonCodeOnly` / `DiffKnowledgeOnly` / `DiffCodeChanged` |
| `deploy/unit1-orchestrator/internal/scheduler/baseline_guard.go` & `_test.go` | Create | 对齐 v0.9.0 自动种子化的 `NeedsHeavyBaselineMigration(repoPath, wikiDir)` 与持久化日配额 `BaselineMigrationQuota` |
| `deploy/unit1-orchestrator/internal/scheduler/v090_telemetry.go` & `_test.go` | Create | 优先解析 `OPENWIKI_RUN_SUMMARY` JSON，回退兼容真实 `progress.ts` 单页/多页并发与 `Repository wiki is already current` |
| `deploy/unit1-orchestrator/internal/scheduler/cron.go` & `batch_scheduler.go` | Modify | 双入口接入 Pre-Slot `TryFastSkip` 与共享持久化 `BaselineMigrationQuota` |
| `deploy/unit2-portal/internal/api/router.go` & `repos.go` & `public/admin.html`, `js/admin.js`, `js/api.js` | Modify | 注册并域鉴权代理自定义 Wiki 路由；Portal 类 Qoder 单仓「自定义 Wiki」三 Tab 抽屉（含人工静态页保鲜标黄）与每日增量看板 |

---

## Engine Foundation: v0.9.0 引擎级写保护与结构化摘要（Task 1）

---

### Task 1: `/openwiki/knowledge/` AI 只读保护与 `OPENWIKI_RUN_SUMMARY` 输出

**Files:**
- Modify: `src/claims/brains/code/paths.ts`
- Modify: `src/agent/repository-runner.ts`
- Modify: `test/claims/brains/code/paths.test.ts`（或同目录已有测试文件）

- [ ] **Step 1: 编写失败单测验证 `/openwiki/knowledge/*` 被排除出 `isGroundedWikiPage`**

在测试中增加断言：
```ts
expect(isGroundedWikiPage("/openwiki/knowledge/billing-rules.md")).toBe(false);
expect(isGroundedWikiPage("/openwiki/knowledge/ops/runbook.md")).toBe(false);
expect(isGroundedWikiPage("/openwiki/workflows/settlement.md")).toBe(true);
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki && pnpm test test/claims/`  
Expected: FAIL，当前 `isGroundedWikiPage("/openwiki/knowledge/billing-rules.md")` 返回 `true`。

- [ ] **Step 3: 修改 `src/claims/brains/code/paths.ts` 与 `src/agent/repository-runner.ts`**

1. 在 `src/claims/brains/code/paths.ts` 增加人类静态知识目录红线：

```ts
export const PROTECTED_HUMAN_WIKI_PREFIX = "/openwiki/knowledge/";

export function isGroundedWikiPage(page: string): boolean {
  const slashed = page.replace(/\\/gu, "/");
  if (hasTraversalSegment(slashed)) {
    return false;
  }
  const normalized = path.posix.normalize(`/${slashed.replace(/^\/+/, "")}`);
  const normalizedLower = normalized.toLowerCase();
  const basename = path.posix.basename(normalizedLower);
  const segments = normalizedLower.split("/");
  return (
    normalized.startsWith("/openwiki/") &&
    !normalizedLower.startsWith(PROTECTED_HUMAN_WIKI_PREFIX) &&
    normalized.endsWith(".md") &&
    !segments.includes(CLAIMS_DIRECTORY) &&
    !RESERVED_WIKI_FILES.has(basename)
  );
}
```

效果：v0.9.0 Planner 既不会将 `/openwiki/knowledge/*` 纳入规划/删除，也不会因为 `knowledge-only` 新增了人工页而导致 `repository-run.ts:487` 的 `hasCompleteBaselineCoverage` 失败破坏 `noop`！

2. 在 `src/agent/repository-runner.ts` 的 `runNativeRepositoryGeneration` 两条返回分支均发出一条结构化事件（由 `--print` 写入 stdout）：
   - `noop` 分支（L377 后）：
     ```ts
     options.onEvent?.({
       type: "text",
       source: "main",
       text: `OPENWIKI_RUN_SUMMARY ${JSON.stringify({ status: "noop", mode: options.mode, pages_updated: 0, pages_deferred: 0, pages_deleted: 0 })}\n`,
     });
     ```
   - 完成分支（L423 前）：统计本次 plan 中 `status === "complete"`（`pagesUpdated`）、`skippedPageSnapshots.length`（`pagesDeferred`）与 `deletePages.length`（`pagesDeleted`），输出：
     ```ts
     const summaryStatus = pagesDeferred > 0 ? "partial" : pagesUpdated === 0 && pagesDeleted === 0 ? "noop" : "updated";
     options.onEvent?.({
       type: "text",
       source: "main",
       text: `OPENWIKI_RUN_SUMMARY ${JSON.stringify({ status: summaryStatus, mode: options.mode, pages_updated: pagesUpdated, pages_deferred: pagesDeferred, pages_deleted: pagesDeleted })}\n`,
     });
     ```

- [ ] **Step 4: 运行全量相关测试并重建 `dist/`**

Run: `cd /Users/bigc/openwiki && pnpm test test/claims/ test/generation/repository-run.test.ts && pnpm run build`  
Expected: PASS，构建成功。

- [ ] **Step 5: 提交 Task 1**

```bash
git add src/claims/brains/code/paths.ts src/agent/repository-runner.ts test/
git commit -m "feat(engine): protect /openwiki/knowledge from AI writes/noop-breaks and emit structured OPENWIKI_RUN_SUMMARY"
```

---

## Part A: 类 Qoder 单仓自定义 Wiki 页面与知识生成（Tasks 2~4）

---

### Task 2: MySQL `repo_custom_pages` 表、Git-Pull 安全 `INSTRUCTIONS.md` 同步与数据层

**Files:**
- Modify: `deploy/schema.sql`
- Modify: `deploy/unit1-orchestrator/internal/db/sqlite.go`
- Create: `deploy/unit1-orchestrator/internal/db/custom_pages.go`
- Create: `deploy/unit1-orchestrator/internal/db/custom_pages_test.go`

- [ ] **Step 1: 在 `sqlite.go` `migrate()` 幂等追加字段与新表（兼容 MySQL 5.7 索引长度 + 统一保鲜字段）**

在 `sqlite.go` `migrate()` 中追加（忽略 MySQL Error 1060），并同步更新 `deploy/schema.sql`：

```sql
-- sqlite.go migrate() 增量幂等迁移:
ALTER TABLE repos  ADD COLUMN custom_instructions MEDIUMTEXT NULL;
ALTER TABLE builds ADD COLUMN build_kind          VARCHAR(32) NOT NULL DEFAULT 'incremental';
-- 统一枚举覆盖单仓与多仓: init|incremental|enrichment|scoped_custom|knowledge_only|noop|migration|project_digest|project_knowledge_only
ALTER TABLE builds ADD COLUMN pages_updated       INT         NOT NULL DEFAULT 0;
ALTER TABLE builds ADD COLUMN pages_deferred      INT         NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS repo_custom_pages (
    id                INT AUTO_INCREMENT PRIMARY KEY,
    repo_id           VARCHAR(191) NOT NULL,
    doc_path          VARCHAR(191) NOT NULL,               -- e.g. '/openwiki/workflows/settlement.md' (ai_dynamic) 或 'ops/runbook.md' (human_static)
    title             VARCHAR(255) NOT NULL,
    kind              VARCHAR(32)  NOT NULL DEFAULT 'ai_dynamic', -- 'ai_dynamic' | 'human_static'
    seed_paths        TEXT         NULL,                   -- JSON array of repo-relative paths
    prompt            MEDIUMTEXT   NULL,                   -- AI custom generation instructions (for ai_dynamic)
    static_content    MEDIUMTEXT   NULL,                   -- Human-authored Markdown (for human_static)
    owner             VARCHAR(128) NOT NULL DEFAULT '',
    reviewed_at       DATETIME     NULL,                   -- 人工静态页最近复核时间（与 Plan 3 统一）
    review_cycle_days INT          NOT NULL DEFAULT 90,    -- 复核周期（天）
    last_generated_at DATETIME     NULL,
    created_at        DATETIME     DEFAULT CURRENT_TIMESTAMP,
    updated_at        DATETIME     DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    UNIQUE KEY uk_repo_custom_page (repo_id, doc_path)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
```

- [ ] **Step 2: 编写 `NormalizeCustomDocPath` 与 `SyncRepoInstructionsFile` 失败单测**

创建 `deploy/unit1-orchestrator/internal/db/custom_pages_test.go`：

```go
package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeCustomDocPathRejectsUnsafeAndReservedPaths(t *testing.T) {
	got, err := NormalizeCustomDocPath("ai_dynamic", "workflows/clearing.md")
	if err != nil || got != "/openwiki/workflows/clearing.md" {
		t.Fatalf("expected /openwiki/workflows/clearing.md, got %q err=%v", got, err)
	}
	// AI dynamic page must not target human-owned knowledge/ or reserved files
	for _, bad := range []string{"../../etc/passwd", "quickstart.md", "INSTRUCTIONS.md", "knowledge/manual.md", ".claims/x.md"} {
		if _, err := NormalizeCustomDocPath("ai_dynamic", bad); err == nil {
			t.Fatalf("expected ai_dynamic path %q rejected", bad)
		}
	}
	// Human static page normalizes cleanly to relative path under knowledge/
	hgot, err := NormalizeCustomDocPath("human_static", "ops/runbook.md")
	if err != nil || hgot != "ops/runbook.md" {
		t.Fatalf("expected ops/runbook.md, got %q err=%v", hgot, err)
	}
	if _, err := NormalizeCustomDocPath("human_static", "../escape.md"); err == nil {
		t.Fatalf("expected traversal rejected for human_static")
	}
}
```

- [ ] **Step 3: 运行单测确认失败，随后实现 `deploy/unit1-orchestrator/internal/db/custom_pages.go`**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/db -run TestNormalizeCustomDocPath -v`  
实现 `RepoCustomPage` 模型、`NormalizeCustomDocPath(kind, raw)` 及完整 DAO：`UpsertRepoCustomPage`、`ListRepoCustomPages`、`GetRepoCustomPage`、`DeleteRepoCustomPage`、`MarkRepoCustomPageGenerated`、`MarkRepoCustomPageReviewed`、`UpdateRepoCustomInstructions`、`UpdateBuildTelemetry`（并在 `GetRepo`/`ListRepos` 读写 `COALESCE(custom_instructions, '')`）。

- [ ] **Step 4: 运行单测并提交 Task 2**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/db -v`  
Expected: PASS。

```bash
git add deploy/schema.sql deploy/unit1-orchestrator/internal/db
git commit -m "feat(db): add repo_custom_pages with freshness fields, unified build_kind columns, and path guards"
```

---

### Task 3: `pipeline.ExecuteScopedPage`、防 `--init` 丢静态页、Git-Pull 安全 `INSTRUCTIONS.md` 与自定义 Wiki API

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/scheduler/builder.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/builder_test.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/pipeline.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/git.go`
- Create: `deploy/unit1-orchestrator/internal/api/repo_custom_wiki.go`
- Create: `deploy/unit1-orchestrator/internal/api/repo_custom_wiki_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`

- [ ] **Step 1: 编写失败单测覆盖定向单页生成、中断/未初始化拦截、Step 0.5 MySQL 静态页防丢与 Git 追踪安全同步**

在 `builder_test.go` 追加 3 个单测：
1. `TestBuildRepoScopedPassesScopedMandateToCLI`：验证 `BuildRepoScoped` 传入 `--update --print --language zh-CN "<scopedPrompt>"` 并输出 `BuildKind == "scoped_custom"`；
2. `TestStep05RematerializesHumanStaticPagesAfterInitWipe`：模拟 `--init` 清空 `openwiki/` 后，Step 0.5 钩子仍将 MySQL `repo_custom_pages(kind='human_static')` 重新物化到 `<repo>/openwiki/knowledge/<rel>` 并完整导出至静态图谱；
3. `TestGitSafeSyncInstructionsPreservesTrackedFileOnPull`：验证在真实临时 git 仓中，即使仓库自身提交了 `openwiki/INSTRUCTIONS.md`，先执行 `RestoreTrackedInstructionsBeforePull` 再 `GitPull` 不会因脏树报错，拉取后再由 DB 同步覆盖非空自定义指令。

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -run "TestBuildRepoScoped|TestStep05Rematerializes|TestGitSafeSyncInstructions" -v`  
Expected: FAIL。

- [ ] **Step 3: 实现引擎与 API 改造**

1. **Git-Pull 安全 `INSTRUCTIONS.md` 同步**（`git.go` & `builder.go` & `pipeline.go`）：
   - `RestoreTrackedInstructionsBeforePull(repoPath)`：若 `git ls-files --error-unmatch openwiki/INSTRUCTIONS.md` 返回 0，先执行 `git checkout -- openwiki/INSTRUCTIONS.md`，彻底杜绝本地覆写导致 `git pull` 冲突失败；
   - `SyncRepoInstructionsBeforeBuild(repoPath, wikiDir, customInstructions)`：在 `GitPull` 完成后、CLI 启动前调用——若 `strings.TrimSpace(customInstructions) != ""`，原子写入 `<wikiDir>/INSTRUCTIONS.md`；若为空且文件未被 Git 追踪，清理残留的旧平台指令文件（若被 Git 追踪则保留仓库自带文件）。
2. **防 `--init` 清空 MySQL 静态页**（`builder.go` Step 0.5）：
   - `Builder` 新增可选回调 `SetHumanStaticMaterializer(fn func(repoID, wikiDir string) (int, error))`（在 `main.go` 注入，查询 `db.ListRepoCustomPages(repoID)` 中 `kind == "human_static"` 的文档并经 `normalizeMarkdown` 原子写入 `<wikiDir>/knowledge/<doc_path>`，禁止路径穿越）；
   - 每次构建 Step 0.5（包括 `--init` 清空重跑后、`--update` 与 `knowledge-only`）都自动执行该钩子，保障 Portal 创建的人工静态页永不丢失。
3. **受仓库互斥锁保护的 `pipeline.ExecuteScopedPage(ctx, repo, page)`**（`pipeline.go` & `builder.go`）：
   - **前置状态门控**：若 `!p.builder.IsWikiComplete(repo.WikiDir) || HasInterruptedInitRun(repo.WikiDir)`，立即返回 `ErrRepoNotInitializedForScopedUpdate`（API 映射为 HTTP `409 Conflict`），绝不触发 v0.9.0 `conflict` 崩溃；
   - 获取 `p.runningBuilds[repo.ID]` 仓库互斥锁 + `p.rateLimiter.AcquireSlot(ctx)`，创建 `builds` 记录（`build_kind="scoped_custom"`），同步 `INSTRUCTIONS.md`，调用 `b.BuildRepoScoped(...)` 执行 `openwiki code --update --print --language <lang> "<scopedPrompt>"` 并原子发布静态站点，成功后 `MarkRepoCustomPageGenerated` 并触发 `onRepoUpdated` 回调通知 Plan 3。
4. **统一 Query 参数 API + 域级 RBAC 校验**（`api/repo_custom_wiki.go` & `router.go`）：
   - 全部统一使用 `?repo_id=...`（完美支持含斜杠的 `repo_id` 如 `bxbank/DEO/xone-auth`）：
     - `GET/PUT /api/repos/instructions?repo_id=...`（`GET` 返回当前规范 + 4 套行内内置模板；`PUT` 落库并在非追踪场景实时预同步）；
     - `GET/POST/DELETE /api/repos/custom-pages?repo_id=...&id=...`；
     - `POST /api/repos/custom-pages/generate?repo_id=...&id=...`（`human_static` 走 `BuildModeKnowledgeOnly` 2 秒发布，`ai_dynamic` 异步走 `pipeline.ExecuteScopedPage`，遇未初始化返回 `409`，遇构建中返回 `409`）；
     - `POST /api/repos/custom-pages/review?repo_id=...&id=...`（更新人工静态页 `reviewed_at`）。
   - 所有端点校验 `authCtx.Role == "super_admin" || authCtx.Role == "admin" || authCtx.IsDomainAuthorized(repo.BusinessDomain)`。

- [ ] **Step 4: 运行单测并提交 Task 3**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler ./internal/api -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/scheduler deploy/unit1-orchestrator/internal/api deploy/unit1-orchestrator/main.go
git commit -m "feat(custom-wiki): add repo-locked ExecuteScopedPage, init-safe human_static sync, and query-param APIs"
```

---

### Task 4: Portal 路由注册与类 Qoder 单仓「自定义 Wiki」管理界面

**Files:**
- Modify: `deploy/unit2-portal/internal/api/router.go`
- Modify: `deploy/unit2-portal/internal/api/repos.go`
- Modify: `deploy/unit2-portal/public/admin.html`
- Modify: `deploy/unit2-portal/public/js/api.js`
- Modify: `deploy/unit2-portal/public/js/admin.js`

- [ ] **Step 1: 在 `unit2-portal/internal/api/router.go` 与 `repos.go` 显式注册并鉴权代理新接口**

显式注册 `/api/repos/instructions`、`/api/repos/custom-pages`、`/api/repos/custom-pages/generate`、`/api/repos/custom-pages/review`（避免被默认 `/api/` 反代绕过审计与权限检查），允许 `super_admin` 与 `group_leader` 访问并透传 HMAC 身份头给 Orchestrator 做精确的仓库业务域二次校验，同时记录操作审计日志（`repo.instructions.update`、`repo.custom_page.generate` 等）。

- [ ] **Step 2: 在 `admin.html` / `admin.js` / `api.js` 增加单仓「自定义 Wiki」按钮与三 Tab 抽屉**

- **Tab 1（生成规范 `INSTRUCTIONS.md`）**：多行编辑器 + 4 套行内模板一键填入（清结算链路 / 接口契约 / 安全合规 / 故障排查）+ 保存按钮。
- **Tab 2（自定义 AI 专题页）**：表格展示路径、标题、关注代码目录、最近生成时间；支持「+ 新增专题页」与每行「立即生成此页」（遇 409 未初始化自动提示先执行基础构建）。
- **Tab 3（人工静态知识页）**：在线编辑/上传 Markdown，保存走 `knowledge-only` 2 秒发布，展示「AI 只读受保护」标识、责任人 `owner`、保鲜状态徽标与「标记已复核」按钮（与 Plan 3 交互完全一致）。

- [ ] **Step 3: 运行 Portal 单测并提交 Task 4**

Run: `cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./...`  
Expected: PASS。

```bash
git add deploy/unit2-portal
git commit -m "feat(portal): add Qoder-style per-repo custom wiki drawer and RBAC proxy routes"
```

---

## Part B: 每日增量更新逻辑 v0.9.0 深度迭代（Tasks 5~8）

---

### Task 5: 双入口 Pre-Slot 零阻塞预检（`cron` + `batch_scheduler`）与动态 Git Diff 智能分流

**Files:**
- Create: `deploy/unit1-orchestrator/internal/scheduler/diff_classifier.go`
- Create: `deploy/unit1-orchestrator/internal/scheduler/diff_classifier_test.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/pipeline.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/cron.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/batch_scheduler.go`

- [ ] **Step 1: 编写动态知识目录识别与 `TryFastSkip` 并发锁保护的失败单测**

创建 `deploy/unit1-orchestrator/internal/scheduler/diff_classifier_test.go`：

```go
package scheduler

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyGitDiffUsesDynamicKnowledgeDir(t *testing.T) {
	// 1. Repository with custom .openwikirc knowledge_dir = "bank-docs/specs"
	repoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repoDir, "bank-docs", "specs"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, ".openwikirc"), []byte(`{"knowledge_dir":"bank-docs/specs"}`), 0o644)

	relKnowledge := ResolveKnowledgeRelDir(repoDir)
	if relKnowledge != "bank-docs/specs" {
		t.Fatalf("expected bank-docs/specs, got %q", relKnowledge)
	}
	if got := ClassifyGitDiff([]string{"bank-docs/specs/clearing.md", "bank-docs/specs/flow.png"}, relKnowledge); got != DiffKnowledgeOnly {
		t.Fatalf("expected DiffKnowledgeOnly, got %s", got)
	}
	if got := ClassifyGitDiff([]string{"openwiki/quickstart.md", ".github/workflows/ci.yml", "pnpm-lock.yaml"}, relKnowledge); got != DiffNonCodeOnly {
		t.Fatalf("expected DiffNonCodeOnly, got %s", got)
	}
	if got := ClassifyGitDiff([]string{"bank-docs/specs/clearing.md", "src/settle.go"}, relKnowledge); got != DiffCodeChanged {
		t.Fatalf("expected DiffCodeChanged, got %s", got)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -run TestClassifyGitDiff -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `diff_classifier.go`、`pipeline.TryFastSkip` 并接入 `cron.go` 与 `batch_scheduler.go`**

1. **`diff_classifier.go`**：
   - `ResolveKnowledgeRelDir(repoPath string) string`：调用现成的 `FindKnowledgeSourceDir(repoPath)` 转成 POSIX 相对路径（兜底 `"doc/knowledge"`），自动兼容 `.openwikirc` → `doc/knowledge/` → `docs/` → `wiki/`；
   - `ListGitChangedFiles(repoPath, oldHead, newHead string)`：执行 `git diff --name-only <oldHead>..<newHead>`；
   - `ClassifyGitDiff(changedFiles []string, knowledgeRelDir string) DiffCategory`：`DiffNone` / `DiffKnowledgeOnly` / `DiffNonCodeOnly` / `DiffCodeChanged`。
2. **并发安全的 `pipeline.TryFastSkip(ctx, repo)`**（`pipeline.go`）：
   - 内置轻型并发信号量（`preflightSem = make(chan struct{}, 8)`，限制同时 `git fetch` 数）与每仓预检锁（并先检查 `p.runningBuilds[repo.ID]`，若该仓正在构建则直接返回 `AlreadyRunning: true`，彻底避免 `.git/index.lock` 竞态）；
   - 若本地 `.git` 存在，执行一次 `GitFetchAndDiff(repo.LocalPath, repo.Branch)`；
   - 无更新且 `CanSkipUnchangedBuild(prevSuccess, wikiComplete, staticComplete, enrichmentPending)` 为 `true` → 直接写一条 `skipped`（`build_kind="noop"`）记录、累加 `SavedTokens` 统计并返回 `Skipped: true`（**0 槽位等待**）；
   - 否则将获取到的 `*GitStatus` 透传返回，后续进入 `ExecuteWithOptions(ctx, repo, opts{PrefetchedGitStatus: status})` **直接复用，绝不重复 `git fetch`**！
3. **双入口接入 Pre-Slot 预检**：
   - **`cron.go:205`（`runBuildWithMode`）**：当 `!force && mode == BuildModeFull` 时，先调 `p.TryFastSkip(ctx, &repo)`，命中跳过直接返回，不调用 `s.limiter.AcquireSlot`；
   - **`batch_scheduler.go:611`（`runBatchLoop`）**：在 `bs.limiter.AcquireSlot(ctx)` **之前**先调 `bs.pipeline.TryFastSkip(ctx, repo)`，命中跳过直接 `UpdateBatchTaskStatus(..., "skipped", ...)` 释放批跑进度，把全部重型槽位留给真正有代码改动的仓库！
4. **`pipeline.go` 拉取代码后智能分流**：
   - `GitPull` 前先调用 `RestoreTrackedInstructionsBeforePull(repo.LocalPath)`；
   - 拉取成功后解析 `ListGitChangedFiles` + `ClassifyGitDiff(changedFiles, ResolveKnowledgeRelDir(repo.LocalPath))`：
     - **`DiffKnowledgeOnly`（且 `!enrichmentPending`）** → 自动降级为 `BuildModeKnowledgeOnly`（0 LLM Token、2 秒静态发布、`build_kind="knowledge_only"`）；
     - **`DiffNonCodeOnly`（且 `!enrichmentPending && wikiComplete && staticComplete`）** → 直接调用轻量 `AdvanceLastUpdateGitHead(repo.WikiDir, status.RemoteHead)` 推进 `.last-update.json` 中的 `gitHead`（不改文档、0 LLM Token），记 `skipped`（`build_kind="noop"`），防止次日重复 diff 到同一批 CI/lockfile 提交！
     - **`DiffCodeChanged`** → 进入 Stage 3/4 v0.9.0 精准增量更新。

- [ ] **Step 4: 运行单测并提交 Task 5**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/scheduler
git commit -m "perf(scheduler): add repo-locked pre-slot TryFastSkip for cron+batch and dynamic git diff fast paths"
```

---

### Task 6: 对齐 v0.9.0 自动种子化的重型迁移检测与持久化日配额

**Files:**
- Create: `deploy/unit1-orchestrator/internal/scheduler/baseline_guard.go`
- Create: `deploy/unit1-orchestrator/internal/scheduler/baseline_guard_test.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/pipeline.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/cron.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/batch_scheduler.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`

- [ ] **Step 1: 编写精准区分“自动种子化老仓 vs 真正重型无基线老仓”的失败单测**

创建 `deploy/unit1-orchestrator/internal/scheduler/baseline_guard_test.go`：

```go
package scheduler

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNeedsHeavyBaselineMigrationMatchesV090AutoSeeding(t *testing.T) {
	// Create a real git repo with 1 commit
	repoDir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v %s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	run("init")
	_ = os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main"), 0o644)
	run("add", ".")
	run("commit", "-m", "init")
	head := run("rev-parse", "HEAD")

	// Case 1: Legacy v0.5 repo WITHOUT .page-manifest.json, WITH valid complete .last-update.json & readable gitHead
	// -> v0.9.0 auto-seeds manifest without fullReview, so NeedsHeavyBaselineMigration MUST be false!
	wikiSeedable := filepath.Join(repoDir, "openwiki")
	_ = os.MkdirAll(wikiSeedable, 0o755)
	_ = os.WriteFile(filepath.Join(wikiSeedable, ".last-update.json"), []byte(`{"status":"complete","gitHead":"`+head+`"}`), 0o644)
	if NeedsHeavyBaselineMigration(repoDir, wikiSeedable) {
		t.Fatalf("legacy repo with complete .last-update.json and readable gitHead is auto-seeded by v0.9.0; must NOT consume heavy quota")
	}

	// Case 2: Legacy repo missing gitHead or with interrupted status -> triggers heavy fullReview/init -> MUST be true!
	_ = os.WriteFile(filepath.Join(wikiSeedable, ".last-update.json"), []byte(`{"status":"complete","gitHead":""}`), 0o644)
	if !NeedsHeavyBaselineMigration(repoDir, wikiSeedable) {
		t.Fatalf("legacy repo without gitHead must be flagged as heavy baseline migration")
	}

	// Case 3: Quota enforcement & day reset
	q := NewBaselineMigrationQuota(2, nil)
	day1 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	if !q.TryConsume(day1) || !q.TryConsume(day1) {
		t.Fatalf("first 2 heavy migrations should pass")
	}
	if q.TryConsume(day1) {
		t.Fatalf("3rd heavy migration on same day should be deferred")
	}
	if !q.TryConsume(day1.AddDate(0, 0, 1)) {
		t.Fatalf("quota should reset on next calendar day")
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -run TestNeedsHeavyBaselineMigration -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `baseline_guard.go` 并挂载到共享 `pipeline`、`cron`、`batch_scheduler` 与 `/api/settings/llm-quota`**

1. `NeedsHeavyBaselineMigration(repoPath, wikiDir string) bool`：
   - 若 `.page-manifest.json` 存在且非空 → `false`；
   - 若 `.last-update.json` 解析出 `status == "complete"` 且 `gitHead != ""` 且 `git -C <repoPath> cat-file -e <gitHead>^{commit}` 成功 → `false`（v0.9.0 自动种子化，轻量增量）；
   - 其余情况 → `true`（真正需要重型基线重建/fullReview）。
2. `BaselineMigrationQuota`：
   - 由 `BuildPipeline` 统一持有（`cron` 与 `batch_scheduler` 天然共享同一个配额实例）；
   - 支持持久化读写当日计数到 `system_settings`（键 `baseline_migration_used_YYYY-MM-DD`），Orchestrator 重启后不会双倍击穿配额；
   - **消耗时机精准**：仅在非强制构建通过了 Pre-Slot 预检与 `ClassifyGitDiff`（确认不是 `DiffKnowledgeOnly` 也不是 `DiffNonCodeOnly`）、真正即将调用 LLM 之前检查并消耗；名额满则记 `skipped`（日志说明 `Deferring heavy baseline migration to next night`）并释放槽位。
3. 在 `router.go` 的 `/api/settings/llm-quota` 支持热配置 `daily_baseline_migration_cap`（默认 `20`，`0`=不限）。

- [ ] **Step 4: 运行单测并提交 Task 6**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler ./internal/api -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/scheduler deploy/unit1-orchestrator/internal/api
git commit -m "feat(scheduler): add v0.9.0-accurate heavy baseline migration guard with persistent daily quota"
```

---

### Task 7: `v090_telemetry.go` 结构化遥测解析、`noop` 零开销跳过与 Plan 3 联动钩子

**Files:**
- Create: `deploy/unit1-orchestrator/internal/scheduler/v090_telemetry.go`
- Create: `deploy/unit1-orchestrator/internal/scheduler/v090_telemetry_test.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/builder.go`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/pipeline.go`

- [ ] **Step 1: 编写覆盖机器摘要、真实单页/并发日志与真实 `noop` 文本的失败单测**

创建 `deploy/unit1-orchestrator/internal/scheduler/v090_telemetry_test.go`：

```go
package scheduler

import "testing"

func TestParseV090BuildTelemetryHandlesSummaryAndFallbackFormats(t *testing.T) {
	// 1. Primary: structured OPENWIKI_RUN_SUMMARY JSON
	structured := `Planning repository wiki
Documenting 2 of 4 · 2 in flight: /openwiki/a.md, /openwiki/b.md
OPENWIKI_RUN_SUMMARY {"status":"partial","mode":"update","pages_updated":2,"pages_deferred":2,"pages_deleted":0}`
	tel := ParseV090BuildTelemetry(structured)
	if tel.PagesUpdated != 2 || tel.PagesDeferred != 2 || tel.IsNoop {
		t.Fatalf("unexpected structured telemetry: %+v", tel)
	}

	// 2. Fallback: real v0.9.0 noop print text from src/cli/run-log/progress.ts
	noopReal := "Planning repository wiki\nRepository wiki is already current\n"
	telNoop := ParseV090BuildTelemetry(noopReal)
	if !telNoop.IsNoop || telNoop.PagesUpdated != 0 {
		t.Fatalf("expected noop for real v0.9.0 text, got %+v", telNoop)
	}

	// 3. Fallback: concurrent progress format MUST NOT be misclassified as 0 pages / noop
	concurrent := "Planning repository wiki\nDocumenting 1 of 3 · 2 in flight: /openwiki/architecture/core.md, /openwiki/workflows/pay.md\nFinalizing repository wiki\n"
	telConc := ParseV090BuildTelemetry(concurrent)
	if telConc.IsNoop || telConc.PagesUpdated < 2 {
		t.Fatalf("concurrent progress must not be miscounted as noop: %+v", telConc)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -run TestParseV090BuildTelemetry -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `v090_telemetry.go` 并接入 `builder.go`、`pipeline.go`**

1. `v090_telemetry.go`：
   - 第一优先级：解析最后一条 `OPENWIKI_RUN_SUMMARY (\{.*\})` JSON；
   - 回退解析：同时匹配 `Documenting page \d+ of \d+ · (/openwiki/[^\s]+)` 与并发格式 `in flight: ([^\n]+)`（提取所有 `/openwiki/...md` 去重），匹配 `Deferred (/openwiki/[^\s]+)`，仅在明确出现 `"Repository wiki is already current"` / `"Repository wiki needs no changes"` 且 `PagesUpdated == 0 && PagesDeferred == 0` 时置 `IsNoop = true`（绝不盲猜 `noop` 导致漏发布！）。
2. `builder.go`：
   - `BuildResult` 新增 `BuildKind string`、`PagesUpdated int`、`PagesDeferred int`、`IsNoop bool`；
   - Step 1（`--update`）完成后：仅当 `tel.IsNoop && !knowledgeIngested && b.IsStaticOutputComplete(repoID)` 时，安全跳过冗余 Step 2~5 静态导出，返回 `Success=true, IsNoop=true, BuildKind="noop"`。
3. `pipeline.go`：
   - 结束时落库 `UpdateBuildTelemetry(buildID, buildKind, pagesUpdated, pagesDeferred)`；若 `buildRes.IsNoop` 标记 `status = "skipped"`；
   - 当 `buildRes.Success && (buildRes.PagesUpdated > 0 || effectiveMode == BuildModeKnowledgeOnly)` 时，触发可选回调 `onRepoWikiChanged(repo.ID)` 供 Plan 3 同步 `wiki-workspaces.json` 并标记所属多仓项目 `digest_dirty=1`。

- [ ] **Step 4: 运行单测并提交 Task 7**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/scheduler
git commit -m "feat(scheduler): parse structured OPENWIKI_RUN_SUMMARY, safely skip export on noop, and notify project sync"
```

---

### Task 8: 后管每日增量统计展示与 ECS 端到端全链路验收清单

**Files:**
- Modify: `deploy/unit2-portal/public/admin.html`
- Modify: `deploy/unit2-portal/public/js/admin.js`

- [ ] **Step 1: 在后管系统设置与构建历史表中展示 v0.9.0 增量指标**

1. 系统设置表单增加 `daily_baseline_migration_cap`（重型无基线老仓每晚迁移上限，默认 `20`，`0`=不限，热生效）。
2. 构建历史表格增加 `构建类型`（`init` / `精准增量` / `断点细化` / `定向专题` / `纯知识` / `零变更跳过` / `重型迁移` / `项目摘要` / `项目纯知识`）与 `更新/延迟页数`（如 `2 页 / 0 延迟`）两列。

- [ ] **Step 2: ECS 端到端全链路验收清单**

1. **引擎只读保护 + `--init` 不丢人工页验收**：
   - 在 Portal 新增一篇单仓 `human_static` 页，验证 2 秒内发布至 `/openwiki/knowledge/...`；
   - 随后触发一次普通 `--update`（无代码改动），确认 v0.9.0 依然返回 `OPENWIKI_RUN_SUMMARY {"status":"noop",...}`（证明人工知识页**未破坏 `noop`** 且未被 AI 改动）；
   - 再强制触发一次 `--init`，确认重建完成后 `openwiki/knowledge/` 中的该人工静态页自动由 Step 0.5 重物化并完整保留！
2. **类 Qoder 自定义指令 + Git-Pull 安全性验收**：
   - 保存仓库生成规范并确认写入 `INSTRUCTIONS.md`；在 git-tracked `INSTRUCTIONS.md` 的测试仓推送新提交后触发增量构建，验证 `git pull` 零冲突且新指令生效。
3. **自定义 AI 专题页定向生成 + 互斥锁 + 自动保鲜验收**：
   - 未初始化仓点击「立即生成此页」→ 返回 `409` 清晰提示；
   - 已初始化仓新增 `/openwiki/workflows/custom-check.md` 点击「立即生成此页」→ 1~2 分钟内仅生成该单页（其它页 `mtime` 不变、`build_kind=scoped_custom`、`pages_updated=1`），静态图谱立即出现并落盘 `.claims/workflows/custom-check.json`。
4. **每日增量五级漏斗（Cron + BatchScheduler 双入口）验收**：
   - 无代码提交触发 Cron 与 Batch → Pre-Slot 1 秒内 `skipped`（日志验证**未占用 Slot**）；
   - 仅修改 `.openwikirc` / `doc/knowledge/` 推送提交 → 自动分流 `BuildModeKnowledgeOnly`（0 LLM Token、2 秒发布）；
   - 仅修改 `.github/workflows/ci.yml` → `DiffNonCodeOnly` 0-LLM 推进 `gitHead` 且次日不再重复 diff；
   - 仅修改 1 个业务源码文件 → v0.9.0 `--update` 仅重编受影响的 1~2 页，日志打出 `OPENWIKI_RUN_SUMMARY {"status":"updated","mode":"update","pages_updated":1~2,...}`，耗时从原来 15 分钟降至 1~2 分钟！

- [ ] **Step 3: 运行测试并提交 Task 8**

Run: `cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./...`  
Expected: PASS。

```bash
git add deploy/unit2-portal/public/admin.html deploy/unit2-portal/public/js/admin.js
git commit -m "feat(portal): display v0.9.0 incremental telemetry and daily heavy migration cap setting"
```
