# Plan 3: 多仓架构升级（v0.9.0 Wiki Workspace 联邦检索 + 二级摘要聚合 + 全链路治理）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 废除依赖单机源码软链的虚拟 Monorepo 拼装模式并修复现网项目输出目录错位（`<wsDir>/openwiki` vs `_project_hub/openwiki`），基于 OpenWiki v0.9.0 原生 `WikiWorkspace` 联邦注册表（含中文 CJK 分词增强）与二级 Wiki 摘要工作区，重构项目构建、项目 QA、自定义知识维护、全链路 RBAC/Nginx/MCP 权限隔离、静/动态知识保鲜与基于 `digest_hash` 的单多仓联动更新，使多仓构建/问答内存压降至 200MB 以内并彻底解除多仓源码必须同机挂载的限制。

**Architecture:**
1. **数据层（Task 1）**：零停机幂等扩展 MySQL `projects` 可选列，新增 `project_custom_docs`（联合索引 `VARCHAR(191)` 兼容 MySQL 5.7）与 `mcp_tokens` 表，100% 兼容历史项目数据；
2. **检索增强层（Task 2）**：在 `src/retrieval/wiki.ts` 为 FTS5 补充中文 CJK bigram 分词，并确保 `/openwiki/knowledge/*.md` 在被 AI 写保护（Plan 4 Task 1）的同时仍可被只读检索；
3. **联邦注册表与摘要工作区（Tasks 3~5）**：`SyncWikiWorkspacesRegistry` 严格满足 v0.9.0 校验红线（`EvalSymlinks` 真实路径、`.git` + `.last-update.json`、`len(wikis) >= 2`、名称 ≤ 80 字符且大小写不敏感唯一、跳过 `role=ignore`、同时注册项目中心 `<wsDir>` 使项目自定义知识可被联邦检索）；`PrepareDigestWorkspace` 统一项目输出根到 `<wsDir>/openwiki/`，执行 `git init`、拷贝成员仓 `openwiki/*.md` 与 `openwiki/knowledge/` 图片资产、惰性迁移历史 `_project_hub/openwiki/knowledge/`、将 `custom_prompt` 写入 `<wsDir>/openwiki/INSTRUCTIONS.md`、在 `digest` 模式下跳过源码 `linker.js`、修复 `handleBatchCompletedProjects` 并补齐单仓 Cron 凌晨 `05:30` `digest_hash` 防抖汇总聚合；
4. **联邦检索与轻量项目 QA（Tasks 6~7）**：按正确双参数签名（`searchWiki(root, req)` / `readWikiSections(root, { ..., sections })`）桥接 v0.9.0 检索引擎并支持单仓降级兜底；改造 `qa-daemon.js` 读取 `members-manifest.json`（兼容旧 `.project-meta.json`）；
5. **全链路安全闭环与后管 UI（Tasks 8~9）**：封堵 Nginx `/wiki/projects/` 静态直出、`/qa/` 直连、`ORCHESTRATOR_REQUIRE_HMAC`、MCP 全工具（含 `ask_repository` fallback 与 `list_repositories`）及 Legacy SSE `r.Context()` 透传漏洞；提供 MCP Token 签发/吊销 API 与后管完整交互界面。

**Tech Stack:** TypeScript/Node.js v22 ESM (`src/retrieval/wiki.ts`, `scripts/federated-retrieval.mjs`, `scripts/qa-daemon.js`), Go (`deploy/unit1-orchestrator`, `deploy/unit2-portal`), Nginx (`deploy/nginx.conf`), MySQL 5.7+/8.0+, `pnpm test`, `go test`.

**关联设计文档:** [`docs/superpowers/specs/2026-12-05-multi-repo-federated-workspace-design.md`](../specs/2026-12-05-multi-repo-federated-workspace-design.md)  
**前置协同:** 推荐先落地 Plan 4 Task 1（`src/claims/brains/code/paths.ts` 将 `/openwiki/knowledge/` 排除出 AI 可写区）以共享引擎级 AI 只读红线。

---

## 文件改造清单

