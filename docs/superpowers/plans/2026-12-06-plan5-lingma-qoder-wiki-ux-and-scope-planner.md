# Lingma & Qoder Repo Wiki 交互与能力升级实施计划（Plan 5 · v2 Review 定稿）

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在**100% 物理保留现有经典交互（`index.html` / `dashboard.js` / `admin.html` / `admin.js` / 原版图谱 Visualizer）**的前提下，通过独立新版页面 **`workspace.html`（+ `js/workspace.js`）** 与导航栏/顶栏一键切换按钮（`localStorage.openwiki_ui_mode` + `?ui=classic|v2`），落地对标 Lingma / Qoder Repo Wiki 的沉浸式文档阅读器、真实 `.claims/` 源码溯源、页内 `POST /api/chat` 悬浮追问、整库 `.zip` 导出、防风暴单进程批量 CJK 全局检索，以及带安全护栏的 `.openwikiignore` 范围体检与专题推荐。

**Architecture:** 分为 6 个原子任务：Task 1 补齐 `src/visualize/` 真实 `.claims/` 溯源、`TOC`、文档双栏模式、Mermaid 工具栏并修正 `builder.go` 离线资产优先级；Task 2 在阅读器接入 `POST /api/chat` 划词追问与 `GET /portal/me` 角色感知的定向重生成/复核按钮；Task 3 实现 `GET /api/repos/export-wiki` 干净 ZIP 导出；Task 4 实现单进程批量 `search_multi` 与带缓存的 `GET /api/search`；Task 5 实现带遍历上限的 `.openwikiignore` 范围体检与专题推荐 API；Task 6 落地物理隔离的 `workspace.html`（+ `js/workspace.js`）新版知识工作台及经典版顶栏一键切换按钮。

**Tech Stack:** TypeScript (`src/visualize/`, `vitest`, `tsc`), Go 1.24 (`unit1-orchestrator`, `archive/zip`), Vanilla JS / HTML / CSS (`unit2-portal/public/`).

---

### Task 1: Visualizer 真实 `.claims/` 源码溯源、双态阅读模式与 `builder.go` 资产优先级修正

**Files:**
- Modify: `src/visualize/graph-types.ts:4-75`
- Modify: `src/visualize/graph.ts:80-175`
- Modify: `src/visualize/client-lib.ts`
- Modify: `src/visualize/page.ts:63-95`
- Modify: `src/visualize/client.ts`
- Modify: `src/visualize/styles.css`
- Modify: `deploy/unit1-orchestrator/internal/scheduler/builder.go:834-858`
- Create: `test/visualize/client-lib.test.ts`

- [ ] **Step 1: 编写失败单测覆盖 `.claims/` sidecar `sources` 提取与 `extractHeadingsToc`**

创建 `test/visualize/client-lib.test.ts`：

```ts
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, test } from "vitest";
import { buildGraph } from "../../src/visualize/graph.js";
import { extractHeadingsToc } from "../../src/visualize/client-lib.js";

const tmpDirs: string[] = [];
afterEach(async () => {
  while (tmpDirs.length) {
    await rm(tmpDirs.pop()!, { recursive: true, force: true });
  }
});

describe("visualize v2 enhancements", () => {
  test("extractHeadingsToc extracts H2/H3 anchors in order", () => {
    const md = "# Title\n\n## 资金清算\n\ntext\n\n### 异常冲正\n";
    expect(extractHeadingsToc(md)).toEqual([
      { level: 2, text: "资金清算", anchor: "资金清算" },
      { level: 3, text: "异常冲正", anchor: "异常冲正" },
    ]);
  });

  test("buildGraph extracts deduplicated sources from .claims sidecar and owner from frontmatter", async () => {
    const wikiDir = await mkdtemp(path.join(os.tmpdir(), "ow-vis-"));
    tmpDirs.push(wikiDir);
    await mkdir(path.join(wikiDir, "architecture"), { recursive: true });
    await mkdir(path.join(wikiDir, ".claims", "architecture"), { recursive: true });
    await writeFile(
      path.join(wikiDir, "architecture", "settle.md"),
      "---\ntitle: 资金清算\nowner: fin-ops\nreviewed_at: 2026-12-06\n---\n\n# 资金清算\n",
      "utf8",
    );
    await writeFile(
      path.join(wikiDir, ".claims", "architecture", "settle.json"),
      JSON.stringify({
        claims: [
          { evidence: [{ resource: "src/clearing/settle.go#L10-L40" }, { resource: "src/clearing/settle.go#L50-L70" }] },
          { evidence: [{ resource: "src/reconcile/ledger.go" }] },
        ],
      }),
      "utf8",
    );

    const graph = await buildGraph(wikiDir);
    const node = graph.nodes.find((n) => n.id === "architecture/settle");
    expect(node?.sources).toEqual(["src/clearing/settle.go", "src/reconcile/ledger.go"]);
    expect(node?.owner).toBe("fin-ops");
    expect(node?.reviewedAt).toBe("2026-12-06");
  });
});
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts`  
Expected: FAIL，`extractHeadingsToc` 未导出且 `node.sources` 为 `undefined`。

