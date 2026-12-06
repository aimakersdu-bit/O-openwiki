# Dual-State Knowledge Governance (Dev-State Dynamic vs Governance-State Static) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build OpenWiki's dual-state knowledge architecture with two globally configured shared Git repositories (one mandatory Static Organizational Knowledge repo, one optional Dynamic Auto-Scanned Wiki repo), a dynamic-to-static drift trigger engine, RBAC-enforced review/direct-publish two-way GitOps, open MCP consumption with `knowledge_tier` tagging, and separate Dev-State (`workspace.html`) vs Governance-State (`governance.html`) UIs.

**Architecture:** All static organizational assets live in a single globally configured Git repository partitioned by `global/`, `repos/<encoded_repo_id>/`, and `projects/<project_id>/` (with `/` encoded as `__` for multi-segment repo IDs), materialized read-only via mirror sync (`org-static/`) without touching in-repo `docs/` (`in-repo/`), while `global/` is served from a single zero-fanout shared directory. Dynamic builds optionally publish asynchronously via a single-goroutine coalescing push queue (`DynamicGitPublisher`) and evaluate static drift (`DriftTriggerEngine`) into `static_review_tasks` without ever overwriting static content.

**Tech Stack:** Go 1.22+ (`unit1-orchestrator`, `unit2-portal`), MySQL-compatible schema (`deploy/schema.sql`, `internal/db`), Git CLI with credential redaction (`internal/scheduler/git.go`), Vanilla JS + HTML/CSS (`deploy/unit2-portal/public/`).

---

## File Structure Map

| Action | Path | Responsibility |
| :--- | :--- | :--- |
| Modify | `deploy/schema.sql` | Add MySQL-compatible DDL for `static_knowledge_docs`, `static_review_tasks`, `static_change_requests` |
| Modify | `deploy/unit1-orchestrator/internal/db/sqlite.go` | Register new governance tables, indices, and default `system_settings` keys in `migrate()` |
| Create | `deploy/unit1-orchestrator/internal/db/knowledge_governance.go` | CRUD for `KnowledgeReposConfig`, `StaticKnowledgeDoc`, `StaticReviewTask`, `StaticChangeRequest` |
| Create | `deploy/unit1-orchestrator/internal/db/knowledge_governance_test.go` | Unit tests for config parsing, doc upsert/cleanup, review task dedup/merge, change request lifecycle |
| Create | `deploy/unit1-orchestrator/internal/knowledge/frontmatter.go` | `EncodeRepoScopeKey`/`DecodeRepoScopeKey`, path/size sanitizer, YAML Frontmatter parse/render/stamp |
| Create | `deploy/unit1-orchestrator/internal/knowledge/frontmatter_test.go` | Unit tests for multi-segment repo keys, path traversal guards, Frontmatter roundtrip & stamping |
| Modify | `deploy/unit1-orchestrator/internal/scheduler/git.go` | Add authenticated `GitPullRebase`, `GitCommitAndPush`, `EnsureGitBranchInit` with `RedactGitSecrets` |
| Create | `deploy/unit1-orchestrator/internal/knowledge/gitops.go` | `StaticGitOpsManager` (mutex-guarded two-way GitOps, empty repo init, conflict abort, mirror sync, anti-loop SHA) |
| Create | `deploy/unit1-orchestrator/internal/knowledge/gitops_test.go` | Bare Git repo integration tests for push, pull, conflict abort, deletion mirror cleanup, webhook anti-loop |
| Create | `deploy/unit1-orchestrator/internal/knowledge/dynamic_publisher.go` | `DynamicGitPublisher` single-goroutine coalescing push queue + 16KB diff excerpt extractor |
| Create | `deploy/unit1-orchestrator/internal/knowledge/dynamic_publisher_test.go` | Concurrency tests pushing from multiple goroutines into one bare dynamic Git repo |
| Create | `deploy/unit1-orchestrator/internal/knowledge/drift.go` | `DriftTriggerEngine` (3-tier `watch_mode`, glob matching, task dedup, cycle freshness sweep) |
| Create | `deploy/unit1-orchestrator/internal/knowledge/drift_test.go` | Unit tests for `strict`/`auto`/`off`, glob matching, dedup merge, 16KB truncation, stale detection |
| Create | `deploy/unit1-orchestrator/internal/api/knowledge_governance.go` | 15 REST + Webhook handlers with strict domain/`global` RBAC & legacy migration endpoint |
| Create | `deploy/unit1-orchestrator/internal/api/knowledge_governance_test.go` | API tests verifying RBAC matrix, direct publish vs review queue, webhook secret & anti-loop |
| Modify | `deploy/unit1-orchestrator/internal/api/router.go` | Register `/api/knowledge/*` routes and hold `StaticGitOpsManager`/`DynamicGitPublisher`/`DriftTriggerEngine` |
| Modify | `deploy/unit1-orchestrator/internal/scheduler/pipeline.go` | Expose `BuildChangeEvent` callback (`repoID, commit, changedFiles, pagesUpdated`) after build completion |
| Modify | `deploy/unit1-orchestrator/main.go` | Wire `StaticGitOpsManager`, `DynamicGitPublisher`, `DriftTriggerEngine`, periodic sync & daily freshness crons |
| Modify | `deploy/unit2-portal/internal/api/router.go` | Add mandatory login Guard for `/api/knowledge/*` (bypassing only `/api/knowledge/static/webhook`) |
| Create | `deploy/unit2-portal/internal/api/knowledge_guard_test.go` | Verify unauthenticated `/api/knowledge/*` gets 401 while webhook passes through |
| Modify | `deploy/unit1-orchestrator/internal/mcp/server.go` | Add `knowledge_tier` field + global static doc listing/search + QA conflict arbitration prompt note |
| Modify | `deploy/unit1-orchestrator/internal/api/search.go` | Include `global-static/` docs and `knowledge_tier` badge in `/api/search` |
| Modify | `deploy/unit2-portal/public/js/api.js` | Add client methods for all `/api/knowledge/*` governance endpoints |
| Create | `deploy/unit2-portal/public/governance.html` | Standalone Governance-State UI (Asset Tree, Batch Upload, Drift & Freshness Diff Console, Approval Queue) |
| Create | `deploy/unit2-portal/public/js/governance.js` | Interactive controller for `governance.html` |
| Modify | `deploy/unit2-portal/public/admin.html` & `js/admin.js` | Refactor `📚 全局知识库Git配置` to global dual-repo config; collapse per-repo/project override into `<details>` |
| Modify | `deploy/unit2-portal/public/workspace.html` & `js/workspace.js` | Add top Dev/Gov/Admin switcher, replace Tab 4 with Dynamic Evolution Feed + link to `governance.html`, show `knowledge_tier` badges |

