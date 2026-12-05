# Plan 1: QA 内存护栏、渐进式保底编译与单机安全缩容（24c48g → 8c16g）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在单机形态下同时达成两个目标：（1）为 `unit1-orchestrator` 的 QA 守护进程管理器补齐 V8 堆上限、v0.9.0 上下文收敛、LLMProxy 路由与 InFlight 安全 LRU 淘汰，将整机峰值内存锁死在 12~14GB 以安全缩容至 8c16g；（2）在 `openwiki` v0.9.0 CLI 与 Orchestrator 流水线中落地**“框架优先编译 + 子文档超时/异常局部跳过保底静态化 + 夜间增量自动细化”**机制，大幅提升大仓首轮编译成功率。

**Architecture:**
- **Part A（Tasks 1~5，QA 内存治理与 8c16g 缩容）**：复用 `4940d47` 已在 `builder.go` 验证的 `NODE_OPTIONS` 堆上限与上下文收敛环境变量机制覆盖 `qa.Manager` 拉起的 `scripts/qa-daemon.js`；引入 `InFlight` 引用计数与 `LastUsedAt` 实现安全 LRU 驱逐，并暴露 `/api/qa/workers` 与 `/api/health` 监控。
- **Part B（Tasks 6~9，渐进式框架优先编译与夜间增量细化）**：在 TypeScript CLI（`src/generation/page-jobs.ts`、`src/agent/repository-runner.ts`）中支持 `OPENWIKI_SKELETON_FIRST=true` 将 `/openwiki/quickstart.md` 及浅层顶层框架页排到最前编译，增加单页超时 `OPENWIKI_PAGE_TIMEOUT_SEC` 与整次软时间预算 `OPENWIKI_RUN_SOFT_BUDGET_SEC`，使子页异常/超时时优雅 `skipRepositoryPage` 并正常执行 `finishRepositoryRun`（写入 `.last-update.json` `status: "interrupted"`）；在 Go Orchestrator（`builder.go`）中对 `--init` 异常退出且已产出骨架的场景执行框架抢救与 Step 2~5 静态化发布；在 `pipeline.go` 与 `cron.go` 中识别 `IsWikiEnrichmentPending`，确保夜间增量编译即便无新 Git 提交也会自动触发 `--update` 持续细化子文档，直至 `.last-update.json` 变为 `"status": "complete"`。

**Tech Stack:** Go (`deploy/unit1-orchestrator`), TypeScript / Node.js v22 (`src/generation/`, `src/agent/`, `scripts/qa-daemon.js`), Docker Compose (`deploy/docker-compose.yml`, `deploy/entrypoint.sh`), `go test`, `pnpm test` (Vitest).

**关联设计文档:** [`docs/superpowers/specs/2026-12-05-memory-downsizing-and-ha-architecture-design.md`](../specs/2026-12-05-memory-downsizing-and-ha-architecture-design.md)

---

## 文件改造清单

| 路径 | 动作 | 职责 |
|---|---|---|
| `deploy/unit1-orchestrator/internal/config/config.go` | Modify | 新增 `QAMaxActiveWorkers`（默认 4）、`QANodeMaxOldSpaceMB`（默认 1024），调整 `QAIdleTimeoutSec` 默认值 `7200 → 1800`，支持环境变量覆盖 |
| `deploy/unit1-orchestrator/internal/config/config_test.go` | Create | 验证 QA 内存/LRU/TTL 配置默认值与环境变量解析 |
| `deploy/unit1-orchestrator/internal/qa/manager.go` | Modify | 注入 `--max-old-space-size`、v0.9.0 上下文收敛参数与 `LLMProxy` URL；实现 `InFlight` 计数、LRU 驱逐、`Stats()` 统计接口 |
| `deploy/unit1-orchestrator/internal/qa/manager_test.go` | Modify | 覆盖环境变量注入、LRU 淘汰空闲最久 Worker、保护 InFlight Worker 不被误杀、全忙拒载保护、统计接口单测 |
| `deploy/unit1-orchestrator/main.go` | Modify | 透传 `QAMaxActiveWorkers` 与 `QANodeMaxOldSpaceMB` 到 `qa.Manager` |
| `deploy/unit1-orchestrator/internal/api/router.go` | Modify | 给 `qaManager` 注入本地 `LLMBaseURL`（`/internal/llm/v1`），新增 `GET /api/qa/workers` 并在 `/api/health` 输出 QA 进程指标 |
| `deploy/unit1-orchestrator/internal/api/qa_workers_test.go` | Create | 验证 `/api/qa/workers` 与 `/api/health` 返回结构 |
| `deploy/docker-compose.yml` & `deploy/entrypoint.sh` | Modify | 补充 8c16g 推荐资源配额、QA 内存护栏与框架优先编译环境变量模板 |
| `src/config/constants.ts` | Modify | 新增 `resolveSkeletonFirst()`、`resolvePageTimeoutMs()`、`resolveRunSoftBudgetMs()`、`resolveMaxPagesPerRun()` 解析函数 |
| `src/generation/page-jobs.ts` | Modify | 支持 `OPENWIKI_SKELETON_FIRST=true` 将 `/openwiki/quickstart.md` 及浅层框架页排在最前面优先编译 |
| `src/agent/repository-runner.ts` | Modify | 骨架优先时不将 `quickstart.md` 押后；为每个 page worker 绑定单页 `AbortSignal.timeout`；达到软预算或单轮页数上限后优雅跳过剩余子页并正常进入 `finishRepositoryRun` |
| `test/generation/page-jobs.test.ts` & `test/generation/repository-run.test.ts` | Modify | 验证框架优先排序、单页超时跳过、软预算优雅落盘 `status: "interrupted"` |
| `deploy/unit1-orchestrator/internal/scheduler/builder.go` | Modify | 注入 `OPENWIKI_SKELETON_FIRST` / `OPENWIKI_PAGE_TIMEOUT_SEC` / `OPENWIKI_RUN_SOFT_BUDGET_SEC`；新增 `HasSalvageableWikiDocs` / `IsWikiEnrichmentPending`；`--init` 异常但已有框架文档时走保底静态化发布（`Partial=true`） |
| `deploy/unit1-orchestrator/internal/scheduler/pipeline.go` & `cron.go` | Modify | 修复无新 Git 提交时的 0-token 跳过守卫：当 `IsWikiEnrichmentPending==true` 时不跳过，驱动夜间 `--update` 自动细化未完结子文档 |
| `deploy/unit1-orchestrator/internal/scheduler/builder_test.go` & `pipeline_test.go` | Modify | 验证 `--init` 局部产物抢救静态化、无框架真失败、`status: "interrupted"` 夜间不跳过并触发增量细化 |

---

## Part A: QA 守护进程内存护栏与 8c16g 缩容（Tasks 1~5）

---

### Task 1: 扩展 Orchestrator 配置项与环境变量覆盖

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/config/config.go:37-85,115-196`
- Create: `deploy/unit1-orchestrator/internal/config/config_test.go`

- [ ] **Step 1: 编写配置默认值与环境变量覆盖的失败单测**

创建 `deploy/unit1-orchestrator/internal/config/config_test.go`：

```go
package config

import (
	"path/filepath"
	"testing"
)

func TestDefaultQAMemoryGuardrails(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.QAIdleTimeoutSec != 1800 {
		t.Fatalf("expected default QAIdleTimeoutSec=1800, got %d", cfg.QAIdleTimeoutSec)
	}
	if cfg.QAMaxActiveWorkers != 4 {
		t.Fatalf("expected default QAMaxActiveWorkers=4, got %d", cfg.QAMaxActiveWorkers)
	}
	if cfg.QANodeMaxOldSpaceMB != 1024 {
		t.Fatalf("expected default QANodeMaxOldSpaceMB=1024, got %d", cfg.QANodeMaxOldSpaceMB)
	}
}