| 路径 | 动作 | 职责 |
|---|---|---|
| `deploy/schema.sql` & `deploy/unit1-orchestrator/internal/db/sqlite.go` | Modify | 增量扩展 `projects` 配置列（`migrate()` 忽略 MySQL 1060 幂等迁移）；新增 `project_custom_docs` 与 `mcp_tokens` 表（联合索引收紧至 `VARCHAR(191)`） |
| `deploy/unit1-orchestrator/internal/db/project_governance.go` & `_test.go` | Create | `project_custom_docs`、`mcp_tokens`、`UpdateProjectDigestHash` 与 `MarkProjectsDigestDirty` DAO |
| `src/retrieval/wiki.ts` & `test/retrieval/wiki.test.ts` | Modify | 为 SQLite FTS5 增加中文 CJK bigram 分词索引与查询分词；通过 `discoverRetrievablePages` 确保 `/openwiki/knowledge/*.md` 保持只读可检索 |
| `deploy/unit1-orchestrator/internal/project/registry_sync.go` & `_test.go` | Create | MySQL → v0.9.0 `wiki-workspaces.json` 严格合规原子同步器（`EvalSymlinks`、`.git`+`.last-update.json`、`len>=2`、80 字符与大小写不敏感去重、纳入项目中心 `<wsDir>`） |
| `deploy/unit1-orchestrator/internal/project/digest_workspace.go` & `_test.go` | Create | `PrepareDigestWorkspace`（`git init`、统一 `<wsDir>/openwiki/`、惰性迁移 `_project_hub/openwiki/knowledge/`、拷 `.md` 与图片资产、跳过 `role=ignore`、写 `INSTRUCTIONS.md`、`.openwikiignore` 不屏蔽 `openwiki/knowledge/`、`DigestHash`） |
| `deploy/unit1-orchestrator/internal/project/knowledge_hub.go` & `_test.go` | Create | 项目静态知识汇入（GitOps + `role=knowledge` + `project_custom_docs` + `architecture_md`）、构建后只读防篡改校验与保鲜巡检 |
| `deploy/unit1-orchestrator/internal/project/workspace.go` | Modify | 适配 `CheckWorkspaceHealth` 支持 `digest` 模式（检查 `members/<alias>/openwiki/` 而非误报 `unlinked`） |
| `deploy/unit1-orchestrator/internal/config/config.go` | Modify | 新增 `ProjectWorkspaceMode`（默认 `"digest"`）、`MCPAuthRequired`（默认 `false`）、`RequireHMAC`（`ORCHESTRATOR_REQUIRE_HMAC`，默认 `false` 灰度开启） |
| `deploy/unit1-orchestrator/internal/api/projects.go` & `router.go` & `auth.go` | Modify | 修复项目输出目录错位；`digest` 跳过 `linker.js`；修复 `handleBatchCompletedProjects` + 单仓 Cron `05:30` `digest_hash` 汇总防抖；项目自定义知识 CRUD / `knowledge-only` 秒级刷新 / 保鲜 API；`RequireHMAC` 开关；启动全量同步注册表 |
| `deploy/unit1-orchestrator/scripts/federated-retrieval.mjs` | Create | 按正确双参数签名调用 `searchWiki(root, req)` / `readWikiSections(root, { ..., sections })`，支持单仓降级检索 |
| `deploy/unit1-orchestrator/internal/project/retrieval.go` & `_test.go` | Create | Go 封装 `FederatedRetriever`（`SearchProject` / `ReadProjectSection`），15s 超时与单仓回退 |
| `deploy/unit1-orchestrator/scripts/qa-daemon.js` & `internal/qa/manager.go` | Modify | `qa-daemon.js` 优先读取 `members-manifest.json`（兼容 `.project-meta.json`）并指引 `members/<alias>/openwiki/` 与 `openwiki/knowledge/`；隔离 QA Home 同步 `wiki-workspaces.json` |
| `deploy/unit1-orchestrator/internal/mcp/auth.go` & `_test.go` & `server.go` | Create/Modify | MCP Token 鉴权 + 全工具域校验（含 `ask_repository` fallback 与 `list_repositories`）+ 修复 `HandleLegacyMessages` 透传调用者 Context + 注册 `search_project_wikis` / `read_project_wiki_section` + Token 管理 API |
| `deploy/nginx.conf` & `deploy/unit2-portal/internal/api/projects.go` & `router.go` | Modify | Nginx `auth_request /portal/internal/project-auth` 封堵 `/wiki/projects/` 与 `/qa/` 旁路；补齐 `PortalProject` 扩展字段；透传项目自定义知识与 MCP Token 管理 API |
| `deploy/unit2-portal/public/admin.html` & `js/admin.js` & `deploy/docker-compose.yml` | Modify | 全局多仓配置、单项目覆盖配置、自定义知识与保鲜标黄 UI、MCP Token 管理 UI 与部署变量 |

---

### Task 1: MySQL 零停机扩展表结构与治理数据层

**Files:**
- Modify: `deploy/schema.sql`
- Modify: `deploy/unit1-orchestrator/internal/db/sqlite.go`
- Create: `deploy/unit1-orchestrator/internal/db/project_governance.go`
- Create: `deploy/unit1-orchestrator/internal/db/project_governance_test.go`

- [ ] **Step 1: 在 `sqlite.go` `migrate()` 幂等追加列与 2 张新表（兼容 MySQL 5.7 索引上限）**

在 `deploy/unit1-orchestrator/internal/db/sqlite.go` 的 `migrate()` 中（与既有 `ALTER TABLE` 列表一致，自动忽略 MySQL `Error 1060: Duplicate column name`），并在 `deploy/schema.sql` 新库建表脚本同步定义：

```sql
-- sqlite.go migrate() 增量幂等迁移（忽略 Error 1060）:
ALTER TABLE projects ADD COLUMN workspace_mode    VARCHAR(32)  NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN visibility        VARCHAR(32)  NOT NULL DEFAULT 'public';
ALTER TABLE projects ADD COLUMN knowledge_git_url VARCHAR(512) NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN knowledge_branch  VARCHAR(128) NOT NULL DEFAULT 'main';
ALTER TABLE projects ADD COLUMN custom_prompt     MEDIUMTEXT   NULL;
ALTER TABLE projects ADD COLUMN last_digest_hash  VARCHAR(64)  NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN digest_dirty      TINYINT(1)   NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS project_custom_docs (
    id                INT AUTO_INCREMENT PRIMARY KEY,
    project_id        VARCHAR(191) NOT NULL,
    doc_path          VARCHAR(191) NOT NULL,               -- e.g. 'billing-rules.md' or 'ops/runbook.md'
    title             VARCHAR(255) NOT NULL DEFAULT '',
    content           MEDIUMTEXT   NOT NULL,
    owner             VARCHAR(128) NOT NULL DEFAULT '',    -- 人工责任人
    reviewed_at       DATETIME     NULL,                   -- 最近人工复核时间
    review_cycle_days INT          NOT NULL DEFAULT 90,    -- 复核周期（天）
    updated_by        VARCHAR(128) NOT NULL DEFAULT '',
    created_at        DATETIME     DEFAULT CURRENT_TIMESTAMP,
    updated_at        DATETIME     DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    UNIQUE KEY uk_project_doc (project_id, doc_path)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS mcp_tokens (
    id                 INT AUTO_INCREMENT PRIMARY KEY,
    token_hash         VARCHAR(64)  NOT NULL UNIQUE,       -- SHA-256 hex of bearer token
    token_prefix       VARCHAR(16)  NOT NULL DEFAULT '',   -- 展示脱敏前缀如 "owm_ab12..."
    name               VARCHAR(128) NOT NULL DEFAULT '',
    user_id            VARCHAR(128) NOT NULL,
    role               VARCHAR(64)  NOT NULL DEFAULT 'viewer', -- 'super_admin' | 'group_leader' | 'viewer'
    authorized_domains TEXT         NOT NULL,              -- 逗号分隔授权业务域，如 "消金,核心"
    revoked_at         DATETIME     NULL,
    expires_at         DATETIME     NULL,
    created_at         DATETIME     DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
```

