# Lingma & Qoder Repo Wiki 交互与能力升级实施计划（Plan 5）

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在**完整保留现有经典交互（`index.html` / `admin.html` / 原版图谱 Visualizer）**的前提下，以独立双轨模式提供「✨ 切换至新版知识工作台 / ↩️ 切回旧版经典界面」按钮，补齐对标通义灵码（Lingma）与 Qoder Repo Wiki 的核心交互能力：可视化文档双栏阅读器 + 页面溯源 + Mermaid 工具栏、页内悬浮 Ask AI（含划词追问）、整库 Wiki ZIP 导出、生成前 `.openwikiignore` 范围体检与专题页一键推荐，以及 Portal 首页 `Cmd+K` 全局中文 CJK 内容检索。

**Architecture:** 分为三个可独立交付的阶段：Phase A 聚焦 `src/visualize/` 与 `internal/api/repo_export.go`（零 LLM 消耗提升阅读、追问与导出体验）；Phase B 聚焦 `internal/api/search.go` 与 Portal `index.html`（复用 Plan 3 的 CJK Bigram 联邦检索引擎实现全平台内容直搜）；Phase C 聚焦 `internal/api/repo_scope.go` 与 Portal `admin.html`（对标 `wiki_plan.yaml` 的作用域体检与专题页模板推荐）。

**Tech Stack:** TypeScript (`src/visualize/`, `vitest`, `tsc`), Go 1.24 (`unit1-orchestrator`, `archive/zip`), Vanilla JS / HTML / CSS (`unit2-portal/public/`).

---

### Task 1: Visualizer 元数据扩展（`source` / `owner` / `reviewed_at`）与默认文档阅读模式

**Files:**
- Modify: `src/visualize/graph-types.ts:4-75`
- Modify: `src/visualize/graph.ts`
- Modify: `src/visualize/client-lib.ts`
- Modify: `src/visualize/page.ts:63-95`
- Modify: `src/visualize/client.ts`
- Modify: `src/visualize/styles.css`
- Test: `test/visualize/graph.test.ts` (or create `test/visualize/client-lib.test.ts`)

- [ ] **Step 1: 编写失败单测验证 `WikiMeta` 透传 `source` / `owner` / `reviewed_at` 与 TOC 提取**

在 `test/visualize/client-lib.test.ts` 中编写测试：

```ts
import { describe, expect, test } from "vitest";
import { extractHeadingsToc } from "../../src/visualize/client-lib.js";

describe("visualize client-lib enhancements", () => {
  test("extractHeadingsToc extracts h2 and h3 anchors in document order", () => {
    const md = "# Title\n\n## 资金清算\n\ntext\n\n### 异常冲正\n";
    const toc = extractHeadingsToc(md);
    expect(toc).toEqual([
      { level: 2, text: "资金清算", anchor: "资金清算" },
      { level: 3, text: "异常冲正", anchor: "异常冲正" },
    ]);
  });
});
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts`  
Expected: FAIL，`extractHeadingsToc` 未导出。

- [ ] **Step 3: 扩展 `graph-types.ts`、`graph.ts`、`client-lib.ts` 与阅读器默认文档视图**

1. 在 `src/visualize/graph-types.ts` 的 `WikiMeta` 与 `WikiNode` 增加 `source?: string`、`owner?: string`、`reviewedAt?: string`。
2. 在 `src/visualize/graph.ts` 解析 frontmatter 时保留 `source`、`owner`、`reviewed_at`。
3. 在 `src/visualize/client-lib.ts` 新增 `extractHeadingsToc(markdown: string)`，按 H2/H3 顺序生成 `{ level, text, anchor }`。
4. 在 `src/visualize/page.ts` 与 `src/visualize/client.ts`、`styles.css`：
   - 顶栏增加「📖 文档模式 / 🕸️ 图谱模式」切换按钮（默认进入文档阅读模式：隐藏全屏图谱画布，展开左侧目录树 + 中间正文 + 右侧 TOC）；
   - 正文顶部渲染 `source` 溯源标签（如 `📄 源码: src/clearing/settle.go`）及 `Knowledge 只读` / `owner` 徽标；
   - 为每个渲染后的 `.mermaid` 块右上角挂载轻量工具条（🔍 放大全屏预览、📋 复制 Mermaid 源码）。