- [ ] **Step 3: 实现 `.claims/` 提取、文档双栏/图谱双态切换与 `builder.go` 优先级修正**

1. `src/visualize/graph-types.ts`：`WikiMeta` 增加 `owner?: string; reviewedAt?: string; source?: string;`；`WikiNode` 增加 `sources?: string[]; owner?: string; reviewedAt?: string;`。
2. `src/visualize/graph.ts`：`readNode()` 尝试读取 `path.join(wikiRoot, ".claims", id + ".json")`，提取所有 `evidence[].resource`（剥离 `#L...` 行号后缀并去重）合并进 `sources`，同时兼容 frontmatter `source`/`owner`/`reviewed_at`。
3. `src/visualize/client-lib.ts`：新增 `extractHeadingsToc(markdown: string)` 与 `resolveUiEdition(search: string, stored: string | null): "classic" | "v2"`。
4. `src/visualize/page.ts` / `client.ts` / `styles.css`：
   - 顶栏增加 **「✨ 新版阅读 / ↩️ 经典图谱」** 双态按钮（持久化 `localStorage.openwiki_ui_mode` 并支持 `?ui=classic|v2`）；
   - `v2` 模式默认隐藏全屏力导向图、展开三栏（左目录树 + 中正文 + 右 TOC），正文顶部展示 `sources` 溯源标签与 `owner`/`Knowledge 只读` 徽标，Mermaid 块右上角挂载纯原生放大预览模态框与复制源码按钮（零外部 CDN）。
5. `deploy/unit1-orchestrator/internal/scheduler/builder.go`：`resolveVisualizerFile()` 优先查找 `b.OpenwikiDistDir/visualize/<filename>`，再回退 `assetsDir`，防止线上陈旧 `/opt/openwiki/assets/` 静默覆盖新版构建产物。

- [ ] **Step 4: 验证并提交 Task 1**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts && pnpm run build && cd deploy/unit1-orchestrator && go test ./internal/scheduler -v`  
Expected: PASS。

```bash
git add src/visualize test/visualize deploy/unit1-orchestrator/internal/scheduler/builder.go
git commit -m "feat(visualize): add claims provenance, dual classic/v2 reader mode, and fix dist asset priority"
```

---

### Task 2: 阅读器内 `POST /api/chat` 悬浮追问（划词追问）与角色感知页内治理按钮

**Files:**
- Modify: `src/visualize/client-lib.ts`
- Modify: `src/visualize/page.ts`
- Modify: `src/visualize/client.ts`
- Modify: `src/visualize/styles.css`
- Modify: `test/visualize/client-lib.test.ts`

- [ ] **Step 1: 追加 URL 解析、划词 Prompt 构造与 `doc_path → id` 映射单测**

在 `test/visualize/client-lib.test.ts` 追加测试：

```ts
import {
  buildPageQuestionPrompt,
  findCustomPageIdByDocPath,
  parseWikiTargetFromPath,
} from "../../src/visualize/client-lib.js";