---

### Task 1: MySQL-Compatible Governance Schema & DB CRUD

**Files:**
- Modify: `deploy/schema.sql`
- Modify: `deploy/unit1-orchestrator/internal/db/sqlite.go:550-613`
- Create: `deploy/unit1-orchestrator/internal/db/knowledge_governance.go`
- Test: `deploy/unit1-orchestrator/internal/db/knowledge_governance_test.go`

- [ ] **Step 1: Write failing unit tests for governance DB helpers & config defaults**

Create `deploy/unit1-orchestrator/internal/db/knowledge_governance_test.go`:
```go
package db

import "testing"

func TestNormalizeKnowledgeReposConfig(t *testing.T) {
	cfg := NormalizeKnowledgeReposConfig(map[string]string{
		"static_knowledge_git_url":          " https://git.corp.local/org/static.git ",
		"static_knowledge_git_branch":       "",
		"static_knowledge_sync_interval_min": "0",
		"dynamic_knowledge_git_enabled":     "true",
		"dynamic_knowledge_git_url":         "https://git.corp.local/org/dynamic.git",
	})
	if cfg.StaticGitURL != "https://git.corp.local/org/static.git" {
		t.Fatalf("unexpected static url: %q", cfg.StaticGitURL)
	}
	if cfg.StaticBranch != "main" {
		t.Fatalf("expected default branch main, got %q", cfg.StaticBranch)
	}
	if cfg.SyncIntervalMin != 10 {
		t.Fatalf("expected default sync interval 10, got %d", cfg.SyncIntervalMin)
	}
	if !cfg.DynamicEnabled || cfg.DynamicBranch != "main" {
		t.Fatalf("expected dynamic enabled with default branch main, got %+v", cfg)
	}
}

func TestTruncateDiffExcerpt(t *testing.T) {
	big := make([]byte, 20000)
	for i := range big {
		big[i] = 'a'
	}
	out := TruncateDiffExcerpt(string(big), MaxDiffExcerptBytes)
	if len(out) > MaxDiffExcerptBytes+64 {
		t.Fatalf("expected truncated diff <= %d+64 bytes, got %d", MaxDiffExcerptBytes, len(out))
	}
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/db -run "TestNormalizeKnowledgeReposConfig|TestTruncateDiffExcerpt" -v`
Expected: FAIL (`undefined: NormalizeKnowledgeReposConfig`, `undefined: TruncateDiffExcerpt`).

- [ ] **Step 3: Add MySQL-compatible DDL to `deploy/schema.sql` and `internal/db/sqlite.go`**

In `deploy/schema.sql` (append at end) and inside `batchTables` in `deploy/unit1-orchestrator/internal/db/sqlite.go`:
```sql
CREATE TABLE IF NOT EXISTS static_knowledge_docs (
    id VARCHAR(128) PRIMARY KEY,
    scope_type VARCHAR(32) NOT NULL,
    scope_id VARCHAR(191) NOT NULL DEFAULT '',
    rel_path VARCHAR(512) NOT NULL,
    title VARCHAR(255) NOT NULL DEFAULT '',
    owner VARCHAR(128) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'approved',
    review_cycle_days INT NOT NULL DEFAULT 90,
    last_reviewed_at VARCHAR(64) NOT NULL DEFAULT '',
    watch_mode VARCHAR(16) NOT NULL DEFAULT 'auto',
    watch_repos_json TEXT,
    watch_paths_json TEXT,
    watch_dynamic_docs_json TEXT,
    git_commit_sha VARCHAR(64) NOT NULL DEFAULT '',
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS static_review_tasks (
    id INT AUTO_INCREMENT PRIMARY KEY,
    doc_id VARCHAR(128) NOT NULL,
    trigger_type VARCHAR(32) NOT NULL,
    trigger_repo_id VARCHAR(191) NOT NULL DEFAULT '',
    trigger_commit VARCHAR(64) NOT NULL DEFAULT '',
    changed_files_json TEXT,
    dynamic_diff_excerpt MEDIUMTEXT,
    state VARCHAR(32) NOT NULL DEFAULT 'open',
    resolved_by VARCHAR(128) NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    resolved_at DATETIME NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS static_change_requests (
    id INT AUTO_INCREMENT PRIMARY KEY,
    scope_type VARCHAR(32) NOT NULL,
    scope_id VARCHAR(191) NOT NULL DEFAULT '',
    title VARCHAR(255) NOT NULL DEFAULT '',
    submitter VARCHAR(128) NOT NULL DEFAULT '',
    files_json MEDIUMTEXT NOT NULL,
    commit_message VARCHAR(512) NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'pending',
    reviewer VARCHAR(128) NOT NULL DEFAULT '',
    review_comment TEXT,
    published_commit_sha VARCHAR(64) NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    reviewed_at DATETIME NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
```
Also add the 6 indices to `indices` in `sqlite.go`:
```go
`CREATE INDEX idx_static_docs_scope ON static_knowledge_docs(scope_type, scope_id)`,
`CREATE INDEX idx_static_docs_status ON static_knowledge_docs(status)`,
`CREATE INDEX idx_review_tasks_doc_state ON static_review_tasks(doc_id, state)`,
`CREATE INDEX idx_review_tasks_state ON static_review_tasks(state)`,
`CREATE INDEX idx_change_req_status ON static_change_requests(status)`,
`CREATE INDEX idx_change_req_scope ON static_change_requests(scope_type, scope_id)`,
```
And add default `system_settings` entries in `sqlite.go`:
```go
"static_knowledge_git_url":           "",
"static_knowledge_git_branch":        "main",
"static_knowledge_sync_interval_min": "10",
"static_knowledge_webhook_secret":    "",
"dynamic_knowledge_git_enabled":      "false",
"dynamic_knowledge_git_url":          "",
"dynamic_knowledge_git_branch":       "main",
```