- [ ] **Step 4: 运行测试并重建 `dist/`**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts && pnpm run build`  
Expected: PASS，构建成功。

- [ ] **Step 5: 提交 Task 1**

```bash
git add src/visualize test/visualize
git commit -m "feat(visualize): add doc-first reader mode, TOC, provenance badges, and Mermaid toolbar"
```

---

### Task 2: 阅读器内悬浮 Ask AI 助手与划词追问（`Ask This Page`）

**Files:**
- Modify: `src/visualize/page.ts:88-96`
- Modify: `src/visualize/client.ts`
- Modify: `src/visualize/styles.css`
- Test: `test/visualize/client-lib.test.ts`

- [ ] **Step 1: 在 `client-lib.ts` 添加上下文构造纯函数并编写单测**

在 `test/visualize/client-lib.test.ts` 追加测试：

```ts
import { buildPageQuestionPrompt, parseWikiTargetFromPath } from "../../src/visualize/client-lib.js";

test("parseWikiTargetFromPath distinguishes single repo and project hub", () => {
  expect(parseWikiTargetFromPath("/wiki/bxbank/payment-core/index.html")).toEqual({
    kind: "repo",
    id: "bxbank/payment-core",
  });
  expect(parseWikiTargetFromPath("/wiki/projects/proj-f2d67620/index.html")).toEqual({
    kind: "project",
    id: "proj-f2d67620",
  });
});

test("buildPageQuestionPrompt prepends current page and selected snippet", () => {
  const prompt = buildPageQuestionPrompt("architecture/settle.md", "T+1 日终核销", "为什么需要幂等键？");
  expect(prompt).toContain("architecture/settle.md");
  expect(prompt).toContain("T+1 日终核销");
  expect(prompt).toContain("为什么需要幂等键？");
});
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts`  
Expected: FAIL，`parseWikiTargetFromPath` / `buildPageQuestionPrompt` 未定义。

- [ ] **Step 3: 实现悬浮 Ask AI 抽屉与划词追问**

1. 在 `src/visualize/client-lib.ts` 实现 `parseWikiTargetFromPath(pathname: string)` 与 `buildPageQuestionPrompt(page: string, selection: string, question: string)`。
2. 在 `src/visualize/page.ts` 增加悬浮按钮 `💬 问 AI`、划词浮动条 `#selection-ask-bar` 与右侧轻量问答抽屉 `#wiki-ask-drawer`。
3. 在 `src/visualize/client.ts` 绑定 `mouseup` 划词检测与 `fetch('/qa/chat', { method: 'POST', ... })` SSE 流式读取（兼容 `repo_id` 与 `project_id` 两种目标），在静默静态导出且无后端网关时优雅提示“当前为离线静态包”。

- [ ] **Step 4: 运行测试并重建 `dist/`**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts && pnpm run build`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 2**

```bash
git add src/visualize test/visualize
git commit -m "feat(visualize): add in-page Ask AI drawer and selection-to-ask workflow"
```

---

### Task 3: 整库 Wiki ZIP 导出与单页 Markdown 下载（对标 Lingma / Qoder 导出）

**Files:**
- Create: `deploy/unit1-orchestrator/internal/api/repo_export.go`
- Create: `deploy/unit1-orchestrator/internal/api/repo_export_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go:256-265`
- Modify: `src/visualize/client.ts` (顶栏「📥 导出本页 .md」与「📦 导出整库 .zip」按钮)

- [ ] **Step 1: 编写导出打包与 `.claims/` 过滤的失败单测**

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

func TestWriteWikiZipExcludesClaimsAndHiddenFiles(t *testing.T) {
	wikiDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wikiDir, "architecture"), 0o755)
	_ = os.MkdirAll(filepath.Join(wikiDir, ".claims"), 0o755)
	_ = os.MkdirAll(filepath.Join(wikiDir, "knowledge"), 0o755)
	_ = os.WriteFile(filepath.Join(wikiDir, "quickstart.md"), []byte("# Quickstart\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, "architecture", "core.md"), []byte("# Core\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, "knowledge", "sop.md"), []byte("# SOP\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, ".claims", "core.json"), []byte("{}"), 0o644)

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
	if names[".claims/core.json"] {
		t.Fatalf(".claims/ must NOT be included in exported zip")
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run TestWriteWikiZip -v`  
Expected: FAIL，`writeWikiZip` 未定义。

- [ ] **Step 3: 实现 `repo_export.go`、`router.go` 路由与阅读器导出按钮**

1. 在 `deploy/unit1-orchestrator/internal/api/repo_export.go` 实现 `writeWikiZip(w io.Writer, wikiDir string) error`（跳过 `.claims`、隐藏目录与软链）与 `handleRepoExportWiki`（支持 `?repo_id=...` 或 `?project_id=...`，校验项目可见性权限后以 `application/zip` 流式输出）。
2. 在 `router.go` 注册 `/api/repos/export-wiki`（Portal `/api/` 反向代理自动透传 HMAC 身份头）。
3. 在 `src/visualize/client.ts` 提供当前页 `Blob` 下载（`.md`）与整库 `.zip` 下载链接。