test("parseWikiTargetFromPath handles single repo and project hub paths", () => {
  expect(parseWikiTargetFromPath("/wiki/bxbank/payment-core/index.html")).toEqual({
    kind: "repo",
    id: "bxbank/payment-core",
  });
  expect(parseWikiTargetFromPath("/wiki/projects/proj-f2d67620/index.html")).toEqual({
    kind: "project",
    id: "proj-f2d67620",
  });
});

test("buildPageQuestionPrompt includes page path and selected text", () => {
  const prompt = buildPageQuestionPrompt("architecture/settle.md", "T+1 日终核销", "幂等键是什么？");
  expect(prompt).toContain("architecture/settle.md");
  expect(prompt).toContain("T+1 日终核销");
  expect(prompt).toContain("幂等键是什么？");
});

test("findCustomPageIdByDocPath maps node id to DB integer id", () => {
  const pages = [
    { id: 12, doc_path: "workflows/clearing.md", kind: "ai_dynamic" },
    { id: 15, doc_path: "ops/billing-sop.md", kind: "human_static" },
  ];
  expect(findCustomPageIdByDocPath("workflows/clearing", pages)).toEqual(pages[0]);
  expect(findCustomPageIdByDocPath("knowledge/ops/billing-sop", pages)).toEqual(pages[1]);
});
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts`  
Expected: FAIL。

- [ ] **Step 3: 对接真实 `POST /api/chat`、`GET /portal/me` 与自定义页治理接口**

1. 在 `client-lib.ts` 实现 `parseWikiTargetFromPath`、`buildPageQuestionPrompt`、`findCustomPageIdByDocPath`。
2. 在 `client.ts`：
   - 启动时静默调用 `GET /portal/me` 获取 `{ user_id, role }`（401/网络异常时降级 `anonymous` / `viewer`，不阻断阅读）；
   - 右下角悬浮抽屉与划词追问条调用真实 **`POST /api/chat`**（body: `{ repo_id | project_id, user_id, session_id, question }`），复用 `dashboard.js` 同款 SSE 增量渲染；
   - 仅当 `role` 为 `super_admin`/`admin`/`group_leader` 时，按需加载 `GET /api/repos/custom-pages?repo_id=...`（或 `/api/projects/{id}/custom-docs`）并匹配当前页 `id`：匹配到 `ai_dynamic` 页展示「⚡ 定向重生成此页」（调 `POST /api/repos/custom-pages/generate?repo_id=...&id=...`），匹配到 `human_static` 页展示「✅ 标记已复核」（调 `/review`）。

- [ ] **Step 4: 验证并提交 Task 2**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts && pnpm run build`  
Expected: PASS。

```bash
git add src/visualize test/visualize
git commit -m "feat(visualize): wire Ask This Page to POST /api/chat and role-gated scoped regen/review actions"
```

---

### Task 3: 整库 Wiki ZIP 导出与单页 Markdown 下载

**Files:**
- Create: `deploy/unit1-orchestrator/internal/api/repo_export.go`
- Create: `deploy/unit1-orchestrator/internal/api/repo_export_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go:256-265`
- Modify: `src/visualize/client.ts`

- [ ] **Step 1: 编写 ZIP 导出过滤 `.claims/` / 隐藏目录 / 软链的失败单测**

创建 `deploy/unit1-orchestrator/internal/api/repo_export_test.go`：