同时更新 `db.Project` 结构体与 `ListProjects`/`GetProject`/`CreateProject`/`UpdateProject` SQL 字段列表，确保全部 7 个新增列完整读写（注意 `COALESCE(custom_prompt, '')` 防 NULL 扫描报错）。

- [ ] **Step 2: 编写 `project_governance.go` 与纯逻辑/DAO 单测**

在 `project_governance.go` 实现：
- `NormalizeProjectDocPath(raw string) (string, error)`：规范为无前导斜杠的相对 `.md` 路径，禁止 `..` 与控制字符；
- `HashMCPToken(rawToken string) string` 与 `GenerateMCPToken()`（返回 `owm_<32字节随机hex>` 及对应 `token_hash`、`token_prefix`）；
- DAO：`UpsertProjectCustomDoc`、`ListProjectCustomDocs`、`DeleteProjectCustomDoc`、`MarkProjectDocReviewed`、`CreateMCPToken`、`ListMCPTokens`、`RevokeMCPToken`、`LookupMCPTokenByHash`、`UpdateProjectDigestHash`、`MarkProjectsDigestDirtyByRepo`、`ListDirtyProjects`。

- [ ] **Step 3: 运行单测并提交 Task 1**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/db -v`  
Expected: PASS（无本地 MySQL 时纯函数单测 PASS，DB 集成单测按既有规则干净 SKIP）。

```bash
git add deploy/schema.sql deploy/unit1-orchestrator/internal/db
git commit -m "feat(db): add project governance columns, project_custom_docs, and mcp_tokens tables"
```

---

### Task 2: v0.9.0 检索引擎中文 CJK Bigram 分词增强与 `/openwiki/knowledge/` 只读可见

**Files:**
- Modify: `src/claims/brains/code/store.ts`
- Modify: `src/retrieval/wiki.ts`
- Modify: `test/retrieval/wiki.test.ts`

- [ ] **Step 1: 在 `test/retrieval/wiki.test.ts` 追加中文子串检索与 `/openwiki/knowledge/` 检索的失败单测**

```ts
it("matches Chinese substrings via CJK bigram indexing and retrieves knowledge pages", async () => {
  const root = await createLinkedRepo({
    "openwiki/quickstart.md": "---\ntitle: 消金核心系统\n---\n\n# 消金核心系统\n\n## 资金链路\n\n本系统负责资金清算对账链路与日终批处理。\n",
    "openwiki/knowledge/billing-rules.md": "---\ntype: Knowledge\ntitle: 清算差错处理规范\n---\n\n# 清算差错处理规范\n\n## 挂账规则\n\n发生长短款差异时必须触发自动冲正流程。\n",
  });

  const codeRes = await searchWiki(root, { query: "清算对账", limit: 5 });
  expect("results" in codeRes && codeRes.results.some((r) => r.ref[0].startsWith("openwiki/quickstart.md"))).toBe(true);

  const knowRes = await searchWiki(root, { query: "自动冲正", limit: 5 });
  expect("results" in knowRes && knowRes.results.some((r) => r.ref[0].startsWith("openwiki/knowledge/billing-rules.md"))).toBe(true);
});
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki && pnpm test test/retrieval/wiki.test.ts`  
Expected: FAIL，`unicode61` 无法将「资金清算对账链路」切出「清算对账」导致 0 命中。

- [ ] **Step 3: 实现 CJK bigram 分词器与 `discoverRetrievablePages()`**

1. 在 `src/retrieval/wiki.ts` 中扩展 `normalizeSearchText` 与 `queryTerms`：

```ts
const CJK_RUN_PATTERN = /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}]+/gu;

function expandCjkBigrams(text: string): string {
  const tokens: string[] = [];
  for (const match of text.matchAll(CJK_RUN_PATTERN)) {
    const run = match[0];
    const chars = [...run];
    if (chars.length === 1) {
      tokens.push(chars[0]);
      continue;
    }
    for (let i = 0; i < chars.length - 1; i += 1) {
      tokens.push(`${chars[i]}${chars[i + 1]}`);
    }
  }
  return tokens.join(" ");
}