- [ ] **Step 4: 运行测试并提交 Task 3**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -v && cd /Users/bigc/openwiki && pnpm run build`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/api src/visualize
git commit -m "feat(export): add clean wiki zip export API and reader markdown download"
```

---

### Task 4: Portal 首页全局内容联邦检索（`Cmd+K`）与文档统计卡片

**Files:**
- Create: `deploy/unit1-orchestrator/internal/api/search.go`
- Create: `deploy/unit1-orchestrator/internal/api/search_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`
- Modify: `deploy/unit2-portal/public/index.html:48-85`
- Modify: `deploy/unit2-portal/public/js/api.js`
- Modify: `deploy/unit2-portal/public/js/main.js`

- [ ] **Step 1: 编写全局检索权限过滤与结果构造的失败单测**

在 `deploy/unit1-orchestrator/internal/api/search_test.go` 验证：
- `filterSearchableProjects(authCtx, projects)` 严格过滤无权访问的 `domain`/`private` 项目；
- `buildWikiDeepLink(targetType, targetID, ref)` 正确生成 `/wiki/<repoID>/#<nodeID>` 或 `/wiki/projects/<projID>/#<nodeID>` 跳转链接。

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run TestSearch -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `/api/search` 与 Portal 首页 `Cmd+K` 检索浮层**

1. 在 `deploy/unit1-orchestrator/internal/api/search.go` 实现 `GET /api/search?q=<query>&limit=12`：
   - 调用 `project.NewFederatedRetriever` 对已授权且就绪的项目/仓库执行 CJK Bigram 检索，合并返回 `title`、`snippet`、`target_type`、`target_id`、`wiki_url`（精确锚点）。
2. 在 `deploy/unit2-portal/public/index.html` 与 `js/api.js`、`js/main.js` 增加 `Cmd+K / Ctrl+K` 全局内容检索弹窗，点击命中的文档章节直接新开 `/wiki/...#锚点`。

- [ ] **Step 4: 运行测试并提交 Task 4**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -v`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/api deploy/unit2-portal/public
git commit -m "feat(search): add RBAC-aware /api/search endpoint and Portal Cmd+K global wiki search"
```

---

### Task 5: 生成前 `.openwikiignore` 范围体检与专题页一键推荐（对标 `wiki_plan.yaml`）

**Files:**
- Create: `deploy/unit1-orchestrator/internal/api/repo_scope.go`
- Create: `deploy/unit1-orchestrator/internal/api/repo_scope_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`
- Modify: `deploy/unit2-portal/public/admin.html:964-1000`
- Modify: `deploy/unit2-portal/public/js/api.js`
- Modify: `deploy/unit2-portal/public/js/admin.js`

- [ ] **Step 1: 编写范围体检（统计纳管文件数、识别超大目录）与专题推荐单测**

在 `deploy/unit1-orchestrator/internal/api/repo_scope_test.go` 断言：
- `InspectRepoScope(repoDir)` 统计 `.openwikiignore` 过滤后的纳管源码文件数，并在超出 `10,000` 文件时返回 `exceeds_recommended_limit: true` 与 Top 大目录建议；
- `RecommendCustomPages(repoDir)` 根据仓库顶层结构（如 `cmd/`、`internal/api/`、`sql/`、`deploy/`）生成建议专题页列表（不含路径穿越）。

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/api -run "TestInspectRepoScope|TestRecommendCustomPages" -v`  
Expected: FAIL。

- [ ] **Step 3: 实现 `repo_scope.go`、路由与自定义 Wiki 抽屉前端集成**

1. 在 `deploy/unit1-orchestrator/internal/api/repo_scope.go` 实现：
   - `GET/PUT /api/repos/scope?repo_id=...`（读取/保存 `.openwikiignore` 并返回文件数体检报告与常用忽略预设）；
   - `POST /api/repos/custom-pages/recommend?repo_id=...`（返回推荐专题页模板清单）。
2. 在 `deploy/unit2-portal/public/admin.html` 的 `#customWikiModal` 增加「🎯 作用域体检 (.openwikiignore)」与「✨ 智能推荐专题页」按钮，勾选后一键保存至 `repo_custom_pages`。

- [ ] **Step 4: 全量回归验证并提交 Task 5**

Run: `cd /Users/bigc/openwiki && pnpm exec vitest run test/visualize/client-lib.test.ts test/retrieval/wiki.test.ts && pnpm run build && cd deploy/unit1-orchestrator && go test ./... && go build ./... && cd ../unit2-portal && go test ./... && go build ./...`  
Expected: PASS。

```bash
git add deploy/unit1-orchestrator/internal/api deploy/unit2-portal/public
git commit -m "feat(scope): add .openwikiignore scope inspector and smart custom page template recommender"
```