```go
package api

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteWikiZipExcludesClaimsHiddenAndSymlinks(t *testing.T) {
	wikiDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wikiDir, "architecture"), 0o755)
	_ = os.MkdirAll(filepath.Join(wikiDir, ".claims"), 0o755)
	_ = os.MkdirAll(filepath.Join(wikiDir, "knowledge"), 0o755)
	_ = os.WriteFile(filepath.Join(wikiDir, "quickstart.md"), []byte("# Quickstart\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, "architecture", "core.md"), []byte("# Core\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, "knowledge", "sop.md"), []byte("# SOP\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, ".claims", "core.json"), []byte("{}"), 0o644)
	_ = os.Symlink("/etc/hosts", filepath.Join(wikiDir, "leak.md"))

	var buf bytes.Buffer
	if err := writeWikiZip(&buf, wikiDir); err != nil {
		t.Fatalf("writeWikiZip failed: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	if !names["quickstart.md"] || !names["architecture/core.md"] || !names["knowledge/sop.md"] {
		t.Fatalf("expected markdown files in zip, got %+v", names)
	}
	if names[".claims/core.json"] || names["leak.md"] {
		t.Fatalf("must exclude .claims and symlinks, got %+v", names)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run TestWriteWikiZip -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `repo_export.go`、`router.go` 路由与阅读器导出按钮**

1. `repo_export.go` 实现 `writeWikiZip(w io.Writer, wikiDir string) error`（跳过 `.` 开头隐藏文件/目录、`.claims`、符号链接，仅包含 `.md` 及 `knowledge/` 下图片资产）与 `handleRepoExportWiki`（支持 `?repo_id=` 与 `?project_id=`，项目导出校验 `GetAuthContext(r).AuthorizeProjectRead(proj)`）。
2. `router.go` 注册 `/api/repos/export-wiki`。
3. `src/visualize/client.ts` 顶栏新增「📥 导出 .md」（本地 `Blob`）与「📦 导出 .zip」（直链 `/api/repos/export-wiki?...`）。

- [ ] **Step 4: 验证并提交 Task 3**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -v && cd /Users/bigc/openwiki && pnpm run build`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/api src/visualize
git commit -m "feat(export): add clean wiki zip export endpoint and reader download controls"
```

---

### Task 4: 单进程批量 `search_multi` 与 RBAC 缓存版 `GET /api/search`

**Files:**
- Modify: `deploy/unit1-orchestrator/scripts/federated-retrieval.mjs`
- Modify: `deploy/unit1-orchestrator/internal/project/retrieval.go`
- Create: `deploy/unit1-orchestrator/internal/api/search.go`
- Create: `deploy/unit1-orchestrator/internal/api/search_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`

- [ ] **Step 1: 编写权限过滤、深度链接构造与 30s 缓存命中的失败单测**

创建 `deploy/unit1-orchestrator/internal/api/search_test.go`，覆盖：
- `filterAuthorizedProjects(authCtx, projects)` 过滤掉无权查看的 `domain`/`private` 项目；
- `buildWikiDeepLink("repo", "bxbank/pay", "openwiki/architecture/settle.md#异常")` 生成 `/wiki/bxbank/pay/?ui=v2#page=architecture%2Fsettle`；
- `searchResultCache` 在 30s TTL 内命中缓存、过期后失效。

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run TestSearch -v`  
Expected: FAIL。

- [ ] **Step 3: 扩展 `federated-retrieval.mjs` (`search_multi`) 与实现 `search.go`**

1. `federated-retrieval.mjs` 新增 `req.action === "search_multi"`：接收 `targets: [{ type, id, name, root, workspace? }]` 与 `query`、`limit`，在**单次 Node 进程内**顺序调用 `searchWiki(t.root, ...)` 并合并截断返回 Top-N，彻底避免多仓 N+1 进程风暴。
2. `internal/project/retrieval.go` 新增 `SearchMulti(ctx, targets, query, limit)`（5s 超时）。
3. `internal/api/search.go` 实现 `GET /api/search?q=<query>&limit=12`：按 `AuthContext` 过滤可见项目 + 单仓（最多 40 个最近更新目标），带 `30s` 并发安全缓存（key = `role|domains|query|limit`）。

- [ ] **Step 4: 验证并提交 Task 4**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/project ./internal/api -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/scripts/federated-retrieval.mjs deploy/unit1-orchestrator/internal/project deploy/unit1-orchestrator/internal/api
git commit -m "feat(search): add single-process search_multi bridge and RBAC cached /api/search"
```

---

### Task 5: 带遍历护栏的 `.openwikiignore` 范围体检与专题页一键推荐（对标 `wiki_plan.yaml`）

**Files:**
- Create: `deploy/unit1-orchestrator/internal/api/repo_scope.go`
- Create: `deploy/unit1-orchestrator/internal/api/repo_scope_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`
- Modify: `deploy/unit2-portal/public/admin.html:964-1000`
- Modify: `deploy/unit2-portal/public/js/api.js`
- Modify: `deploy/unit2-portal/public/js/admin.js`