- [ ] **Step 4: Implement `deploy/unit1-orchestrator/internal/db/knowledge_governance.go`**

Implement complete structs and CRUD methods:
- `const MaxDiffExcerptBytes = 16 * 1024`
- `type KnowledgeReposConfig struct` (`StaticGitURL`, `StaticBranch`, `SyncIntervalMin`, `WebhookSecret`, `DynamicEnabled`, `DynamicGitURL`, `DynamicBranch`, `LastStaticSyncAt`, `LastStaticHeadSHA`)
- `NormalizeKnowledgeReposConfig(kv map[string]string) KnowledgeReposConfig`
- `TruncateDiffExcerpt(diff string, maxBytes int) string`
- `GetKnowledgeReposConfig() (*KnowledgeReposConfig, error)` & `SaveKnowledgeReposConfig(cfg KnowledgeReposConfig) error`
- `type StaticKnowledgeDoc struct`, `UpsertStaticKnowledgeDoc(doc *StaticKnowledgeDoc) error`, `ListStaticKnowledgeDocs(scopeType, scopeID, status string) ([]StaticKnowledgeDoc, error)`, `GetStaticKnowledgeDoc(id string) (*StaticKnowledgeDoc, error)`, `UpdateStaticKnowledgeDocStatus(id, status, lastReviewedAt string) error`, `DeleteStaticDocsNotInSet(validIDs map[string]bool) (int, error)` (also marks orphaned `open` review tasks as `dismissed`)
- `type StaticReviewTask struct`, `UpsertOrMergeReviewTask(task *StaticReviewTask) (int64, error)` (deduplicates/merges when an `open` task for the same `doc_id` + `trigger_type` exists, truncating diff to `MaxDiffExcerptBytes`), `ListStaticReviewTasks(state, scopeType, scopeID string) ([]StaticReviewTask, error)`, `GetStaticReviewTask(id int64) (*StaticReviewTask, error)`, `ResolveStaticReviewTask(id int64, state, resolvedBy string) error`
- `type StaticChangeRequest struct`, `CreateStaticChangeRequest(req *StaticChangeRequest) (int64, error)`, `ListStaticChangeRequests(status, scopeType, scopeID string) ([]StaticChangeRequest, error)`, `GetStaticChangeRequest(id int64) (*StaticChangeRequest, error)`, `UpdateStaticChangeRequestStatus(id int64, status, reviewer, comment, commitSHA string) error`

- [ ] **Step 5: Run tests and commit**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/db -v`
Expected: PASS.
```bash
git add deploy/schema.sql deploy/unit1-orchestrator/internal/db/
git commit -m "feat(db): add dual-state knowledge governance tables and CRUD"
```

---

### Task 2: Frontmatter Governance Parser, Multi-Segment Repo Key Codec & Path Sanitizer

**Files:**
- Create: `deploy/unit1-orchestrator/internal/knowledge/frontmatter.go`
- Test: `deploy/unit1-orchestrator/internal/knowledge/frontmatter_test.go`

- [ ] **Step 1: Write failing unit tests**

Create `deploy/unit1-orchestrator/internal/knowledge/frontmatter_test.go`:
```go
package knowledge

import (
	"strings"
	"testing"
)

func TestEncodeDecodeRepoScopeKey(t *testing.T) {
	orig := "bxbank/DEO/xone-auth"
	enc := EncodeRepoScopeKey(orig)
	if enc != "bxbank__DEO__xone-auth" {
		t.Fatalf("unexpected encoded key: %q", enc)
	}
	if dec := DecodeRepoScopeKey(enc); dec != orig {
		t.Fatalf("expected %q, got %q", orig, dec)
	}
}

func TestSanitizeRelPath(t *testing.T) {
	if _, err := SanitizeRelPath("../secret.md"); err == nil {
		t.Fatal("expected error for path traversal")
	}
	if _, err := SanitizeRelPath("/etc/passwd"); err == nil {
		t.Fatal("expected error for absolute path")
	}
	clean, err := SanitizeRelPath("rules/clearing.md")
	if err != nil || clean != "rules/clearing.md" {
		t.Fatalf("unexpected clean path: %q err=%v", clean, err)
	}
}