func TestLoadOverridesQAMemoryGuardrailsFromEnv(t *testing.T) {
	t.Setenv("QA_IDLE_TIMEOUT_SEC", "900")
	t.Setenv("QA_MAX_ACTIVE_WORKERS", "6")
	t.Setenv("QA_NODE_MAX_OLD_SPACE_MB", "1536")

	cfg, err := Load(filepath.Join(t.TempDir(), "nonexistent.json"))
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.QAIdleTimeoutSec != 900 {
		t.Fatalf("expected QAIdleTimeoutSec=900, got %d", cfg.QAIdleTimeoutSec)
	}
	if cfg.QAMaxActiveWorkers != 6 {
		t.Fatalf("expected QAMaxActiveWorkers=6, got %d", cfg.QAMaxActiveWorkers)
	}
	if cfg.QANodeMaxOldSpaceMB != 1536 {
		t.Fatalf("expected QANodeMaxOldSpaceMB=1536, got %d", cfg.QANodeMaxOldSpaceMB)
	}
}
```

- [ ] **Step 2: 运行单测确认按预期失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/config -run Test.*QAMemoryGuardrails -v`  
Expected: FAIL，提示 `cfg.QAMaxActiveWorkers undefined` / `cfg.QANodeMaxOldSpaceMB undefined`。

- [ ] **Step 3: 实现 `config.go` 字段、默认值与 `overrideEnv`**

在 `deploy/unit1-orchestrator/internal/config/config.go` 中：
1. 在 `Config` 结构体 `QA settings` 区域（约第 38-43 行）新增字段：

```go
	// QA settings
	MaxConcurrentQA     int    `json:"max_concurrent_qa"`       // max concurrent chat processes
	QATimeoutSec        int    `json:"qa_timeout_sec"`          // timeout per chat request in seconds
	QADaemonScript      string `json:"qa_daemon_script"`        // path to qa-daemon.js
	QASocketDir         string `json:"qa_socket_dir"`           // directory for Unix Domain Sockets
	QAIdleTimeoutSec    int    `json:"qa_idle_timeout_sec"`     // idle timeout before worker auto-exits (default 1800)
	QAMaxActiveWorkers  int    `json:"qa_max_active_workers"`   // max resident qa-daemon processes (0 = unlimited, default 4)
	QANodeMaxOldSpaceMB int    `json:"qa_node_max_old_space_mb"` // V8 --max-old-space-size in MB for qa-daemon (0 = unlimited, default 1024)
```

2. 在 `DefaultConfig()`（约第 76-82 行）更新默认值：

```go
		MaxConcurrentQA:     5,
		QATimeoutSec:        600,
		QADaemonScript:      "scripts/qa-daemon.js",
		QASocketDir:         os.TempDir(),
		QAIdleTimeoutSec:    1800,
		QAMaxActiveWorkers:  4,
		QANodeMaxOldSpaceMB: 1024,
```

3. 在 `overrideEnv(cfg *Config)` 末尾（`readDotEnvFallback(cfg)` 之前）新增环境变量读取：

```go
	if envIdle := os.Getenv("QA_IDLE_TIMEOUT_SEC"); envIdle != "" {
		if sec, err := strconv.Atoi(envIdle); err == nil && sec > 0 {
			cfg.QAIdleTimeoutSec = sec
		}
	}
	if envMaxWorkers := os.Getenv("QA_MAX_ACTIVE_WORKERS"); envMaxWorkers != "" {
		if n, err := strconv.Atoi(envMaxWorkers); err == nil && n >= 0 {
			cfg.QAMaxActiveWorkers = n
		}
	}
	if envMaxMem := os.Getenv("QA_NODE_MAX_OLD_SPACE_MB"); envMaxMem != "" {
		if mb, err := strconv.Atoi(envMaxMem); err == nil && mb >= 0 {
			cfg.QANodeMaxOldSpaceMB = mb
		}
	}
```

- [ ] **Step 4: 运行单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/config -v`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 1**

```bash
git add deploy/unit1-orchestrator/internal/config/config.go deploy/unit1-orchestrator/internal/config/config_test.go
git commit -m "feat(orchestrator): add QA daemon memory cap, LRU limit, and idle TTL config"
```

---

### Task 2: 给 `qa-daemon.js` 注入 V8 堆上限、v0.9.0 上下文护栏与 LLMProxy 路由

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/qa/manager.go:67-105,211-244,295-312,600-615`
- Modify: `deploy/unit1-orchestrator/internal/qa/manager_test.go`

- [ ] **Step 1: 编写 `buildWorkerEnv` 注入行为的失败单测**

在 `deploy/unit1-orchestrator/internal/qa/manager_test.go` 末尾追加：

```go
func TestBuildWorkerEnvInjectsMemoryAndContextGuardrails(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "")
	t.Setenv("OPENWIKI_SUMMARY_TRIGGER_TOKENS", "")
	t.Setenv("OPENWIKI_SUMMARY_KEEP_TOKENS", "")
	t.Setenv("OPENWIKI_RECURSION_LIMIT", "")
	t.Setenv("OPENWIKI_SCAN_EXCLUDE_DIRS", "")

	env := buildWorkerEnv("/app/dist", "/tmp/qa-home", 1024, "http://127.0.0.1:3000/internal/llm/v1", "glm-5.2")

	lookup := func(key string) string {
		prefix := key + "="
		for _, e := range env {
			if strings.HasPrefix(e, prefix) {
				return strings.TrimPrefix(e, prefix)
			}
		}
		return ""
	}

	if got := lookup("NODE_OPTIONS"); !strings.Contains(got, "--max-old-space-size=1024") {
		t.Fatalf("expected NODE_OPTIONS to contain --max-old-space-size=1024, got %q", got)
	}
	if got := lookup("OPENWIKI_SUMMARY_TRIGGER_TOKENS"); got != "75000" {
		t.Fatalf("expected OPENWIKI_SUMMARY_TRIGGER_TOKENS=75000, got %q", got)
	}
	if got := lookup("OPENWIKI_SUMMARY_KEEP_TOKENS"); got != "15000" {
		t.Fatalf("expected OPENWIKI_SUMMARY_KEEP_TOKENS=15000, got %q", got)
	}
	if got := lookup("OPENWIKI_RECURSION_LIMIT"); got != "200" {
		t.Fatalf("expected OPENWIKI_RECURSION_LIMIT=200, got %q", got)
	}
	if got := lookup("OPENWIKI_SCAN_EXCLUDE_DIRS"); !strings.Contains(got, "node_modules") {
		t.Fatalf("expected OPENWIKI_SCAN_EXCLUDE_DIRS to exclude node_modules, got %q", got)
	}
	if got := lookup("OPENAI_BASE_URL"); got != "http://127.0.0.1:3000/internal/llm/v1" {
		t.Fatalf("expected OPENAI_BASE_URL routed to LLMProxy, got %q", got)
	}
	if got := lookup("OPENWIKI_MODEL_ID"); got != "glm-5.2" {
		t.Fatalf("expected OPENWIKI_MODEL_ID=glm-5.2, got %q", got)
	}
}

func TestBuildWorkerEnvPreservesExplicitNodeOptions(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "--max-old-space-size=1536")
	env := buildWorkerEnv("/app/dist", "/tmp/qa-home", 1024, "", "")

	var nodeOpts string
	for _, e := range env {
		if strings.HasPrefix(e, "NODE_OPTIONS=") {
			nodeOpts = strings.TrimPrefix(e, "NODE_OPTIONS=")
		}
	}
	if !strings.Contains(nodeOpts, "--max-old-space-size=1536") || strings.Contains(nodeOpts, "--max-old-space-size=1024") {
		t.Fatalf("expected explicit NODE_OPTIONS --max-old-space-size=1536 to be preserved, got %q", nodeOpts)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/qa -run TestBuildWorkerEnv -v`  