function normalizeSearchText(text: string): string {
  const base = `${text} ${text
    .replace(/([\p{Ll}\d])([\p{Lu}])/gu, "$1 $2")
    .replace(/([\p{Lu}])([\p{Lu}][\p{Ll}])/gu, "$1 $2")
    .replace(/[_./:#-]+/gu, " ")}`;
  const cjk = expandCjkBigrams(text);
  return cjk ? `${base} ${cjk}` : base;
}
```

并在 `queryTerms(query)` 中优先提取 CJK bigrams（如 `"清算对账"` → `["清算", "算对", "对账"]`）与非 CJK 词元，使 FTS5 `MATCH` 与 `coverage` 排序原生命中任意连续中文词组。
2. 在 `src/claims/brains/code/store.ts` 新增 `discoverRetrievablePages()`（扫描 `openwiki/**/*.md`，排除 `.claims/` 与 `index.md`/`log.md`/`instructions.md`，**保留 `/openwiki/knowledge/*.md`**），让 `src/retrieval/wiki.ts` 的 `searchWiki` 改用 `store.discoverRetrievablePages()`，`normalizeRetrievableWikiPage` 放行 `/openwiki/knowledge/*.md`（即使 Plan 4 Task 1 将其排除出 AI 可写区 `isGroundedWikiPage`）。

- [ ] **Step 4: 运行测试并重新构建 `dist/`**

Run: `cd /Users/bigc/openwiki && pnpm test test/retrieval/wiki.test.ts && pnpm run build`  
Expected: PASS，构建成功。

- [ ] **Step 5: 提交 Task 2**

```bash
git add src/claims/brains/code/store.ts src/retrieval/wiki.ts test/retrieval/wiki.test.ts
git commit -m "feat(retrieval): add CJK bigram tokenization for Chinese wiki search and include knowledge pages"
```

---

### Task 3: MySQL → v0.9.0 `wiki-workspaces.json` 严格合规原子同步器

**Files:**
- Create: `deploy/unit1-orchestrator/internal/project/registry_sync.go`
- Create: `deploy/unit1-orchestrator/internal/project/registry_sync_test.go`

- [ ] **Step 1: 编写覆盖全部 4 条 v0.9.0 严格校验红线的失败单测**

创建 `deploy/unit1-orchestrator/internal/project/registry_sync_test.go`：

```go
package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/openwiki/orchestrator/internal/db"
)

func makeValidWikiRepo(t *testing.T, dir string) string {
	t.Helper()
	_ = os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "openwiki"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "openwiki", ".last-update.json"), []byte(`{"status":"complete"}`), 0o644)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestSyncWikiWorkspacesRegistryEnforcesStrictV090Invariants(t *testing.T) {
	homeDir := t.TempDir()
	realA := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "payment-core"))
	realB := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "risk-engine"))
	realIgnored := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "common-util"))
	realHub := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "proj-f2d67620"))

	// Symlinked logical mount path (simulating multi-disk /data/openwiki/repos -> /mnt/vol2)
	symlinkParent := t.TempDir()
	symlinkA := filepath.Join(symlinkParent, "payment-core-link")
	if err := os.Symlink(realA, symlinkA); err != nil {
		t.Fatal(err)
	}

	// Repo without .last-update.json must be excluded
	incompleteDir := filepath.Join(t.TempDir(), "no-metadata")
	_ = os.MkdirAll(filepath.Join(incompleteDir, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(incompleteDir, "openwiki"), 0o755)

	// Single-repo project without hub must NOT emit invalid 1-wiki workspace
	singleOnlyDir := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "solo-repo"))

	inputs := []WorkspaceProjectInput{
		{
			Project: db.Project{ID: "proj-f2d67620", Name: strings.Repeat("消金核心", 25), LocalPath: realHub}, // >80 chars
			Repos: []db.RepoWithAlias{
				{Repo: db.Repo{ID: "bxbank/payment-core", Name: "payment-core", LocalPath: symlinkA}, Role: "core"},
				{Repo: db.Repo{ID: "bxbank/risk-engine", Name: "risk-engine", LocalPath: realB}, Role: "service"},
				{Repo: db.Repo{ID: "bxbank/common-util", Name: "common-util", LocalPath: realIgnored}, Role: "ignore"},
				{Repo: db.Repo{ID: "bxbank/incomplete", Name: "incomplete", LocalPath: incompleteDir}, Role: "service"},
			},
		},
		{
			Project: db.Project{ID: "proj-solo", Name: "Solo Project", LocalPath: filepath.Join(t.TempDir(), "unbuilt-hub")},
			Repos: []db.RepoWithAlias{
				{Repo: db.Repo{ID: "bxbank/solo", Name: "solo", LocalPath: singleOnlyDir}, Role: "core"},
			},
		},
	}

	outPath, err := SyncWikiWorkspacesRegistry(homeDir, inputs)
	if err != nil {
		t.Fatalf("SyncWikiWorkspacesRegistry failed: %v", err)
	}

	raw, _ := os.ReadFile(outPath)
	var reg WikiWorkspaceRegistry
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatalf("unmarshal registry: %v", err)
	}

	if reg.Version != 1 {
		t.Fatalf("expected version=1, got %d", reg.Version)
	}
	// Only proj-f2d67620 qualifies (>=2 wikis: realA + realB + realHub; ignored & incomplete skipped; proj-solo skipped)
	if len(reg.Workspaces) != 1 {
		t.Fatalf("expected 1 valid workspace, got %+v", reg.Workspaces)
	}
	ws := reg.Workspaces[0]
	if len(ws.Wikis) != 3 {
		t.Fatalf("expected 3 wikis (2 ready members + project hub), got %v", ws.Wikis)
	}
	if len([]rune(ws.Name)) > 80 {
		t.Fatalf("workspace display name exceeds 80 chars: %q", ws.Name)
	}
	idPattern := regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)
	for _, w := range reg.Wikis {
		if !idPattern.MatchString(w.ID) {
			t.Fatalf("invalid wiki id: %q", w.ID)
		}
		if w.Root == symlinkA {
			t.Fatalf("expected canonical realpath %q, got symlink %q", realA, w.Root)
		}
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/project -run TestSyncWikiWorkspacesRegistry -v`  
Expected: FAIL，`SyncWikiWorkspacesRegistry` 未定义。

- [ ] **Step 3: 实现 `deploy/unit1-orchestrator/internal/project/registry_sync.go`**

关键实现要点：
1. `canonicalWikiRoot(rawPath string) (string, bool)`：
   - 调用 `filepath.EvalSymlinks(rawPath)` 再 `filepath.Clean`；
   - 校验 `<real>/.git` 存在（文件或目录）**且** `<real>/openwiki/.last-update.json` 是普通文件（与 `src/linking/wiki-workspaces.ts:1432-1446` `isWikiRepository` 100% 一致）。
2. `sanitizeDisplayName(name, fallback string, maxChars int) string`：过滤 `< 0x20` 与 `0x7f` 控制字符、trim 空格、按 UTF-16/rune 截断至 ≤ 80 字符；Workspace 名称判重使用 `strings.ToLower(wsName)`，冲突时截断并拼接 ` (<shortID>)` 确保仍 ≤ 80 字符且大小写不敏感唯一。
3. 遍历每个项目成员仓时跳过 `strings.EqualFold(r.Role, "ignore")`；同时检查项目自身工作区 `p.Project.LocalPath` 是否满足 `canonicalWikiRoot`，满足则以 `proj-hub-<projectID>` 注册进 `memberIDs`（从而使 `search_project_wikis` 同时搜到项目级 `openwiki/knowledge/` 自定义知识）。
4. **严守 `len(memberIDs) >= 2`**：若不足 2 个有效 Wiki，不写入 `workspaces`（避免触发 `isWikiWorkspace` 整文件拒载），且清理不被任何 Workspace 引用的孤立 Wiki。
5. 原子写入 `wiki-workspaces.json.tmp` → `0o600` → `os.Rename`。

- [ ] **Step 4: 运行单测并提交 Task 3**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/project -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/project/registry_sync.go deploy/unit1-orchestrator/internal/project/registry_sync_test.go
git commit -m "feat(project): add strict v0.9.0-compliant wiki-workspaces.json atomic registry syncer"
```

---

### Task 4: 二级摘要工作区 `PrepareDigestWorkspace` 与项目静态知识中心 `knowledge_hub.go`

**Files:**
- Create: `deploy/unit1-orchestrator/internal/project/digest_workspace.go`
- Create: `deploy/unit1-orchestrator/internal/project/digest_workspace_test.go`
- Create: `deploy/unit1-orchestrator/internal/project/knowledge_hub.go`
- Create: `deploy/unit1-orchestrator/internal/project/knowledge_hub_test.go`
- Modify: `deploy/unit1-orchestrator/internal/project/workspace.go`

- [ ] **Step 1: 编写失败单测覆盖去源码软链、统一输出根、图片资产、`INSTRUCTIONS.md`、惰性迁移、保鲜巡检与 `DigestHash`**

在 `digest_workspace_test.go` 与 `knowledge_hub_test.go` 断言：
1. 清理根级旧源码软链、执行 `git init` 生成 `<wsDir>/.git`；
2. 跳过 `role == "ignore"` 仓；仅拷贝有效成员仓的 `openwiki/*.md` 及 `openwiki/knowledge/` 图片资产（`.png/.jpg/.svg/.webp/.pdf`），绝不引入任何源码文件；
3. 惰性将历史 `_project_hub/openwiki/knowledge/*` 迁移至 `<wsDir>/openwiki/knowledge/`（不删旧目录）；
4. 将 `project.CustomPrompt` 与成员角色表写入 `<wsDir>/openwiki/INSTRUCTIONS.md`；`.openwikiignore` 仅含 `.git/` 与 `node_modules/`（**绝不忽略 `openwiki/knowledge/`**）；
5. `MaterializeProjectStaticKnowledge` 将 `architecture_md`、`knowledge_git_url`、`role == "knowledge"` 仓与 `project_custom_docs` 统一落盘至 `<wsDir>/openwiki/knowledge/` 并拦截路径穿越；
6. `EvaluateStaticDocsFreshness` 准确识别 `fresh` / `overdue` / `needs_review_code_changed`；
7. `ComputeWorkspaceDigestHash` 仅在成员仓 `openwiki/*.md` 或项目静态知识变更时变化；
8. `CheckWorkspaceHealth` 在 `digest` 模式下检查 `members/<alias>/openwiki/` 而非把无软链误报成 `unlinked`。

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/project -run "TestPrepareDigestWorkspace|TestEvaluateStaticDocFreshness|TestComputeDigestHash" -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `digest_workspace.go`、`knowledge_hub.go` 并更新 `workspace.go`**

关键实现：
1. `PrepareDigestWorkspace(project, repos, customDocs)`：
   - 确保 `<wsDir>` 存在并初始化 `.git`（如未初始化，执行 `git init`）；
   - 创建 `<wsDir>/openwiki/knowledge/` 与 `<wsDir>/members/`；
   - 移除根级遗留源码软链；
   - 若旧 `_project_hub/openwiki/knowledge/` 存在，按“目标不存在才拷贝”策略惰性迁移至 `<wsDir>/openwiki/knowledge/`；
   - 遍历 `repos`：跳过 `role == "ignore"`；将成员仓 `openwiki/` 下的 `.md` 与 `openwiki/knowledge/` 下的图片资产拷贝至 `members/<alias>/openwiki/`（跳过 `.claims`/`.git` 等隐藏目录）；
   - 调用 `MaterializeProjectStaticKnowledge(wsDir, project, repos, customDocs)`；
   - 写出 `<wsDir>/members-manifest.json`（含 `mode: "digest"`、`members` 列表）；
   - 写出 `<wsDir>/.openwikiignore`（仅 `.git/\nnode_modules/\n`，保证 AI 可读 `openwiki/knowledge/`）；
   - 写出 `<wsDir>/openwiki/INSTRUCTIONS.md`（汇总项目名、描述、成员仓角色目录 `members/<alias>/openwiki/`、指导 AI 读取 `openwiki/knowledge/` 作为权威参考但禁止修改、`project.CustomPrompt` 专属要求）；
   - 计算并返回 `DigestStats{MemberCount, ReadyMembers, CopiedFiles, TotalBytes, DigestHash}`。
2. `VerifyStaticKnowledgeIntegrity(wsDir, beforeChecksums)`：在项目 AI 构建后复核 `<wsDir>/openwiki/knowledge/` 下每个文件哈希未被篡改，若异常立即从内存/DB 恢复并告警（配合 Plan 4 Task 1 引擎排除实现双保险）。
3. `EnsureProjectHubUpdateMetadata(wsDir)`：在 `knowledge-only` 刷新后，若 `<wsDir>/openwiki/.last-update.json` 不存在，写入最小合规元数据（`{"status":"complete"}`），确保该项目中心能立即被 `SyncWikiWorkspacesRegistry` 注册进 `wiki-workspaces.json` 并被 `search_project_wikis` 搜到。

- [ ] **Step 4: 运行单测并提交 Task 4**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/project -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/project
git commit -m "feat(project): implement digest workspace, unified wsDir/openwiki root, static knowledge hub, and freshness checks"
```

---

### Task 5: 改造 `config.go` 与 `api/projects.go`（修复输出目录错位 + 跳过 `linker.js` + 双路径 `digest_hash` 防抖）

**Files:**
- Modify: `deploy/unit1-orchestrator/internal/config/config.go`
- Modify: `deploy/unit1-orchestrator/internal/api/projects.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`
- Modify: `deploy/unit1-orchestrator/main.go`

- [ ] **Step 1: 在 `config.go` 新增 `ProjectWorkspaceMode`（默认 `"digest"`）、`MCPAuthRequired`（默认 `false`）、`RequireHMAC`（`ORCHESTRATOR_REQUIRE_HMAC`，默认 `false`）**

并在 `/api/settings/llm-quota`（或 `/api/settings/project-defaults`）支持热配置 `project_workspace_mode` 与 `project_auto_aggregate`。

- [ ] **Step 2: 改造 `api/projects.go` 修复全部历史与联动缺陷**

1. **统一输出目录与构建模式**：
   - 解析有效模式：`effectiveMode = proj.WorkspaceMode`（空则取全局 `project_workspace_mode`，默认 `"digest"`）；
   - `digest` 模式下调用 `wsMgr.PrepareDigestWorkspace(proj, repos, customDocs)`，**跳过 `linker.js`**（仅 `symlink` 模式保留 `linker.js`），将 **`wikiDir = filepath.Join(wsDir, "openwiki")`** 传入 `builder.BuildRepoWithModeCtx(...)` 与 `builder.DeployVisualizer(wikiDir, staticProjectDir)`，与 `deriveProjectTaskStatus` 彻底对齐；
   - 构建完成后调用 `VerifyStaticKnowledgeIntegrity` 与 `database.UpdateProjectDigestHash(proj.ID, digestStats.DigestHash)`，更新 `builds` 遥测 `build_kind`（`project_digest` / `project_knowledge_only`）。
2. **`digest_hash` 防抖与双路径单多仓联动**：
   - 修复 `handleBatchCompletedProjects`：仅收集 `t.Status == "completed" || t.Status == "success"`（**排除 `skipped`**）的仓库；
   - `BuildProjectWorkspaceWithOptions(projectID, opts{Force, KnowledgeOnly})`：非强制全量模式若 `digestStats.DigestHash == proj.LastDigestHash && IsStaticDirComplete(...)`，直接记录 `skipped`（0 Token）并清除 `digest_dirty`；
   - 补齐单仓 Cron 联动：在 `pipeline.go` 单仓真实更新成功后调用 `MarkProjectsDigestDirtyByRepo(repo.ID)` + 轻量 `SyncAllProjectWorkspacesRegistry()`；Orchestrator 定时任务每日 `05:30`（错开单仓 `01:00~05:00` 错峰窗）扫描 `ListDirtyProjects()`，若 `project_auto_aggregate == true` 则入队按 `digest_hash` 防抖聚合。
3. **新增项目自定义知识与保鲜接口**：
   - `GET/POST/DELETE /api/projects/{id}/custom-docs`（保存/删除后自动触发 `BuildProjectWorkspaceWithOptions(id, {KnowledgeOnly: true})` 秒级刷新静态图谱 + `EnsureProjectHubUpdateMetadata` + `SyncAllProjectWorkspacesRegistry`，0 LLM Token）；
   - `POST /api/projects/{id}/custom-docs/{docId}/review`（更新 `reviewed_at = NOW()`）；
   - `GET /api/projects/{id}/freshness`（返回每篇静态文档的保鲜状态与最近成员仓代码更新时间）。
4. **启动全量同步**：在 `main.go` 启动完成后调用一次 `server.SyncAllProjectWorkspacesRegistry()`，保障存量项目升级后零重跑立即可联邦检索。

- [ ] **Step 3: 运行单测并提交 Task 5**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/config ./internal/api ./internal/project -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/config deploy/unit1-orchestrator/internal/api deploy/unit1-orchestrator/main.go
git commit -m "feat(projects): unify wsDir/openwiki output, add digest_hash debounce, custom docs API, and cron linkage"
```

---

### Task 6: 联邦跨仓检索桥接脚本（正确双参数契约）与 MCP 检索工具

**Files:**
- Create: `deploy/unit1-orchestrator/scripts/federated-retrieval.mjs`
- Create: `deploy/unit1-orchestrator/internal/project/retrieval.go`
- Create: `deploy/unit1-orchestrator/internal/project/retrieval_test.go`
- Modify: `deploy/unit1-orchestrator/internal/mcp/server.go`

- [ ] **Step 1: 创建按 v0.9.0 真实双参数签名调用的 `deploy/unit1-orchestrator/scripts/federated-retrieval.mjs`**

```js
#!/usr/bin/env node
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const distDir = process.env.OPENWIKI_DIST_DIR || path.resolve(__dirname, "../../../dist");
const { searchWiki, readWikiSections } = await import(path.join(distDir, "retrieval", "wiki.js"));

const chunks = [];
for await (const c of process.stdin) chunks.push(c);
const req = JSON.parse(Buffer.concat(chunks).toString("utf8"));

if (req.action === "search") {
  const searchReq = {
    query: req.query,
    limit: req.limit || 8,
    ...(req.workspace ? { workspace: req.workspace } : {}),
  };
  const result = await searchWiki(req.root, searchReq);
  process.stdout.write(JSON.stringify(result));
} else if (req.action === "read") {
  const readReq = {
    page: req.page,
    sections: Array.isArray(req.sections) ? req.sections : [],
    ...(req.wiki ? { wiki: req.wiki } : {}),
    ...(req.includeProvenance ? { includeProvenance: true } : {}),
  };
  const result = await readWikiSections(req.root, readReq);
  process.stdout.write(JSON.stringify(result));
} else {
  throw new Error(`Unsupported action: ${req.action}`);
}
```

- [ ] **Step 2: 编写 `FederatedRetriever` 与单仓降级单测并实现 `retrieval.go`**

1. `retrieval.go` 封装 `SearchProject(ctx, anchorRoot, workspaceID, query, limit)`（当项目仅 1 个有效 Wiki 未入 `wiki-workspaces.json` 时，`workspaceID` 传空串优雅退化为单仓 `searchWiki(anchorRoot, { query, limit })`）与 `ReadProjectSection(ctx, anchorRoot, wikiID, page, sections)`，统一 15s 超时并传入 `OPENWIKI_HOME` / `OPENWIKI_CONFIG_DIR` / `OPENWIKI_DIST_DIR`。
2. 在 `internal/mcp/server.go` 注册 `search_project_wikis`（参数：`project_key`, `query`, `limit`）与 `read_project_wiki_section`（参数：`project_key`, `wiki_id`, `page`, `sections`），通过 `s.database.GetProjectByNameOrID(projectKey)` 解析项目与锚点真实路径（`EvalSymlinks`）。

- [ ] **Step 3: 运行单测并提交 Task 6**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/project ./internal/mcp -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/scripts/federated-retrieval.mjs deploy/unit1-orchestrator/internal/project/retrieval.go deploy/unit1-orchestrator/internal/project/retrieval_test.go deploy/unit1-orchestrator/internal/mcp/server.go
git commit -m "feat(mcp): bridge v0.9.0 searchWiki/readWikiSections with exact signatures and single-repo fallback"
```

---

### Task 7: 项目级 QA (`qa-daemon.js` & `qa/manager.go`) 适配摘要工作区

**Files:**
- Modify: `deploy/unit1-orchestrator/scripts/qa-daemon.js:341-353`
- Modify: `deploy/unit1-orchestrator/internal/qa/manager.go:590-625,820-845`
- Modify: `deploy/unit1-orchestrator/internal/qa/manager_test.go`

- [ ] **Step 1: 改造 `qa-daemon.js` 支持 `members-manifest.json`（兼容 `.project-meta.json`）**

在 `qa-daemon.js:341-353` 优先检测 `path.join(repoDir, 'members-manifest.json')`：
- 若存在且 `mode === 'digest'`，向 `promptPrefix` 注入成员仓摘要路径 `/members/<alias>/openwiki/` 与项目中心权威文档路径 `/openwiki/`、`/openwiki/knowledge/`，明确告知 Agent 优先阅读项目总览与各成员仓 Wiki 文档（零源码扫描，内存稳定 150~200MB）；
- 若不存在，回退读取旧版 `.project-meta.json` 保持 `symlink` 模式 100% 兼容。

- [ ] **Step 2: 在 `prepareWorkerHomeDir("projects", proj.ID)` 同步 `wiki-workspaces.json` 并补全单测**

确保隔离的 `.qa_homes/projects/<projID>` 同步持有最新 `wiki-workspaces.json`，并在 `manager_test.go` 追加断言。

- [ ] **Step 3: 运行单测并提交 Task 7**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/qa -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/scripts/qa-daemon.js deploy/unit1-orchestrator/internal/qa
git commit -m "feat(qa): adapt qa-daemon.js to digest members-manifest.json and sync wiki-workspaces.json"
```

---

### Task 8: 全链路 RBAC / Nginx / MCP 权限堵漏与 MCP Token 生命周期管理

**Files:**
- Create: `deploy/unit1-orchestrator/internal/mcp/auth.go`
- Create: `deploy/unit1-orchestrator/internal/mcp/auth_test.go`
- Modify: `deploy/unit1-orchestrator/internal/mcp/server.go`
- Modify: `deploy/unit1-orchestrator/internal/api/auth.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`
- Modify: `deploy/unit1-orchestrator/internal/api/chat.go`
- Modify: `deploy/unit2-portal/internal/api/projects.go`
- Modify: `deploy/unit2-portal/internal/api/router.go`
- Modify: `deploy/nginx.conf`

- [ ] **Step 1: 编写 MCP 域隔离、全工具覆盖（含 `ask_repository` fallback）与 Legacy SSE Context 透传的失败单测**

在 `internal/mcp/auth_test.go` 断言：
1. `AuthorizeProjectAccess` 对 `public` / `domain` 项目的 `super_admin` / 匹配域 `group_leader` / 跨域 `viewer` 校验正确；
2. `read_project_wiki_section` 拒绝伪造非本项目成员的 `wiki_id`；
3. `ask_repository` fallback 到 `visibility=domain` 项目时拒绝无域权限调用者，`list_repositories` 自动过滤无权查看的 `domain` 项目；
4. `HandleLegacyMessages` 异步 goroutine 保留调用者的 `CallerIdentity`（不再传裸 `context.Background()`）。

- [ ] **Step 2: 实现全链路鉴权与 Token 管理闭环**

1. `internal/mcp/auth.go` & `server.go`：
   - 解析 `Authorization: Bearer <token>`（查 `mcp_tokens` 并校验未过期、未吊销）或 HMAC 头；`MCP_AUTH_REQUIRED=true` 时无有效凭据返回 `401`；
   - 全工具校验：`list_projects`、`list_repositories`、`ask_project`、`ask_repository`（project fallback）、`search_project_wikis`、`read_project_wiki_section`（额外校验 `wiki_id ∈ projectMembers ∪ {projHubID}`）；
   - 修复 `server.go:1129` `HandleLegacyMessages`：将 `WithCallerIdentity(context.Background(), CallerFromContext(r.Context()))` 传入异步 goroutine。
2. **新增 MCP Token 管理 API**：在 Orchestrator `router.go` 与 Portal 注册 `GET/POST/DELETE /api/mcp/tokens`（`super_admin` 可签发任意域，`group_leader` 仅可签发自身授权域内的 `viewer` Token，创建时仅一次性返回明文 Token，库内仅存 SHA-256 Hash）。
3. **封堵 Orchestrator 无头提权与 Nginx 旁路**：
   - `internal/api/auth.go`：当 `s.config.RequireHMAC == true` 时，无 HMAC 头的非 `/api/health` / `/mcp` 外部请求返回 `401`（不再默认提权为 `super_admin`）；
   - `internal/api/chat.go`：项目问答入口校验 `AuthorizeProjectAccess(GetAuthContext(r), proj)`；
   - `unit2-portal/internal/api/router.go` 新增内部鉴权接口 `GET /portal/internal/project-auth`（从 `X-Original-URI` 解析 `/wiki/projects/<id>/...`：`public` 项目直接 200，`domain` 项目校验当前登录 Session 的 `AuthorizedDomains`，不通过返回 403/401）；
   - `deploy/nginx.conf`：为 `location ^~ /wiki/projects/` 配置 `auth_request /portal/internal/project-auth;`，并将 `/qa/` 经由 Portal 代理透传 HMAC 身份头（避免匿名直连 Orchestrator `/qa/`）。

- [ ] **Step 3: 运行双端单测并提交 Task 8**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/mcp ./internal/api -v && cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./...`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/mcp deploy/unit1-orchestrator/internal/api deploy/unit2-portal/internal/api deploy/nginx.conf
git commit -m "feat(security): enforce end-to-end project RBAC across Nginx, Portal, QA, and all MCP tools with token lifecycle"
```

---

### Task 9: Portal 后端全字段透传、后管前端交互与 ECS 端到端全链路验收

**Files:**
- Modify: `deploy/unit2-portal/internal/api/projects.go`
- Modify: `deploy/unit2-portal/public/admin.html`
- Modify: `deploy/unit2-portal/public/js/admin.js`
- Modify: `deploy/docker-compose.yml`

- [ ] **Step 1: 补齐 `unit2-portal/internal/api/projects.go` `PortalProject` 扩展字段与代理路由**

在 `PortalProject` 补齐 `TriCode`、`BusinessDomain`、`ArchitectureMD`、`WorkspaceMode`、`Visibility`、`KnowledgeGitURL`、`KnowledgeBranch`、`CustomPrompt`、`LastDigestHash`、`TaskStatus`、`LatestBuild`（或改为通用 JSON map 透传并追加 `wiki_url`），避免 Portal 反序列化静默丢字段；同步代理 `/api/projects/{id}/custom-docs*`、`/api/projects/{id}/freshness` 与 `/api/mcp/tokens`。

- [ ] **Step 2: 扩展后管前端与 `docker-compose.yml`**

1. **系统设置区**：增加全局默认 `project_workspace_mode`（`digest` / `symlink`）与 `project_auto_aggregate` 开关。
2. **项目编辑弹窗**：增加单项目 `workspace_mode`、`visibility`、`knowledge_git_url`/`knowledge_branch`、`custom_prompt`（同步写入 `INSTRUCTIONS.md`）与成员仓 `role`（`core`/`gateway`/`service`/`knowledge`/`ignore`）。
3. **项目自定义知识与保鲜面板**：在线新增/编辑/上传 `.md`（保存即走 `knowledge-only` 2 秒发布）、展示 `owner`/`reviewed_at` 与保鲜徽标（绿色正常 / 黄色代码变更待复核 / 红色超期）、提供「标记已复核」按钮。
4. **MCP Token 管理面板**：管理员/域组长按域签发、复制一次性 Token 与吊销管理。
5. `deploy/docker-compose.yml` 补充 `PROJECT_WORKSPACE_MODE=digest`、`MCP_AUTH_REQUIRED=false`、`ORCHESTRATOR_REQUIRE_HMAC=false`（含生产开启注释）。

- [ ] **Step 3: ECS 端到端全链路验收清单（以现网项目 `proj-f2d67620` 为例）**

1. **历史兼容 & 严格合规注册表验收**：重启升级零重跑，确认 `~/.openwiki/wiki-workspaces.json` 自动生成、所有 `root` 均为 `realpath` 真实路径、无 `<2` wikis 非法项，且 Node 直接调用 `readWikiWorkspaceRegistry()` 无报错；老静态页继续可访问。
2. **去源码软链 & 输出目录修复验收**：检查 `/data/openwiki/projects/<id>/` 无源码软链、存在 `.git` + `members/<alias>/openwiki/` + `members-manifest.json`；执行 `POST /api/projects/build` 后确认 AI 文档输出到 `<wsDir>/openwiki/` 并完整发布至 `/data/openwiki/static/projects/<id>/api/graph`，Node RSS **≤ 250 MB**。
3. **中文联邦检索 & 自定义知识秒级发布 + 只读保护验收**：后管向项目新增一篇含中文业务术语（如「自动冲正挂账规则」）的自定义 MD，验证 2 秒内走 `knowledge-only` 出现在静态页**且** MCP `search_project_wikis` 用中文子串（如 `"自动冲正"`）在 **< 2 秒** 命中该文档；再触发全量项目聚合，验证该自定义 MD 内容哈希原封不动未被 AI 篡改。
4. **全链路权限堵漏验收**：将测试项目设为 `visibility=domain`（归属域 `消金`），分别用 `消金` 与 `信用卡` 身份验证：① Nginx `/wiki/projects/<id>/`、② `/qa/` 项目问答、③ MCP `search_project_wikis` / `ask_project` / `ask_repository` / `list_repositories` / Legacy SSE，确认跨域全部被拒绝。
5. **保鲜告警与 `digest_hash` 防抖验收**：所有子仓 `skipped` 时批跑不触发项目重跑（0 Token）；仅 1 个子仓真实更新后，`digest_hash` 变更并触发项目轻量聚合。

- [ ] **Step 4: 运行测试并提交 Task 9**

Run: `cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./...`  
Expected: PASS。

```bash
git add deploy/unit2-portal deploy/docker-compose.yml
git commit -m "feat(portal): add multi-repo custom config, custom knowledge freshness UI, and MCP token management"
```