func TestParseAndStampFrontmatter(t *testing.T) {
	raw := "---\ntitle: Clearing Rules\nowner: alice\nreview_cycle_days: 60\nwatch_mode: strict\nwatch_repos: [pay-core, ledger]\nwatch_paths: [\"src/clearing/**\", \"api/settle/*\"]\n---\n\n# Clearing Rules\nBody here.\n"
	fm, body := ParseFrontmatter(raw, "clearing.md")
	if fm.Title != "Clearing Rules" || fm.Owner != "alice" || fm.ReviewCycleDays != 60 || fm.WatchMode != "strict" {
		t.Fatalf("unexpected frontmatter: %+v", fm)
	}
	if len(fm.WatchRepos) != 2 || len(fm.WatchPaths) != 2 {
		t.Fatalf("expected 2 watch repos and paths, got %+v", fm)
	}
	if !strings.Contains(body, "Body here.") {
		t.Fatalf("unexpected body: %q", body)
	}

	stamped := StampReviewedAt(raw, "clearing.md", "2026-12-06", "bob")
	fm2, _ := ParseFrontmatter(stamped, "clearing.md")
	if fm2.LastReviewedAt != "2026-12-06" || fm2.Status != "approved" {
		t.Fatalf("stamp failed: %+v", fm2)
	}
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/knowledge -v`
Expected: FAIL (package does not exist yet).

- [ ] **Step 3: Implement `deploy/unit1-orchestrator/internal/knowledge/frontmatter.go`**

Implement:
- `const MaxSingleUploadBytes = 2 * 1024 * 1024` and `const MaxBatchUploadFiles = 100`
- `EncodeRepoScopeKey(repoID string) string` (`strings.ReplaceAll(strings.Trim(repoID, "/"), "/", "__")`)
- `DecodeRepoScopeKey(encoded string) string` (`strings.ReplaceAll(encoded, "__", "/")`)
- `ComputeDocID(scopeType, scopeID, relPath string) string` (SHA-256 hex prefix 24 chars of `scopeType + "|" + scopeID + "|" + relPath`)
- `SanitizeRelPath(p string) (string, error)` (rejects empty, leading `/`, `..` segments, `\`, control chars)
- `StaticFrontmatter` struct (`Title`, `Owner`, `Status`, `ReviewCycleDays`, `LastReviewedAt`, `WatchMode`, `WatchRepos`, `WatchPaths`, `WatchDynamicDocs`)
- `ParseFrontmatter(raw, filename string) (StaticFrontmatter, string)` (extracts YAML `--- ... ---` block, falls back to first `# Heading` or filename stem, defaults `Status="approved"`, `ReviewCycleDays=90`, `WatchMode="auto"`)
- `RenderFrontmatter(fm StaticFrontmatter, body string) string`
- `StampReviewedAt(raw, filename, dateStr, reviewer string) string`

- [ ] **Step 4: Run tests and commit**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/knowledge -v`
Expected: PASS.
```bash
git add deploy/unit1-orchestrator/internal/knowledge/frontmatter*
git commit -m "feat(knowledge): add frontmatter parser, multi-segment repo codec, and path sanitizer"
```

---

### Task 3: Authenticated Bidirectional Git Helpers & `StaticGitOpsManager`

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/scheduler/git.go:322-361`
- Create: `deploy/unit1-orchestrator/internal/knowledge/gitops.go`
- Test: `deploy/unit1-orchestrator/internal/knowledge/gitops_test.go`

- [ ] **Step 1: Write failing bare-Git integration tests in `gitops_test.go`**

Create `deploy/unit1-orchestrator/internal/knowledge/gitops_test.go`:
```go
package knowledge

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func initBareRepo(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "static-knowledge.git")
	cmd := exec.Command("git", "init", "--bare", "-b", "main", bare)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %s %v", string(out), err)
	}
	return bare
}

func TestStaticGitOpsManager_EmptyInitPublishSyncAndDeleteMirror(t *testing.T) {
	bare := initBareRepo(t)
	baseDir := t.TempDir()
	mgr := NewStaticGitOpsManager(baseDir)

	// 1. Publish into an empty bare repo (auto-initializes branch)
	res, err := mgr.PublishFiles(bare, "main", "repo", "bxbank/DEO/pay", []FileChange{
		{RelPath: "rules/clearing.md", Action: "upsert", Content: "# Clearing\nRule 1\n"},
		{RelPath: "ops/runbook.md", Action: "upsert", Content: "# Runbook\nStep 1\n"},
	}, "docs(static): initial rules", "alice")
	if err != nil {
		t.Fatalf("PublishFiles into empty bare repo failed: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatal("expected non-empty commit SHA")
	}

	// 2. Anti-loop webhook check skips self-published SHA
	syncRes, err := mgr.SyncFromRemote(bare, "main", res.CommitSHA)
	if err != nil {
		t.Fatalf("SyncFromRemote anti-loop failed: %v", err)
	}
	if !syncRes.SkippedSelfPush {
		t.Fatal("expected SkippedSelfPush=true for matching lastPublishedSHA")
	}

	// 3. Mirror sync into target openwiki/knowledge/org-static while preserving in-repo/
	targetKnowledgeDir := filepath.Join(t.TempDir(), "openwiki", "knowledge")
	if err := os.MkdirAll(filepath.Join(targetKnowledgeDir, "in-repo"), 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(targetKnowledgeDir, "in-repo", "keep.md"), []byte("# Keep"), 0644)

	n, err := mgr.MirrorScopeToKnowledgeDir("repo", "bxbank/DEO/pay", targetKnowledgeDir)
	if err != nil || n != 2 {
		t.Fatalf("expected 2 mirrored files, got %d err=%v", n, err)
	}

	// 4. Delete one doc and verify mirror cleans up ghost file while preserving in-repo/
	_, err = mgr.PublishFiles(bare, "main", "repo", "bxbank/DEO/pay", []FileChange{
		{RelPath: "ops/runbook.md", Action: "delete"},
	}, "docs(static): remove obsolete runbook", "alice")
	if err != nil {
		t.Fatalf("PublishFiles delete failed: %v", err)
	}
	n2, err := mgr.MirrorScopeToKnowledgeDir("repo", "bxbank/DEO/pay", targetKnowledgeDir)
	if err != nil || n2 != 1 {
		t.Fatalf("expected 1 mirrored file after delete, got %d err=%v", n2, err)
	}
	if _, err := os.Stat(filepath.Join(targetKnowledgeDir, "org-static", "ops", "runbook.md")); !os.IsNotExist(err) {
		t.Fatal("expected deleted file to be removed from org-static")
	}
	if _, err := os.Stat(filepath.Join(targetKnowledgeDir, "in-repo", "keep.md")); err != nil {
		t.Fatal("expected in-repo/keep.md to remain intact")
	}
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/knowledge -run TestStaticGitOpsManager -v`
Expected: FAIL (`undefined: NewStaticGitOpsManager`).

- [ ] **Step 3: Add `GitPullRebase`, `GitCommitAndPush`, and `EnsureGitRepoSynced` to `internal/scheduler/git.go`**

In `deploy/unit1-orchestrator/internal/scheduler/git.go`, add exported authenticated helpers reusing `buildGitAuthCommand` and `RedactGitSecrets`:
- `GitPullRebase(repoPath, branch string) error` — runs `git pull --rebase origin <branch>`; on error invokes `git rebase --abort` so working tree stays clean and returns `ErrGitRebaseConflict` when conflict detected.
- `GitCommitAndPush(repoPath, branch, authorName, authorEmail, commitMsg string) (string, error)` — stages `git add -A`, checks `git status --porcelain`, commits with `-c user.name=... -c user.email=...`, runs `git push -u origin <branch>` via `buildGitAuthCommand`, returns new `HEAD` SHA.
- `EnsureGitRepoInitialized(gitURL, localPath, branch string) error` — clones `gitURL` into `localPath`; if remote is an empty repository (0 commits / branch missing), runs `git init -b <branch>` + `git remote add origin <targetURL>` cleanly.
- `GitDiffNameOnly(repoPath, fromSHA, toSHA string) ([]string, error)` and `GitDiffPatch(repoPath, fromSHA, toSHA string) (string, error)`.

- [ ] **Step 4: Implement `deploy/unit1-orchestrator/internal/knowledge/gitops.go`**

Implement `StaticGitOpsManager`:
- Fields: `mu sync.Mutex`, `baseDir string`, `staticHubDir` (`<baseDir>/static-hub`), `globalStaticDir` (`<baseDir>/global-static`), `lastPublishedSHA string`, `lastURL string`.
- `ScopeRootRel(scopeType, scopeID string) (string, error)` mapping `global` -> `global`, `repo` -> `repos/<EncodeRepoScopeKey(scopeID)>`, `project` -> `projects/<scopeID>`.
- `PublishFiles(gitURL, branch, scopeType, scopeID string, files []FileChange, commitMsg, author string) (*PublishResult, error)`:
  - Validates limits (`len(files) <= MaxBatchUploadFiles`, each `len(content) <= MaxSingleUploadBytes`, `SanitizeRelPath`);
  - Locks `mu`, calls `scheduler.EnsureGitRepoInitialized`, calls `scheduler.GitPullRebase` (if repo has remote commits), applies upserts (stamping Frontmatter via `EnsureFrontmatter`) & deletes, calls `scheduler.GitCommitAndPush`, records `lastPublishedSHA`, syncs `global-static/` if `scopeType == "global"`.
- `SyncFromRemote(gitURL, branch, webhookAfterSHA string) (*SyncResult, error)`:
  - Anti-loop check: if `webhookAfterSHA != "" && webhookAfterSHA == m.lastPublishedSHA`, return `{SkippedSelfPush: true}`.
  - Records `beforeSHA`, pulls remote, computes `changedFiles` via `GitDiffNameOnly`, determines impacted `(scopeType, scopeID)` tuples, refreshes `global-static/` mirror if `global/` changed.
- `ScanAllDocs() ([]ScannedStaticDoc, error)`: walks `staticHubDir` (`global/`, `repos/`, `projects/`), parses Frontmatter, decodes `repos/<encoded>` back to `repo_id`, returns full doc inventory for DB index sync.
- `MirrorScopeToKnowledgeDir(scopeType, scopeID, targetKnowledgeDir string) (int, error)`: mirrors `<staticHubDir>/<scopeRel>` into `<targetKnowledgeDir>/org-static` by recreating/cleaning stale files strictly inside `org-static/` without touching `in-repo/`.

- [ ] **Step 5: Run tests and commit**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/knowledge ./internal/scheduler -v`
Expected: PASS.
```bash
git add deploy/unit1-orchestrator/internal/scheduler/git.go deploy/unit1-orchestrator/internal/knowledge/gitops*
git commit -m "feat(knowledge): implement authenticated two-way StaticGitOpsManager with mirror sync"
```

---

### Task 4: `DynamicGitPublisher` Coalescing Queue & `DriftTriggerEngine`

**Files:**
- Create: `deploy/unit1-orchestrator/internal/knowledge/dynamic_publisher.go`
- Test: `deploy/unit1-orchestrator/internal/knowledge/dynamic_publisher_test.go`
- Create: `deploy/unit1-orchestrator/internal/knowledge/drift.go`
- Test: `deploy/unit1-orchestrator/internal/knowledge/drift_test.go`

- [ ] **Step 1: Write failing tests for coalescing dynamic push & drift trigger rules**

Create `deploy/unit1-orchestrator/internal/knowledge/dynamic_publisher_test.go`:
```go
package knowledge

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDynamicGitPublisher_ConcurrentCoalesceNoConflict(t *testing.T) {
	bare := initBareRepo(t)
	hubBase := t.TempDir()
	pub := NewDynamicGitPublisher(hubBase, 80*time.Millisecond)
	pub.Configure(true, bare, "main")
	pub.Start()
	defer pub.Stop()

	var wg sync.WaitGroup
	for _, repoID := range []string{"repo-a", "bxbank/DEO/repo-b", "repo-c"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			wikiDir := filepath.Join(t.TempDir(), "openwiki")
			_ = os.MkdirAll(wikiDir, 0755)
			_ = os.WriteFile(filepath.Join(wikiDir, "overview.md"), []byte("# "+id+"\nUpdated.\n"), 0644)
			pub.Enqueue(DynamicPublishEvent{
				ScopeType: "repo",
				ScopeID:   id,
				WikiDir:   wikiDir,
				CommitSHA: "abc1234",
			})
		}(repoID)
	}
	wg.Wait()
	if err := pub.FlushNow(); err != nil {
		t.Fatalf("FlushNow failed: %v", err)
	}
	// Verify all 3 repos landed in dynamic-hub
	for _, enc := range []string{"repo-a", "bxbank__DEO__repo-b", "repo-c"} {
		p := filepath.Join(hubBase, "dynamic-hub", "repos", enc, "overview.md")
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected published dynamic file %s: %v", p, err)
		}
	}
}
```

Create `deploy/unit1-orchestrator/internal/knowledge/drift_test.go`:
```go
package knowledge