- [ ] **Step 1: 编写范围体检（含 `maxWalk` 截断与软链跳过）及专题推荐的失败单测**

在 `deploy/unit1-orchestrator/internal/api/repo_scope_test.go` 验证：
- `InspectRepoScope(ctx, repoDir, maxWalk)` 正确应用 `.openwikiignore`、跳过 `.git/` 与符号链接、输出 `included_files`、`excluded_files`、`exceeds_recommended_limit`（>10,000）、`truncated` 与 `top_dirs`；
- `RecommendCustomPages(repoDir)` 根据 `internal/api/`、`cmd/`、`deploy/schema.sql` 等目录生成无路径穿越的推荐专题清单。

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run "TestInspectRepoScope|TestRecommendCustomPages" -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `repo_scope.go`、`router.go` 与 `#customWikiModal` 集成**

1. `repo_scope.go` 实现 `GET/PUT /api/repos/scope?repo_id=...`（`maxWalk = 50,000`、`2s` 超时）与 `POST /api/repos/custom-pages/recommend?repo_id=...`（复用 `authorizeRepoAccess` 域鉴权）。
2. 在 `admin.html` `#customWikiModal` 增加第四个 Tab「🎯 范围体检 (.openwikiignore)」及 Tab 2 的「✨ 智能推荐专题页」一键导入按钮（现有三 Tab 100% 保留）。

- [ ] **Step 4: 验证并提交 Task 5**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/api deploy/unit2-portal/public/admin.html deploy/unit2-portal/public/js/api.js deploy/unit2-portal/public/js/admin.js
git commit -m "feat(scope): add bounded .openwikiignore inspector and smart custom page recommender"
```

---

### Task 6: 独立新版知识工作台 `workspace.html` 与经典版一键切换按钮

**Files:**
- Create: `deploy/unit2-portal/public/workspace.html`
- Create: `deploy/unit2-portal/public/js/workspace.js`
- Modify: `deploy/unit2-portal/public/index.html:17-40` (仅顶栏追加「✨ 体验新版知识工作台」按钮)
- Modify: `deploy/unit2-portal/public/admin.html:17-25` (仅顶栏追加「✨ 体验新版知识工作台」按钮)
- Modify: `deploy/unit2-portal/public/js/api.js` (补齐 `searchGlobalWiki`、`getRepoScope`、`updateRepoScope`、`recommendCustomPages`、`getWikiExportURL`)

- [ ] **Step 1: 创建物理隔离的 `workspace.html` 与 `js/workspace.js`**

实现三板块整合工作台（零侵入老版 `dashboard.js` 与 `admin.js`）：
1. 顶栏常驻 **「↩️ 切回经典控制台 (`index.html`)」** 按钮与 **`⌘K` 全局 CJK 检索栏**（`300ms` debounce 调用 `GET /api/search`，点击命中章节直达 `/wiki/.../?ui=v2#page=...`）；
2. 仓库与微服务项目统一卡片区（展示 `tri_code`、`digest` 模式、`visibility`、AI 页 + 人工页计数与快捷打开新版阅读器 / 问答 / Scope 体检）；
3. 内置 **Scope 体检与专题推荐** 快捷抽屉（仅对有管理权限角色展示，复用 Task 5 API）。

- [ ] **Step 2: 在经典版 `index.html` 与 `admin.html` 顶栏添加切换入口**

在 `navbar` 右侧添加 `<a href="workspace.html" id="switchToV2Btn" class="btn btn-primary btn-sm">✨ 新版知识工作台</a>`（点击同时写入 `localStorage.setItem('openwiki_ui_mode', 'v2')`），老版全部 DOM 与功能 100% 保持不变。

- [ ] **Step 3: 全量回归测试与编译验证并提交 Task 6**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts test/retrieval/wiki.test.ts && pnpm run build && cd deploy/unit1-orchestrator && go test ./... && go build ./... && cd ../unit2-portal && go test ./... && go build ./...`  
Expected: PASS。

```bash
git add deploy/unit2-portal/public
git commit -m "feat(portal): add standalone workspace.html v2 knowledge hub with Classic UI toggle"
```