Expected: FAIL，提示 `too many arguments in call to buildWorkerEnv`。

- [ ] **Step 3: 改造 `Manager` 字段与 `buildWorkerEnv`**

在 `deploy/unit1-orchestrator/internal/qa/manager.go` 中：
1. 在 `Manager` 结构体新增配置字段与 Setter：

```go
const (
	defaultQANodeMaxOldSpaceMB = 1024
	defaultQAMaxActiveWorkers  = 4
	defaultQAScanExcludeDirs   = ".git,node_modules,.pnpm-store,.hg,.svn,dist,build,target,deploy,.next,.nuxt,.venv,venv,__pycache__"
)

type Manager struct {
	mu              sync.Mutex
	workers         map[string]*WorkerProcess
	daemonScript    string
	socketDir       string
	idleTimeout     int
	distDir         string
	maxWorkers      int
	nodeMaxOldSpace int
	llmBaseURL      string
	openwikiModel   string
	transport       http.RoundTripper
}

func (m *Manager) SetMaxActiveWorkers(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.maxWorkers = n
}

func (m *Manager) SetNodeMaxOldSpaceMB(mb int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeMaxOldSpace = mb
}

func (m *Manager) SetLLMConfig(baseURL, model string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.llmBaseURL = strings.TrimSuffix(strings.TrimSpace(baseURL), "/")
	m.openwikiModel = strings.TrimSpace(model)
}
```

并在 `NewManager` 中初始化默认值：`idleTimeout = 1800`（当 `idleTimeoutSec <= 0`）、`maxWorkers: defaultQAMaxActiveWorkers`、`nodeMaxOldSpace: defaultQANodeMaxOldSpaceMB`。

2. 更新 `buildWorkerEnv` 与辅助函数 `setWorkerEnvIfUnset`、`appendWorkerNodeOptions`：

```go
func setWorkerEnvIfUnset(env []string, key, value string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			if strings.TrimSpace(strings.TrimPrefix(e, prefix)) == "" {
				env[i] = prefix + value
			}
			return env
		}
	}
	return append(env, prefix+value)
}

func appendWorkerNodeOptions(env []string, flags ...string) []string {
	existing := ""
	for _, e := range env {
		if strings.HasPrefix(e, "NODE_OPTIONS=") {
			existing = strings.TrimSpace(strings.TrimPrefix(e, "NODE_OPTIONS="))
			break
		}
	}
	parts := make([]string, 0, len(flags)+1)
	if existing != "" {
		parts = append(parts, existing)
	}
	for _, flag := range flags {
		flag = strings.TrimSpace(flag)
		if flag == "" {
			continue
		}
		if strings.HasPrefix(flag, "--max-old-space-size=") && strings.Contains(existing, "--max-old-space-size=") {
			continue
		}
		if !strings.Contains(existing, flag) {
			parts = append(parts, flag)
		}
	}
	if len(parts) == 0 {
		return env
	}
	return upsertWorkerEnv(env, "NODE_OPTIONS", strings.Join(parts, " "))
}

func buildWorkerEnv(distDir, workerHome string, maxOldSpaceMB int, llmBaseURL, openwikiModel string) []string {
	env := os.Environ()
	hasPath := false
	for i, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			env[i] = "PATH=/opt/openwiki/node22/bin:" + strings.TrimPrefix(e, "PATH=") + ":/usr/local/bin:/opt/homebrew/bin"
			hasPath = true
			break
		}
	}
	if !hasPath {
		env = append(env, "PATH=/opt/openwiki/node22/bin:/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin")
	}
	if distDir != "" {
		env = upsertWorkerEnv(env, "OPENWIKI_DIST_DIR", distDir)
	}
	if workerHome != "" {
		env = upsertWorkerEnv(env, "OPENWIKI_HOME", workerHome)
		env = upsertWorkerEnv(env, "OPENWIKI_CONFIG_DIR", workerHome)
	}
	if maxOldSpaceMB > 0 {
		env = appendWorkerNodeOptions(env, fmt.Sprintf("--max-old-space-size=%d", maxOldSpaceMB))
	}
	if openwikiModel != "" {
		env = setWorkerEnvIfUnset(env, "OPENWIKI_MODEL_ID", openwikiModel)
	}
	if llmBaseURL != "" {
		env = upsertWorkerEnv(env, "OPENAI_BASE_URL", llmBaseURL)
		env = upsertWorkerEnv(env, "OPENAI_COMPATIBLE_BASE_URL", llmBaseURL)
		env = setWorkerEnvIfUnset(env, "OPENWIKI_PROVIDER", "openai-compatible")
		env = setWorkerEnvIfUnset(env, "OPENWIKI_OPENAI_COMPATIBLE_STREAMING", "true")
	}
	env = setWorkerEnvIfUnset(env, "OPENWIKI_TELEMETRY_DISABLED", "1")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_SUMMARY_TRIGGER_TOKENS", "75000")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_SUMMARY_KEEP_TOKENS", "15000")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_RECURSION_LIMIT", "200")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_SCAN_EXCLUDE_DIRS", defaultQAScanExcludeDirs)
	return env
}
```

3. 更新 `getOrStartWorker` 与 `getOrStartProjectWorker` 中两处 `buildWorkerEnv(...)` 调用，传入 `m.distDir, workerHome, m.nodeMaxOldSpace, m.llmBaseURL, m.openwikiModel`。

- [ ] **Step 4: 运行单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/qa -v`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 2**

```bash
git add deploy/unit1-orchestrator/internal/qa/manager.go deploy/unit1-orchestrator/internal/qa/manager_test.go
git commit -m "feat(qa): enforce V8 heap cap, v0.9.0 context guardrails, and LLMProxy routing on qa-daemon"
```

---

### Task 3: 在 `qa.Manager` 实现 InFlight 保护、LRU 淘汰与运行时统计

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/qa/manager.go:59-77,245-330,407-480,555-640`
- Modify: `deploy/unit1-orchestrator/internal/qa/manager_test.go`

- [ ] **Step 1: 编写 LRU 驱逐与 InFlight 保护的失败单测**

在 `deploy/unit1-orchestrator/internal/qa/manager_test.go` 末尾追加：