import (
	"testing"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

func TestMatchDriftRules(t *testing.T) {
	docStrict := db.StaticKnowledgeDoc{
		ID:             "d1",
		ScopeType:      "repo",
		ScopeID:        "pay-core",
		WatchMode:      "strict",
		WatchPathsJSON: `["src/clearing/**"]`,
	}
	if !ShouldTriggerDrift(docStrict, DynamicUpdateSignal{RepoID: "pay-core", ChangedFiles: []string{"src/clearing/settle.go"}, PagesUpdated: 1}) {
		t.Fatal("expected strict glob match to trigger")
	}
	if ShouldTriggerDrift(docStrict, DynamicUpdateSignal{RepoID: "pay-core", ChangedFiles: []string{"README.md"}, PagesUpdated: 1}) {
		t.Fatal("expected non-matching path under strict mode NOT to trigger")
	}

	docOff := db.StaticKnowledgeDoc{ID: "d2", ScopeType: "repo", ScopeID: "pay-core", WatchMode: "off"}
	if ShouldTriggerDrift(docOff, DynamicUpdateSignal{RepoID: "pay-core", ChangedFiles: []string{"src/clearing/settle.go"}, PagesUpdated: 5}) {
		t.Fatal("expected watch_mode=off NOT to trigger")
	}

	docAuto := db.StaticKnowledgeDoc{ID: "d3", ScopeType: "repo", ScopeID: "pay-core", WatchMode: "auto"}
	if !ShouldTriggerDrift(docAuto, DynamicUpdateSignal{RepoID: "pay-core", PagesUpdated: 2}) {
		t.Fatal("expected auto mode with PagesUpdated>0 to trigger")
	}
	if ShouldTriggerDrift(docAuto, DynamicUpdateSignal{RepoID: "pay-core", PagesUpdated: 0}) {
		t.Fatal("expected auto mode with PagesUpdated==0 NOT to trigger")
	}

	if !IsDocCycleExpired(db.StaticKnowledgeDoc{ReviewCycleDays: 30, LastReviewedAt: "2026-10-01"}, time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("expected doc older than 30 days to be cycle expired")
	}
}
```

- [ ] **Step 2: Run tests to verify failure**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/knowledge -run "TestDynamicGitPublisher|TestMatchDriftRules" -v`
Expected: FAIL (undefined types/functions).

- [ ] **Step 3: Implement `dynamic_publisher.go` and `drift.go`**

- `dynamic_publisher.go`:
  - `DynamicPublishEvent{ScopeType, ScopeID, WikiDir, CommitSHA, ChangedFiles, PagesUpdated}`
  - `DynamicGitPublisher` with buffered channel (size 256), coalescing ticker (default 5s), single worker goroutine, `FlushNow()` for deterministic testing/shutdown, copies dynamic `.md` + `.last-update.json` (excluding `knowledge/`), runs `EnsureGitRepoInitialized` + `GitPullRebase` + `GitCommitAndPush` (with 3-retry backoff), extracts `<= 16KB` Markdown diff via `GitDiffPatch` + `db.TruncateDiffExcerpt`, and invokes `onBatchPublished(events, diffByScope)` callback if registered.
- `drift.go`:
  - `DynamicUpdateSignal{RepoID, ProjectIDs, CommitSHA, ChangedFiles, UpdatedDynamicDocs, PagesUpdated, DiffExcerpt}`
  - `MatchGlobPath(pattern, filePath string) bool` (supports `**`, `*`, `?`)
  - `ShouldTriggerDrift(doc db.StaticKnowledgeDoc, sig DynamicUpdateSignal) bool` implementing the 3-tier noise filter (`off` / `strict` / `auto`)
  - `IsDocCycleExpired(doc db.StaticKnowledgeDoc, now time.Time) bool`
  - `DriftTriggerEngine` with `EvaluateDynamicUpdate(sig DynamicUpdateSignal) (int, error)` (queries candidate docs, upserts/merges `static_review_tasks`, sets doc status to `needs_review`) and `RunCycleFreshnessSweep(now time.Time) (int, error)` (marks expired docs `stale` and upserts `cycle_expired` review task).

- [ ] **Step 4: Run tests and commit**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/knowledge -v`
Expected: PASS.
```bash
git add deploy/unit1-orchestrator/internal/knowledge/dynamic_publisher* deploy/unit1-orchestrator/internal/knowledge/drift*
git commit -m "feat(knowledge): add coalescing DynamicGitPublisher and DriftTriggerEngine"
```

---

### Task 5: Orchestrator Governance APIs, Portal Login Guard, RBAC & Pipeline/Cron Wiring

**Files:**
- Create: `deploy/unit1-orchestrator/internal/api/knowledge_governance.go`
- Test: `deploy/unit1-orchestrator/internal/api/knowledge_governance_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go:250-335`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/pipeline.go:535-720`
- Modify: `deploy/unit1-orchestrator/main.go:105-145`
- Modify: `deploy/unit2-portal/internal/api/router.go:145-171`
- Test: `deploy/unit2-portal/internal/api/knowledge_guard_test.go`

- [ ] **Step 1: Write failing RBAC & Portal Guard tests**

Create `deploy/unit1-orchestrator/internal/api/knowledge_governance_test.go` covering:
1. `canDirectlyPublishStatic(authCtx, scopeType, scopeID, domain)`:
   - `super_admin` -> `true` for `global`, `repo`, `project`;
   - `group_leader` (domain `finance`) -> `false` for `global`, `true` for `finance` repo/project, `false` for `hr` repo/project;
   - `viewer` -> `false` for all scopes.
2. `verifyWebhookSignature(r, secret)` supporting both `X-Gitlab-Token` and `X-Hub-Signature-256`.

Create `deploy/unit2-portal/internal/api/knowledge_guard_test.go` verifying that unauthenticated requests to `/api/knowledge/static/publish` and `/api/knowledge/repos-config` receive `401 Unauthorized`, while `/api/knowledge/static/webhook` bypasses Portal session auth (validated by Orchestrator webhook secret).

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run "TestCanDirectlyPublishStatic|TestVerifyWebhookSignature" -v
cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./internal/api -run TestKnowledgePortalGuard -v
```
Expected: FAIL.

- [ ] **Step 3: Implement `knowledge_governance.go`, register routes, wire `BuildPipeline` & `main.go`, and add Portal Guard**

1. In `deploy/unit1-orchestrator/internal/api/knowledge_governance.go`, implement all 15 handlers from Spec §6:
   - `GET/PUT /api/knowledge/repos-config` (`PUT` strictly `super_admin`; hot-reloads `DynamicGitPublisher.Configure(...)`)
   - `POST /api/knowledge/repos-config/test` (`super_admin`, calls `scheduler.TestGitConnection`)
   - `POST /api/knowledge/static/sync` (`super_admin`/`group_leader`, calls `StaticGitOpsManager.SyncFromRemote`, reconciles `static_knowledge_docs`, triggers `BuildModeKnowledgeOnly` on impacted repos/projects)
   - `POST /api/knowledge/static/webhook` (validates `static_knowledge_webhook_secret`, extracts `after` SHA, invokes `SyncFromRemote` with anti-loop check)
   - `GET /api/knowledge/static/docs` & `GET /api/knowledge/static/doc` (reads index & file content from `static-hub` + open review tasks)
   - `POST /api/knowledge/static/publish` (enforces `canDirectlyPublishStatic`: authorized admins call `StaticGitOpsManager.PublishFiles` + immediate `BuildModeKnowledgeOnly`; non-direct users insert `static_change_requests` with `status='pending'`)
   - `GET /api/knowledge/static/changes`, `POST /api/knowledge/static/changes/{id}/approve`, `POST /api/knowledge/static/changes/{id}/reject` (approve enforces exact same `canDirectlyPublishStatic` check, returns `409 Conflict` if rebase conflict occurs)
   - `GET /api/knowledge/static/reviews`, `POST /api/knowledge/static/reviews/{id}/confirm` (stamps `last_reviewed_at` in static Git repo + resolves task), `POST /api/knowledge/static/reviews/{id}/suggest` (optional LLM diff suggestion via internal LLM proxy without mutating file)
   - `POST /api/knowledge/static/migrate-legacy` (`super_admin`, exports existing `repo_custom_pages (kind=human_static)` and `project_custom_docs` into `repos/<encoded>/` and `projects/<id>/` in static Git repo)
2. In `deploy/unit1-orchestrator/internal/scheduler/pipeline.go`:
   - Add `type RepoWikiChangeEvent struct { RepoID, CommitSHA, WikiDir string; ChangedFiles []string; PagesUpdated int }` and `SetOnRepoWikiDetailedChanged(fn func(RepoWikiChangeEvent))`; fire it alongside existing `onRepoWikiChanged`.
   - Before running `BuildModeFull`, invoke `SetHumanStaticMaterializer` / static mirror hook so `openwiki/knowledge/org-static/` is refreshed from `static-hub` before AI build and checked by `VerifyStaticKnowledgeIntegrity`.
3. In `deploy/unit1-orchestrator/main.go`:
   - Instantiate `StaticGitOpsManager`, `DynamicGitPublisher`, `DriftTriggerEngine` and attach them to `api.Server`;
   - Wire `SetOnRepoWikiDetailedChanged` -> `DynamicGitPublisher.Enqueue(...)` + `DriftTriggerEngine.EvaluateDynamicUpdate(...)`;
   - Register periodic static sync cron (`*/10 * * * *`) and daily freshness sweep cron (`0 6 * * *`).
4. In `deploy/unit2-portal/internal/api/router.go`:
   - Add `knowledgeGuard` on `/api/knowledge/` requiring logged-in session (and `super_admin` on `PUT /api/knowledge/repos-config` and `POST /api/knowledge/static/migrate-legacy`), explicitly allowing `/api/knowledge/static/webhook` through without session cookie.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api ./internal/scheduler -v
cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./internal/api -v
```
Expected: PASS.
```bash
git add deploy/unit1-orchestrator/ deploy/unit2-portal/internal/api/
git commit -m "feat(api,portal): wire dual-state knowledge governance APIs, RBAC guard, and pipeline triggers"
```

---

### Task 6: Consumption Layer Fusion (`knowledge_tier`, Global Static Space & Conflict Arbitration)

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/mcp/server.go`
- Test: `deploy/unit1-orchestrator/internal/mcp/server_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/search.go`

- [ ] **Step 1: Write failing MCP test for `knowledge_tier` tagging**

In `deploy/unit1-orchestrator/internal/mcp/server_test.go`, add `TestListRepositoryDocs_IncludesKnowledgeTier` asserting that docs under `knowledge/org-static/` return `knowledge_tier: "static_approved"` (or `"static_needs_review"` when DB status is `needs_review`), while dynamic docs return `knowledge_tier: "dynamic_auto"`.

- [ ] **Step 2: Run test to verify failure**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/mcp -run TestListRepositoryDocs_IncludesKnowledgeTier -v`
Expected: FAIL (`knowledge_tier` field missing).

- [ ] **Step 3: Implement `knowledge_tier` tagging, global-static inclusion, and arbitration prompt**

1. In `internal/mcp/server.go`:
   - Add `KnowledgeTier string `json:"knowledge_tier"`` to `docListItem` (`static_approved`, `static_needs_review`, `static_stale`, `dynamic_auto`).
   - Enrich `list_repository_docs` and `search_project_wikis` with `knowledge_tier` and include `/data/openwiki/knowledge-repos/global-static/` matches as `scope="global"`.
   - Prepend concise conflict arbitration rule in QA prompt builder: when static organizational docs conflict with dynamic code-scanned docs, report both the authoritative policy and the observed code deviation.
2. In `internal/api/search.go`:
   - Include `global-static/` Markdown files in `/api/search` results with `knowledge_tier: "static_approved"` and attach `knowledge_tier` to repo/project hits (`org-static/` vs dynamic).

- [ ] **Step 4: Run tests and commit**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/mcp ./internal/api -v`
Expected: PASS.
```bash
git add deploy/unit1-orchestrator/internal/mcp/ deploy/unit1-orchestrator/internal/api/search.go
git commit -m "feat(mcp,search): expose knowledge_tier, global-static search, and static-vs-dynamic arbitration"
```

---

### Task 7: Dual-State Frontend UI (`governance.html`, `admin.html` Global Dual-Repo Config, `workspace.html` Dev-State Cleanup)

**Files:**
- Modify: `deploy/unit2-portal/public/js/api.js`
- Create: `deploy/unit2-portal/public/governance.html`
- Create: `deploy/unit2-portal/public/js/governance.js`
- Modify: `deploy/unit2-portal/public/admin.html`
- Modify: `deploy/unit2-portal/public/js/admin.js`
- Modify: `deploy/unit2-portal/public/workspace.html`
- Modify: `deploy/unit2-portal/public/js/workspace.js`

- [ ] **Step 1: Add all Governance API client methods in `deploy/unit2-portal/public/js/api.js`**

Add `getKnowledgeReposConfig`, `saveKnowledgeReposConfig`, `testKnowledgeRepoConnection`, `syncStaticKnowledge`, `listStaticKnowledgeDocs`, `getStaticKnowledgeDoc`, `publishStaticKnowledge`, `listStaticChangeRequests`, `approveStaticChangeRequest`, `rejectStaticChangeRequest`, `listStaticReviewTasks`, `confirmStaticReviewTask`, `suggestStaticReviewDraft`, `migrateLegacyStaticKnowledge`.

- [ ] **Step 2: Create standalone Governance-State UI (`governance.html` + `js/governance.js`)**

Zero external CDN dependencies (reuses `css/style.css` + clean dedicated theme matching `workspace.html`), featuring:
- Top bar with clear 3-mode switcher: `🔵 开发态工作台 (workspace.html)` | `🟣 维护态工作台 (governance.html, active)` | `⚙️ 运维管理后台 (admin.html)`.
- **Tab 1 — 📚 组织资产树与批量导入**：Scope tabs (`🌐 全行公共 global` / `📦 单仓 repos` / `🏢 多仓项目 projects`), target selector, directory file tree with status pills (`approved`/`needs_review`/`stale`), right-pane Markdown editor + Frontmatter Governance inputs (`owner`, `review_cycle_days`, `watch_mode`, `watch_repos`, `watch_paths`) + multi-file / folder batch upload (`<=2MB/file, <=100 files`), role-aware action button (`🚀 直接发布入仓` for `super_admin`/authorized `group_leader`, `📨 提交人工审核` for regular users).
- **Tab 2 — 🔥 保鲜与漂移复核台**：Shows open `needs_review` (dynamic code trigger) & `stale` (cycle expired) tasks; clicking a task opens split-pane view (**Left:** Static Authoritative Markdown; **Right:** Triggering Dynamic Commit + Changed Files + Dynamic Diff Excerpt) with buttons `✅ 一键确认保鲜`, `🤖 生成修订建议草稿`, and `✏️ 载入编辑器修订`.
- **Tab 3 — 📋 审校发布队列**：Lists `pending` / `approved` / `rejected` / `conflict` change requests with file diff preview and `✅ 批准并提交静态仓` / `❌ 驳回` controls.

- [ ] **Step 3: Refactor `admin.html` & `admin.js` (Global Dual-Repo Config + Collapse Per-Repo Escape Hatch)**

- Upgrade `#knowledgeGitSection` (`📚 全局知识库Git配置` tab) to configure:
  - 🟣 全局静态知识库 Git 地址、分支、轮询周期、Webhook 密钥 + `🧪 测试连通` + `💾 保存配置` + `🔄 立即全量同步` + `📦 一键迁移历史静态文档`；
  - 🔵 全局动态知识库 Git 开关（Checkbox）+ 地址 + 分支 + `🧪 测试连通`；
  - Clear status banner showing last static sync time & HEAD SHA.
- In `#projectKnowledgeModal` and `#customWikiModal` Tab 3, wrap the legacy per-project/per-repo `knowledge_git_url` inputs inside `<details><summary>⚙️ 高级：自定义独立知识库覆盖（默认继承全局共享仓）</summary>...</details>`.
- Add `🟣 维护态工作台 (governance.html)` link to `admin.html` top navbar.

- [ ] **Step 4: Update `workspace.html` & `workspace.js` (Dev-State Cleanup)**

- Add `🟣 维护态 (静态资产)` link in `workspace.html` top navbar.
- Replace Tab 4 (`data-ws-tab="knowledgegit"`) with **`📊 4. 动态演化 & 漂移联动`** showing recent open `needs_review` drift alerts triggered by dynamic builds + direct jump button to `governance.html` (eliminating duplicate per-repo Git config forms).
- Render `🟣 静态权威` / `🔵 动态扫描` badges next to doc items and search hits using `knowledge_tier`.

- [ ] **Step 5: Verify JS syntax and commit**

Run:
```bash
node --check /Users/bigc/openwiki/deploy/unit2-portal/public/js/api.js \
  && node --check /Users/bigc/openwiki/deploy/unit2-portal/public/js/governance.js \
  && node --check /Users/bigc/openwiki/deploy/unit2-portal/public/js/admin.js \
  && node --check /Users/bigc/openwiki/deploy/unit2-portal/public/js/workspace.js
```
Expected: exit code 0.
```bash
git add deploy/unit2-portal/public/
git commit -m "feat(ui): add governance.html static console, global dual-repo admin tab, and workspace dev-state cleanup"
```

---

### Task 8: Full Local Verification, ECS Deployment & Live End-to-End Evidence Suite

**Files:**
- Verification across `deploy/unit1-orchestrator` and `deploy/unit2-portal` + live ECS `i-0jle27a6ly22jmi67ybd`

- [ ] **Step 1: Run full local Go test & build suite**

Run:
```bash
cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./... && go build ./...
cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./... && go build ./...
```
Expected: All packages PASS, exit code 0.

- [ ] **Step 2: Push branch and deploy `orchestrator` + `portal` + `public/` to ECS `i-0jle27a6ly22jmi67ybd`**

Push `feat/v0.9.0-large-repo-stability`, download archive on ECS, compile both `orchestrator` and `portal` binaries (since Portal now has the `/api/knowledge/` login guard!), install `/opt/openwiki/bin/orchestrator`, `/opt/openwiki/bin/portal`, `/opt/openwiki/public/`, restart both services, and verify `:3009/api/health` + `:8099/api/version`.

- [ ] **Step 3: Execute live ECS E2E verification script with full evidence and cleanup**

Verify on live ECS:
1. Portal Guard rejects unauthenticated `/api/knowledge/repos-config` with `401`.
2. Configure temp bare static Git repo (`/tmp/e2e-static.git`) and temp bare dynamic Git repo (`/tmp/e2e-dynamic.git`) via `PUT /api/knowledge/repos-config`.
3. Regular user `POST /api/knowledge/static/publish` creates `static_change_requests (status=pending)`; `super_admin` approves -> verified Commit appears in `git -C /tmp/e2e-static.git log`.
4. `super_admin` direct `POST /api/knowledge/static/publish` on `global/` and `repo` commits directly to `/tmp/e2e-static.git` and mirrors to `org-static/`.
5. Trigger dynamic update signal -> static doc transitions to `needs_review` with open `static_review_tasks` carrying diff excerpt -> `POST /api/knowledge/static/reviews/{id}/confirm` stamps `last_reviewed_at` back into `/tmp/e2e-static.git` and returns status to `approved`.
6. Delete doc -> verify ghost file removed from `org-static/`.
7. Verify `governance.html`, `admin.html`, `workspace.html` served cleanly and open MCP `POST /mcp` works without token with `knowledge_tier` present.
8. Restore original `system_settings` and remove all `/tmp/e2e-*` artifacts.