```go
func TestManagerLRUEvictionRespectsInFlight(t *testing.T) {
	mgr := NewManager("scripts/qa-daemon.js", t.TempDir(), 60, "")
	defer mgr.Close()
	mgr.SetMaxActiveWorkers(2)
	mgr.SetTransport(&mockRoundTripper{
		fn: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("event: done\ndata: {\"fullAnswer\":\"ok\"}\n\n")),
			}, nil
		},
	})

	ctx := context.Background()
	r1 := &db.Repo{ID: "repo-1", LocalPath: t.TempDir()}
	r2 := &db.Repo{ID: "repo-2", LocalPath: t.TempDir()}
	r3 := &db.Repo{ID: "repo-3", LocalPath: t.TempDir()}

	wp1, err := mgr.acquireWorker(ctx, r1)
	if err != nil {
		t.Fatalf("acquire r1: %v", err)
	}
	// r1 remains in-flight; r2 is acquired and released (idle).
	wp2, err := mgr.acquireWorker(ctx, r2)
	if err != nil {
		t.Fatalf("acquire r2: %v", err)
	}
	mgr.releaseWorker(wp2)

	// Acquiring r3 when maxWorkers=2 must evict idle r2, NOT in-flight r1.
	wp3, err := mgr.acquireWorker(ctx, r3)
	if err != nil {
		t.Fatalf("acquire r3: %v", err)
	}
	defer mgr.releaseWorker(wp1)
	defer mgr.releaseWorker(wp3)

	stats := mgr.Stats()
	if stats.ActiveCount != 2 {
		t.Fatalf("expected ActiveCount=2, got %d", stats.ActiveCount)
	}
	found := map[string]bool{}
	for _, w := range stats.Workers {
		found[w.Key] = true
	}
	if !found["repo-1"] || !found["repo-3"] || found["repo-2"] {
		t.Fatalf("expected repo-1 and repo-3 to remain (repo-2 evicted), got %+v", stats.Workers)
	}

	// Now both repo-1 and repo-3 are in-flight -> acquiring repo-4 must return ErrWorkerCapacityFull.
	r4 := &db.Repo{ID: "repo-4", LocalPath: t.TempDir()}
	if _, err := mgr.acquireWorker(ctx, r4); err == nil || !strings.Contains(err.Error(), "capacity full") {
		t.Fatalf("expected capacity full error when all workers are in-flight, got %v", err)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/qa -run TestManagerLRUEvictionRespectsInFlight -v`  
Expected: FAIL，提示 `mgr.acquireWorker undefined` / `mgr.Stats undefined`。

- [ ] **Step 3: 实现 `WorkerProcess` 计数/时间戳、LRU 淘汰与 `Stats()`**

在 `deploy/unit1-orchestrator/internal/qa/manager.go` 中：
1. 扩展 `WorkerProcess` 并定义 `WorkerStat` 与 `ManagerStats`：

```go
type WorkerProcess struct {
	RepoID     string
	SocketPath string
	Cmd        *exec.Cmd
	CreatedAt  time.Time
	LastUsedAt time.Time
	InFlight   int
}

type WorkerStat struct {
	Key        string    `json:"key"`
	PID        int       `json:"pid"`
	InFlight   int       `json:"in_flight"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

type ManagerStats struct {
	ActiveCount     int          `json:"active_count"`
	MaxWorkers      int          `json:"max_workers"`
	NodeMaxOldSpace int          `json:"node_max_old_space_mb"`
	IdleTimeoutSec  int          `json:"idle_timeout_sec"`
	Workers         []WorkerStat `json:"workers"`
}

func (m *Manager) Stats() ManagerStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := make([]WorkerStat, 0, len(m.workers))
	for k, wp := range m.workers {
		pid := 0
		if wp.Cmd != nil && wp.Cmd.Process != nil {
			pid = wp.Cmd.Process.Pid
		}
		list = append(list, WorkerStat{
			Key:        k,
			PID:        pid,
			InFlight:   wp.InFlight,
			CreatedAt:  wp.CreatedAt,
			LastUsedAt: wp.LastUsedAt,
		})
	}
	return ManagerStats{
		ActiveCount:     len(list),
		MaxWorkers:      m.maxWorkers,
		NodeMaxOldSpace: m.nodeMaxOldSpace,
		IdleTimeoutSec:  m.idleTimeout,
		Workers:         list,
	}
}
```

2. 新增持有锁下调用的 `evictLRUIfNeededLocked() error`、`acquireWorker`、`acquireProjectWorker` 与 `releaseWorker`：

```go
// evictLRUIfNeededLocked frees one slot by terminating the least-recently-used idle worker.
// Caller must hold m.mu.
func (m *Manager) evictLRUIfNeededLocked() error {
	if m.maxWorkers <= 0 {
		return nil
	}
	// First sweep dead workers
	for k, wp := range m.workers {
		if !m.isWorkerAlive(wp) {
			m.cleanupWorker(wp)
			delete(m.workers, k)
		}
	}
	for len(m.workers) >= m.maxWorkers {
		var victimKey string
		var victim *WorkerProcess
		for k, wp := range m.workers {
			if wp.InFlight > 0 {
				continue
			}
			if victim == nil || wp.LastUsedAt.Before(victim.LastUsedAt) {
				victimKey = k
				victim = wp
			}
		}
		if victim == nil {
			return fmt.Errorf("qa worker capacity full (%d/%d workers currently busy); please retry shortly", len(m.workers), m.maxWorkers)
		}
		log.Printf("[QA-Manager] LRU evicting idle worker %s (last_used=%s)", victimKey, victim.LastUsedAt.Format(time.RFC3339))
		m.cleanupWorker(victim)
		delete(m.workers, victimKey)
	}
	return nil
}

func (m *Manager) acquireWorker(ctx context.Context, repo *db.Repo) (*WorkerProcess, error) {
	wp, err := m.getOrStartWorker(ctx, repo)
	if err != nil {
		return nil, err
	}
	return wp, nil
}

func (m *Manager) acquireProjectWorker(ctx context.Context, proj *db.Project) (*WorkerProcess, error) {
	wp, err := m.getOrStartProjectWorker(ctx, proj)
	if err != nil {
		return nil, err
	}
	return wp, nil
}

func (m *Manager) releaseWorker(wp *WorkerProcess) {
	if wp == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if wp.InFlight > 0 {
		wp.InFlight--
	}
	wp.LastUsedAt = time.Now()
}
```

3. 在 `getOrStartWorker` 与 `getOrStartProjectWorker` 中：
   - 命中存活 Worker 时，更新 `wp.InFlight++`、`wp.LastUsedAt = time.Now()` 后返回。
   - 创建新 Worker 前，先调用 `if err := m.evictLRUIfNeededLocked(); err != nil { return nil, err }`。
   - 新建的 `WorkerProcess` 初始设置 `LastUsedAt: time.Now(), InFlight: 1`。
4. 在 `StreamChat` 与 `StreamProjectChat` 获取到 `wp` 后立刻 `defer m.releaseWorker(wp)`。

- [ ] **Step 4: 运行全量 QA 单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/qa -v`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 3**

```bash
git add deploy/unit1-orchestrator/internal/qa/manager.go deploy/unit1-orchestrator/internal/qa/manager_test.go
git commit -m "feat(qa): add InFlight-safe LRU eviction and runtime worker stats to qa.Manager"
```

---

### Task 4: 装配 `main.go` 与 `api/router.go` 监控端点

**Files:**
- Modify: `deploy/unit1-orchestrator/main.go:53-57`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go:155-175,266-276`
- Create: `deploy/unit1-orchestrator/internal/api/qa_workers_test.go`

- [ ] **Step 1: 编写 `/api/qa/workers` 与 `/api/health` 监控字段的失败单测**

创建 `deploy/unit1-orchestrator/internal/api/qa_workers_test.go`：

```go
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openwiki/orchestrator/internal/config"
	"github.com/openwiki/orchestrator/internal/qa"
)

func TestQAWorkersAndHealthStatsEndpoint(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := qa.NewManager("scripts/qa-daemon.js", t.TempDir(), 1800, "")
	defer mgr.Close()
	mgr.SetMaxActiveWorkers(4)
	mgr.SetNodeMaxOldSpaceMB(1024)

	srv := NewServer(cfg, nil, nil, mgr, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/qa/workers", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/qa/workers, got %d", rec.Code)
	}

	var stats qa.ManagerStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode /api/qa/workers: %v", err)
	}
	if stats.MaxWorkers != 4 || stats.NodeMaxOldSpace != 1024 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	recH := httptest.NewRecorder()
	srv.ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recH.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/health, got %d", recH.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(recH.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /api/health: %v", err)
	}
	if _, ok := health["qa_workers"]; !ok {
		t.Fatalf("expected /api/health to include qa_workers summary, got %+v", health)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run TestQAWorkersAndHealthStatsEndpoint -v`  
Expected: FAIL，`/api/qa/workers` 返回 404。

- [ ] **Step 3: 接线 `main.go` 与 `api/router.go`**

1. 在 `deploy/unit1-orchestrator/main.go:55` 处补充配置透传：

```go
	qaManager := qa.NewManager(cfg.QADaemonScript, cfg.QASocketDir, cfg.QAIdleTimeoutSec, cfg.OpenwikiDistDir)
	qaManager.SetMaxActiveWorkers(cfg.QAMaxActiveWorkers)
	qaManager.SetNodeMaxOldSpaceMB(cfg.QANodeMaxOldSpaceMB)
	defer qaManager.Close()
```

2. 在 `deploy/unit1-orchestrator/internal/api/router.go:155-174` 计算 `llmBaseURL` 后，同步注入 `qaManager`：

```go
	if s.llmProxy != nil {
		port := "3000"
		if cfg != nil && cfg.ListenAddr != "" {
			if _, p, err := net.SplitHostPort(cfg.ListenAddr); err == nil && p != "" {
				port = p
			} else {
				port = strings.TrimPrefix(cfg.ListenAddr, ":")
			}
		}
		localLLMURL := fmt.Sprintf("http://127.0.0.1:%s/internal/llm/v1", port)
		if sched != nil && sched.GetBuilder() != nil {
			sched.GetBuilder().SetLLMBaseURL(localLLMURL)
		}
		if s.qaManager != nil {
			model := ""
			if cfg != nil {
				model = cfg.OpenwikiModel
			}
			s.qaManager.SetLLMConfig(localLLMURL, model)
		}
		if sched != nil && sched.GetPipeline() != nil {
			sched.GetPipeline().SetLLMProxy(s.llmProxy)
			if cfg != nil && cfg.LogBaseDir != "" {
				sched.GetPipeline().SetLogBaseDir(cfg.LogBaseDir)
			}
		}
	}
```

3. 在 `deploy/unit1-orchestrator/internal/api/router.go` 注册 `/api/qa/workers` 并增强 `/api/health`：

```go
	s.mux.HandleFunc("/api/qa/workers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if s.qaManager == nil {
			w.Write([]byte(`{"active_count":0,"max_workers":0,"workers":[]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(s.qaManager.Stats())
	})

	s.mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"status":  "ok",
			"service": "unit1-orchestrator",
		}
		if s.qaManager != nil {
			resp["qa_workers"] = s.qaManager.Stats()
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
```

- [ ] **Step 4: 运行 Orchestrator 全部单元测试确认无回归**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./...`  
Expected: 所有非 MySQL 依赖用例 PASS（MySQL 不可达用例干净 SKIP）。

- [ ] **Step 5: 提交 Task 4**

```bash
git add deploy/unit1-orchestrator/main.go deploy/unit1-orchestrator/internal/api/router.go deploy/unit1-orchestrator/internal/api/qa_workers_test.go
git commit -m "feat(api): wire QA memory guardrails into orchestrator and expose /api/qa/workers stats"
```

---

### Task 5: 更新容器部署模板与 8c16g 缩容验收基线

**Files:**
- Modify: `deploy/docker-compose.yml:11-22`
- Modify: `deploy/entrypoint.sh:46-63`

- [ ] **Step 1: 在 `deploy/docker-compose.yml` 增加 8c16g 推荐内存护栏环境变量与容器上限**

在 `deploy/docker-compose.yml` 的 `environment:` 中补充：

```yaml
      # 【Node.js 内存护栏：适配 8c16g 宿主机】
      - OPENWIKI_NODE_MAX_OLD_SPACE_MB=2048
      - QA_NODE_MAX_OLD_SPACE_MB=1024
      - QA_MAX_ACTIVE_WORKERS=4
      - QA_IDLE_TIMEOUT_SEC=1800
```

在 `openwiki:` 服务下补充资源护栏（避免宿主 OOM-Killer 误杀宿主机组件）：

```yaml
    mem_limit: 14g
    memswap_limit: 16g
```

- [ ] **Step 2: 在 `deploy/entrypoint.sh` 默认生成的 `config.json` 中对齐默认值**

在 `deploy/entrypoint.sh:48-62` 的默认 JSON 中补充：

```json
  "qa_idle_timeout_sec": 1800,
  "qa_max_active_workers": 4,
  "qa_node_max_old_space_mb": 1024,
```

- [ ] **Step 3: 生产缩容前 24 小时压测与观测验收清单**

在现网 24c48g 升级并跑满一个夜间批跑窗口后，执行以下核查命令确认全部达标再切 8c16g：

1. 查看活跃 QA 进程与堆上限配置：
   ```bash
   curl -s http://127.0.0.1:3000/api/qa/workers | jq .
   ```
   预期：`active_count <= 4`，`node_max_old_space_mb == 1024`，`idle_timeout_sec == 1800`。
2. 抽样确认批量构建并发 ≤ 3 时整容器 RSS 峰值：
   ```bash
   docker stats --no-stream openwiki-allinone
   ```
   预期：3 并发构建 + 4 活跃 QA 场景下，`MEM USAGE` 峰值稳定在 **≤ 12.5GiB**，无 V8 OOM 崩溃日志。
3. 核查通过后将宿主机规格从 **24c48g 下调至 8c16g**（批跑并发槽位建议设为白天 1~2、夜间 2~3）。

- [ ] **Step 4: 提交 Task 5**

```bash
git add deploy/docker-compose.yml deploy/entrypoint.sh
git commit -m "chore(deploy): configure 8c16g Node.js memory guardrails in docker-compose and entrypoint"
```

---

## Part B: 渐进式框架优先编译、局部失败保底静态化与夜间增量细化（Tasks 6~9）

> **设计闭环：**
> `Planner 生成全量页面计划` → `框架优先排序（quickstart.md + 顶层概览页最先编译）` → `子页独立超时 & 整次软时间预算（超长/失败子页自动 skipRepositoryPage，正常 finishRepositoryRun 写 status: "interrupted"）` → `Orchestrator builder.go 即便遇到极端异常也抢救已生成框架并完成 Step 2~5 静态化发布` → `夜间增量编译识别 IsWikiEnrichmentPending，无新代码提交也不跳过，自动 --update 逐晚补全子文档直至 status: "complete"`。

---

### Task 6: TypeScript CLI 框架优先排序、单页超时与软预算优雅落盘

**Files:**
- Modify: `src/config/constants.ts`
- Modify: `src/generation/page-jobs.ts:190-200`
- Modify: `src/agent/repository-runner.ts:390-422,642-775,893-1098`
- Modify: `test/generation/page-jobs.test.ts`

- [ ] **Step 1: 编写框架优先排序与配置解析的失败单测**

在 `test/generation/page-jobs.test.ts` 末尾追加：

```ts
describe("skeleton-first page ordering", () => {
  it("places quickstart.md first and shallow framework pages before deep detail pages when OPENWIKI_SKELETON_FIRST=true", () => {
    const prev = process.env.OPENWIKI_SKELETON_FIRST;
    process.env.OPENWIKI_SKELETON_FIRST = "true";
    try {
      const plan = validateAndNormalizePlan(
        {
          pages: [
            { path: "/openwiki/modules/auth/oauth/refresh.md", title: "OAuth Refresh", purpose: "detail" },
            { path: "/openwiki/architecture/overview.md", title: "Architecture", purpose: "framework" },
            { path: "/openwiki/quickstart.md", title: "Quickstart", purpose: "entry" },
            { path: "/openwiki/overview.md", title: "Overview", purpose: "top-level" },
          ],
        },
        { mode: "init", claimIssues: [], requiredRewritePages: [] },
      );
      expect(plan.pages.map((p) => p.path)).toEqual([
        "/openwiki/quickstart.md",
        "/openwiki/overview.md",
        "/openwiki/architecture/overview.md",
        "/openwiki/modules/auth/oauth/refresh.md",
      ]);
    } finally {
      if (prev === undefined) delete process.env.OPENWIKI_SKELETON_FIRST;
      else process.env.OPENWIKI_SKELETON_FIRST = prev;
    }
  });
});
```

- [ ] **Step 2: 运行 Vitest 确认按预期失败**

Run: `cd /Users/bigc/openwiki && pnpm test test/generation/page-jobs.test.ts`  
Expected: FAIL，当前 `quickstart.md` 被排在最后。

- [ ] **Step 3: 在 `src/config/constants.ts` 新增渐进编译环境变量解析函数**

在 `src/config/constants.ts` 末尾新增：

```ts
export function resolveSkeletonFirst(
  env: NodeJS.ProcessEnv = process.env,
): boolean {
  const raw = env.OPENWIKI_SKELETON_FIRST?.trim().toLowerCase();
  return raw === "1" || raw === "true" || raw === "yes";
}

export function resolvePageTimeoutMs(
  env: NodeJS.ProcessEnv = process.env,
): number {
  const raw = env.OPENWIKI_PAGE_TIMEOUT_SEC?.trim();
  if (!raw) return 600_000; // default 10 min per page
  const sec = Number.parseInt(raw, 10);
  if (!Number.isFinite(sec) || sec <= 0) return 0;
  return sec * 1000;
}

export function resolveRunSoftBudgetMs(
  env: NodeJS.ProcessEnv = process.env,
): number {
  const raw = env.OPENWIKI_RUN_SOFT_BUDGET_SEC?.trim();
  if (!raw) return 0; // 0 = disabled unless set by orchestrator/operator
  const sec = Number.parseInt(raw, 10);
  if (!Number.isFinite(sec) || sec <= 0) return 0;
  return sec * 1000;
}

export function resolveMaxPagesPerRun(
  env: NodeJS.ProcessEnv = process.env,
): number {
  const raw = env.OPENWIKI_MAX_PAGES_PER_RUN?.trim();
  if (!raw) return 0; // 0 = unlimited
  const count = Number.parseInt(raw, 10);
  if (!Number.isFinite(count) || count <= 0) return 0;
  return count;
}
```

- [ ] **Step 4: 在 `src/generation/page-jobs.ts:191-198` 实现框架优先排序**

将 `pages.sort(...)` 替换为：

```ts
  const skeletonFirst = resolveSkeletonFirst();
  pages.sort((left, right) => {
    const leftQuickstart = left.path === "/openwiki/quickstart.md";
    const rightQuickstart = right.path === "/openwiki/quickstart.md";
    if (leftQuickstart !== rightQuickstart) {
      return skeletonFirst
        ? (leftQuickstart ? -1 : 1)
        : (leftQuickstart ? 1 : -1);
    }
    if (skeletonFirst) {
      const leftDepth = left.path.split("/").length;
      const rightDepth = right.path.split("/").length;
      if (leftDepth !== rightDepth) return leftDepth - rightDepth;
    }
    return compareCodeUnits(left.path, right.path);
  });
```

- [ ] **Step 5: 在 `src/agent/repository-runner.ts` 加入框架优先不押后、单页超时与整次软预算优雅收敛**

1. 在 `runPendingPageAgents`（约第 650-685 行）：
   - 读取 `skeletonFirst = resolveSkeletonFirst()`、`softBudgetMs = resolveRunSoftBudgetMs()`、`maxPagesPerRun = resolveMaxPagesPerRun()`，记录 `runStartedAt = Date.now()` 与 `completedInPass = 0`。
   - 当 `skeletonFirst === true` 时，`heldBack` 为空集合（不再把 `quickstart.md` 押后到最后），并先以单槽顺序完成 `quickstart.md` 再放开并发子页。
   - 在 `runWorkerLoop` 认领到 `next.job` 后，检查软收敛条件：
     - `(softBudgetMs > 0 && Date.now() - runStartedAt >= softBudgetMs && completedInPass >= 1)`，或
     - `(maxPagesPerRun > 0 && completedInPass >= maxPagesPerRun)`。
     - 一旦命中任一条件，**不再调用 LLM**，直接捕获 snapshot 并调用 `skipRepositoryPage(run, snapshot)`，推入 `pool.skipped`，并输出日志 `Deferred ${next.job.path} due to soft run budget / per-run page cap; will enrich on next incremental update.`，让队列快速排空并正常进入 `finishRepositoryRun(...)` 写出完整索引与 `.last-update.json`（`status: "interrupted"`）！
2. 在 `streamWorkerTools`（约第 1082-1100 行）：
   - 接收可选 `signal?: AbortSignal`，传给 `agent.stream({ messages }, { recursionLimit: resolveRecursionLimit(), signal, ... })`。
   - 在 `runPageWorkerAttempt` 中当 `pageTimeoutMs := resolvePageTimeoutMs()` 大于 0 时，创建 `AbortSignal.timeout(pageTimeoutMs)` 传入 `streamWorkerTools`；单页超时抛出 `AbortError` 会被 `runPageWorkerAttempt` 的 `catch` 捕获并返回 `{ status: "skipped", snapshot, error }`，由外层 `skipRepositoryPage` 优雅跳过，绝不中断整个任务！

- [ ] **Step 6: 运行 Vitest 与 TypeScript 构建验证**

Run: `cd /Users/bigc/openwiki && pnpm test test/generation/page-jobs.test.ts test/generation/repository-run.test.ts && pnpm run build`  
Expected: 所有测试 PASS 且 `dist/` 编译成功。

- [ ] **Step 7: 提交 Task 6**

```bash
git add src/config/constants.ts src/generation/page-jobs.ts src/agent/repository-runner.ts test/generation/page-jobs.test.ts
git commit -m "feat(agent): support skeleton-first page ordering, per-page timeout, and soft run budget graceful finish"
```

---

### Task 7: Orchestrator `builder.go` 框架抢救静态化与 `IsWikiEnrichmentPending`

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/scheduler/builder.go:93-105,270-296,470-575,997-1045`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/builder_test.go`

- [ ] **Step 1: 编写 `--init` 异常后框架抢救静态化与 `IsWikiEnrichmentPending` 的失败单测**

在 `deploy/unit1-orchestrator/internal/scheduler/builder_test.go` 末尾追加：

```go
func TestWikiEnrichmentPendingAndSalvageDetection(t *testing.T) {
	wikiDir := t.TempDir()
	if HasSalvageableWikiDocs(wikiDir) {
		t.Fatalf("empty dir should not be salvageable")
	}

	// Write a framework quickstart.md (> 100 bytes)
	content := "# Quickstart\n\n" + strings.Repeat("Repository architecture summary and entry points. ", 4)
	if err := os.WriteFile(filepath.Join(wikiDir, "quickstart.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !HasSalvageableWikiDocs(wikiDir) {
		t.Fatalf("expected dir with substantial quickstart.md to be salvageable")
	}
	// Missing .last-update.json means enrichment is still pending
	if !IsWikiEnrichmentPending(wikiDir) {
		t.Fatalf("expected enrichment pending when .last-update.json is absent")
	}

	// Write interrupted metadata -> still enrichment pending
	_ = os.WriteFile(filepath.Join(wikiDir, ".last-update.json"), []byte(`{"status":"interrupted","mode":"init"}`), 0o644)
	if !IsWikiEnrichmentPending(wikiDir) {
		t.Fatalf("expected enrichment pending when status is interrupted")
	}

	// Write complete metadata -> enrichment no longer pending
	_ = os.WriteFile(filepath.Join(wikiDir, ".last-update.json"), []byte(`{"status":"complete","mode":"update"}`), 0o644)
	if IsWikiEnrichmentPending(wikiDir) {
		t.Fatalf("expected enrichment NOT pending when status is complete")
	}
}

func TestBuildRepoSalvagesFrameworkDocsWhenInitExitsNonZero(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo-partial")
	wikiDir := filepath.Join(repoDir, "openwiki")
	staticDir := filepath.Join(tmpDir, "static")
	_ = os.MkdirAll(repoDir, 0o755)

	// Fake openwiki CLI: writes quickstart.md framework, then exits non-zero simulating subpage crash/timeout
	fakeCLI := filepath.Join(tmpDir, "fake-openwiki.sh")
	script := `#!/usr/bin/env bash
mkdir -p openwiki
cat << 'EOF' > openwiki/quickstart.md
# Quickstart Framework
This repository provides core payment clearing services, routing gateways, ledger reconciliation, and settlement pipelines.
EOF
echo "Simulated subpage failure after framework written" >&2
exit 1
`
	if err := os.WriteFile(fakeCLI, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	b := NewBuilder(fakeCLI, filepath.Join(tmpDir, "vendor"), filepath.Join(tmpDir, "dist"), staticDir, "zh-CN")
	res := b.BuildRepoWithContext(context.Background(), 0, "repo-partial", repoDir, BuildModeFull)
	if !res.Success {
		t.Fatalf("expected BuildRepo to salvage framework docs and succeed, got error: %s", res.Error)
	}
	if !res.Partial {
		t.Fatalf("expected res.Partial=true when salvaged from non-zero init")
	}
	if !IsWikiEnrichmentPending(wikiDir) {
		t.Fatalf("expected salvaged wiki to be marked enrichment pending for nightly update")
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -run "TestWikiEnrichmentPendingAndSalvageDetection|TestBuildRepoSalvagesFrameworkDocsWhenInitExitsNonZero" -v`  
Expected: FAIL，提示 `HasSalvageableWikiDocs` / `IsWikiEnrichmentPending` / `res.Partial` 未定义。

- [ ] **Step 3: 实现 `builder.go` 环境变量注入、框架抢救静态化与状态检测函数**

1. 在 `BuildResult`（约第 94 行）新增字段：

```go
type BuildResult struct {
	Success bool
	Partial bool   // true when framework docs were published while detail subpages were deferred to nightly update
	Log     string
	Error   string
	GitHead string
}
```

2. 在 `createOpenWikiCmdWithHome`（约第 280-290 行）新增渐进式编译环境变量注入：

```go
	env = setEnvIfUnset(env, "OPENWIKI_SKELETON_FIRST", "true")
	env = setEnvIfUnset(env, "OPENWIKI_PAGE_TIMEOUT_SEC", "600")
	if softSec := b.resolveRunSoftBudgetSec(); softSec > 0 {
		env = setEnvIfUnset(env, "OPENWIKI_RUN_SOFT_BUDGET_SEC", strconv.Itoa(softSec))
	}
```

其中 `resolveRunSoftBudgetSec()`：若已设置 `OPENWIKI_RUN_SOFT_BUDGET_SEC` 则尊重外部配置；否则当 `b.GetBuildTimeoutSec() > 0` 时返回 `int(float64(timeoutSec) * 0.75)`（给 `finishRepositoryRun` 与静态化预留 25% 缓冲时间）。

3. 在 `builder.go` 末尾新增 `HasSalvageableWikiDocs` 与 `IsWikiEnrichmentPending` 与 `ensureInterruptedMarker`：

```go
// HasSalvageableWikiDocs reports whether wikiDir already contains usable framework
// markdown docs (> 100 bytes) that can be exported to the static visualizer even if
// later detail subpages failed or timed out.
func HasSalvageableWikiDocs(wikiDir string) bool {
	if wikiDir == "" {
		return false
	}
	found := false
	_ = filepath.Walk(wikiDir, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi == nil || fi.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".md") && fi.Size() > 100 {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// IsWikiEnrichmentPending reports whether wikiDir has not reached a clean "complete"
// metadata status (e.g. .last-update.json is missing or has status="interrupted"),
// signaling that nightly incremental builds must NOT skip this repository even when
// Git HEAD has no new commits.
func IsWikiEnrichmentPending(wikiDir string) bool {
	if wikiDir == "" {
		return true
	}
	raw, err := os.ReadFile(filepath.Join(wikiDir, ".last-update.json"))
	if err != nil || len(raw) == 0 {
		return true
	}
	var meta struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return true
	}
	return strings.ToLower(strings.TrimSpace(meta.Status)) != "complete"
}

func (b *Builder) IsWikiEnrichmentPending(wikiDir string) bool {
	return IsWikiEnrichmentPending(wikiDir)
}

func ensureInterruptedMarker(wikiDir string) {
	metaPath := filepath.Join(wikiDir, ".last-update.json")
	if !IsWikiEnrichmentPending(wikiDir) {
		// Overwrite stale "complete" with "interrupted" because current pass salvaged partial docs
		_ = os.WriteFile(metaPath, []byte(`{"status":"interrupted","mode":"init","partial_salvaged":true}`), 0o644)
		return
	}
	if _, err := os.Stat(metaPath); os.IsNotExist(err) {
		_ = os.WriteFile(metaPath, []byte(`{"status":"interrupted","mode":"init","partial_salvaged":true}`), 0o644)
	}
}
```

4. 改造 `BuildRepoWithContext` Step 0（约第 473-485 行）：

```go
		if !b.IsWikiComplete(wikiDir) {
			b.logStep(repoID, fmt.Sprintf("=== Step 0: openwiki code --init --print --language %s ===", lang), &logBuf, onProgress...)
			cmdInit := b.createOpenWikiCmdWithHome(buildID, taskHomeDir, repoPath, "code", "--init", "--print", "--language", lang)
			if err := b.runCommandWithStreaming(ctx, cmdInit, repoID, &logBuf, onProgress...); err != nil {
				if HasSalvageableWikiDocs(wikiDir) {
					result.Partial = true
					result.Error = fmt.Sprintf("openwiki init partial (deferred details to nightly update): %v", err)
					ensureInterruptedMarker(wikiDir)
					InvalidateCompletenessCache(finalStaticDir, wikiDir)
					b.logStep(repoID, "WARNING: "+result.Error+" — salvaging generated framework docs and proceeding to static export", &logBuf, onProgress...)
				} else {
					result.Log = logBuf.String()
					result.Error = fmt.Sprintf("openwiki init failed: %v", err)
					b.logStep(repoID, "ERROR: "+result.Error, &logBuf, onProgress...)
					return result
				}
			} else {
				b.logStep(repoID, "openwiki init completed successfully", &logBuf, onProgress...)
				if IsWikiEnrichmentPending(wikiDir) {
					result.Partial = true
					b.logStep(repoID, "INFO: framework docs published; skipped/deferred subpages will be enriched on nightly incremental run", &logBuf, onProgress...)
				}
			}
			ranInit = true
		}
```

5. 在 Step 1（`--update`）完成后同步检查 `if IsWikiEnrichmentPending(wikiDir) { result.Partial = true }`。

- [ ] **Step 4: 运行单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -v`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 7**

```bash
git add deploy/unit1-orchestrator/internal/scheduler/builder.go deploy/unit1-orchestrator/internal/scheduler/builder_test.go
git commit -m "feat(scheduler): salvage framework docs on partial init failure and track enrichment-pending state"
```

---

### Task 8: 夜间增量编译跳过守卫修复（`pipeline.go` & `cron.go`）

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/scheduler/pipeline.go:206-255,340-395`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/cron.go:270-295`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/pipeline_test.go`

- [ ] **Step 1: 编写夜间无代码变更但 `status: "interrupted"` 不跳过并触发 `--update` 细化的失败单测**

在 `deploy/unit1-orchestrator/internal/scheduler/pipeline_test.go` 末尾追加：

```go
func TestShouldSkipUnchangedRepoRequiresEnrichmentComplete(t *testing.T) {
	wikiDir := t.TempDir()
	staticDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(wikiDir, "quickstart.md"), []byte(strings.Repeat("framework doc content ", 10)), 0o644)
	_ = os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<html>ok</html>"), 0o644)
	_ = os.WriteFile(filepath.Join(staticDir, "graph.json"), []byte(`{"nodes":[{"id":"quickstart"}]}`), 0o644)

	// Case 1: .last-update.json status=interrupted -> MUST NOT skip so nightly update enriches detail pages
	_ = os.WriteFile(filepath.Join(wikiDir, ".last-update.json"), []byte(`{"status":"interrupted"}`), 0o644)
	if canSkipUnchangedBuild(true, true, true, IsWikiEnrichmentPending(wikiDir)) {
		t.Fatalf("expected unchanged repo with interrupted wiki NOT to skip")
	}

	// Case 2: .last-update.json status=complete -> SAFE to skip (0 tokens)
	_ = os.WriteFile(filepath.Join(wikiDir, ".last-update.json"), []byte(`{"status":"complete"}`), 0o644)
	if !canSkipUnchangedBuild(true, true, true, IsWikiEnrichmentPending(wikiDir)) {
		t.Fatalf("expected unchanged repo with complete wiki to skip")
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/scheduler -run TestShouldSkipUnchangedRepoRequiresEnrichmentComplete -v`  
Expected: FAIL，提示 `canSkipUnchangedBuild undefined`。

- [ ] **Step 3: 统一抽取 `canSkipUnchangedBuild` 并在 `pipeline.go` 与 `cron.go` 中接入**

1. 在 `deploy/unit1-orchestrator/internal/scheduler/pipeline.go` 新增共享判定函数：

```go
func canSkipUnchangedBuild(prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending bool) bool {
	return prevBuildSuccess && wikiComplete && staticComplete && !enrichmentPending
}
```

2. 更新 `pipeline.go:219-250`：

```go
			wikiComplete := p.builder.IsWikiComplete(repo.WikiDir)
			staticComplete := p.builder.IsStaticOutputComplete(repo.ID)
			enrichmentPending := p.builder.IsWikiEnrichmentPending(repo.WikiDir)

			// 只有在非强制构建、上一次构建完全成功、Wiki与静态资源齐全、且不存在待细化子页时，才安全跳过
			if canSkipUnchangedBuild(prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending) {
				...
			}
			if enrichmentPending {
				msg := "No new git commits, but wiki contains deferred/interrupted detail pages. Proceeding with incremental enrichment (--update)...\n"
				logBuf.WriteString(msg)
				log.Printf("[pipeline][%s] %s", repo.ID, strings.TrimSpace(msg))
			}
```

3. 同步更新 `deploy/unit1-orchestrator/internal/scheduler/cron.go:278-288`：

```go
			wikiComplete := s.builder.IsWikiComplete(repo.WikiDir)
			staticComplete := s.builder.IsStaticOutputComplete(repo.ID)
			enrichmentPending := s.builder.IsWikiEnrichmentPending(repo.WikiDir)
			if canSkipUnchangedBuild(prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending) {
```

4. 在 `pipeline.go` 构建完成后，若 `buildRes.Success && buildRes.Partial`，维持 DB 状态为 `"completed"`（保证门户与批跑统计兼容），同时在构建日志/摘要记录 `[partial: framework published, enrichment pending]`。

- [ ] **Step 4: 运行全量调度器单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./...`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 8**

```bash
git add deploy/unit1-orchestrator/internal/scheduler/pipeline.go deploy/unit1-orchestrator/internal/scheduler/cron.go deploy/unit1-orchestrator/internal/scheduler/pipeline_test.go
git commit -m "fix(scheduler): prevent 0-token skip when wiki has deferred detail pages awaiting nightly enrichment"
```

---

### Task 9: 渐进式编译环境变量配置与端到端验收

**Files:**
- Modify: `deploy/docker-compose.yml`

- [ ] **Step 1: 在 `deploy/docker-compose.yml` 增加框架优先编译与单页超时默认环境变量**

在 `deploy/docker-compose.yml` 的 `environment:` 中补充：

```yaml
      # 【渐进式保底编译：先出框架、子页超时跳过不拖垮全局、夜间增量细化】
      - OPENWIKI_SKELETON_FIRST=true
      - OPENWIKI_PAGE_TIMEOUT_SEC=600
      # 可选：首轮大仓批跑可设为 2400（40分钟软预算，到点优雅收尾并静态化发布，剩余子页留待夜间增量补全）
      # - OPENWIKI_RUN_SOFT_BUDGET_SEC=2400
      # 可选：单轮最多编译页数（0 为不限）
      # - OPENWIKI_MAX_PAGES_PER_RUN=0
```

- [ ] **Step 2: 端到端渐进式编译验收清单**

1. **首轮大仓保底验收**：选一个历史曾超时/失败的大仓，临时设 `OPENWIKI_MAX_PAGES_PER_RUN=3` 或 `OPENWIKI_RUN_SOFT_BUDGET_SEC=300` 触发构建：
   - 预期：优先生成 `openwiki/quickstart.md` 及前 2 个顶层框架页；到达上限后其余子页优雅跳过，任务正常走完 Step 2~5 静态化发布（Portal 可直接浏览图谱与骨架文档，MCP/QA 可正常问答），`openwiki/.last-update.json` 记录 `"status": "interrupted"`。
2. **夜间增量自动细化验收**：在**不推送任何新 Git 提交**的情况下，再次触发一次非强制构建（模拟夜间 Cron/Batch）：
   - 预期：流水线日志打印 `wiki contains deferred/interrupted detail pages. Proceeding with incremental enrichment (--update)...`，**不走 0-token 跳过**，自动补全剩余子文档并重新静态化发布；全部补齐后 `.last-update.json` 变为 `"status": "complete"`。
3. **完成后 0-token 跳过验收**：在 `.last-update.json` 变为 `"status": "complete"` 且无新提交时再触发一次构建：
   - 预期：命中 `Skipping wiki generation (0 tokens)`，恢复零开销跳过。

- [ ] **Step 3: 提交 Task 9**

```bash
git add deploy/docker-compose.yml
git commit -m "chore(deploy): enable skeleton-first progressive build guardrails in docker-compose"
```

