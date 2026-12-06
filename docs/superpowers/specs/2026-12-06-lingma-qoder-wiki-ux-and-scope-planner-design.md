# Lingma / Qoder 对齐级 Repo Wiki 交互与能力设计规范（Plan 5）

**日期**：2026-12-06  
**定位**：在 Plan 1~4 已完成的底层引擎（五级增量漏斗、单仓自定义页、`digest` 二级摘要工作区、CJK Bigram 联邦检索、全链路 RBAC）之上，对标阿里云 **通义灵码（Lingma）Repo Wiki** 与 **Qoder Repo Wiki** 的前端阅读体验、生成前干预与知识中心闭环能力。

---

## 1. 对标来源与核心设计原则

1. **沉浸式阅读与图谱解耦（对标 Qoder Repo Wiki 知识视图）**：
   - 将 `src/visualize/` 从“图谱优先”升级为**默认文档阅读双栏/三栏模式（左目录树 + 中正文 + 右页面大纲 TOC）**，右上角一键切换**拓扑图谱模式**。
   - **页面级溯源与新鲜度徽标**：`WikiMeta` / `WikiNode` 透传 `source`、`owner`、`reviewed_at`，在阅读页顶部展示关联源码列表与保护状态（`Knowledge 只读` / `AI Grounded`）。
   - **Mermaid 工具栏**：支持一键缩放、全屏弹层与复制 Mermaid 源码。
2. **看文档即问 AI（对标 Qoder Ask / Quest 联动）**：
   - 在 `/wiki/` 页面内嵌轻量悬浮 **Ask This Page** 抽屉，自动注入当前仓库/项目 ID 与正在阅读的页面路径及章节；
   - 支持**划词追问**（选中文本弹出「💬 问 AI」浮动按钮），通过同源 `/qa/chat`（经 Portal HMAC 代理）流式回答，无需切回 Portal 首页。
3. **一键导出与 Git 同源共享（对标 Lingma `.lingma/repowiki` / Qoder 导出）**：
   - 支持单页 `.md` 浏览器本地导出与整库 `.zip` 下载（Orchestrator 新增 `GET /api/repos/{id}/export-wiki`，自动剔除 `.claims/` 内部状态与临时文件）。
4. **生成前范围体检与模板规划（对标 Lingma `wiki_plan.yaml`）**：
   - Orchestrator 新增 `GET/PUT /api/repos/scope`（读写仓库级 `.openwikiignore` 并统计纳管文件数与忽略命中数，超过 `10,000` 文件时前端给出显式瘦身提醒）。
   - 新增 `POST /api/repos/custom-pages/recommend`，扫描仓库顶层目录/语言特征，返回推荐专题页模板（`workflows/core-flow.md`、`api/endpoints.md`、`data/schema.md` 等）供管理员一键批量导入 `repo_custom_pages`。
5. **Portal 统一“知识中心”与跨仓全文直搜（`Cmd+K`）**：
   - Orchestrator 新增 `GET /api/search?q=...&scope=all|repo|project`（复用 `project.FederatedRetriever` + CJK Bigram 引擎，并按当前用户 `AuthorizedDomains` / `visibility` 过滤结果）；
   - Portal `index.html` 顶部新增 `Cmd+K` 全局内容检索框与卡片文档计数/待复核徽标。

---

## 2. 双轨共存与一键切换原则（不破坏现有交互）

- **老交互 100% 保留**：现有 Portal `index.html`（独立仓库/微服务项目卡片 + 侧滑问答抽屉）、`admin.html`（批跑调度、配额、自定义 Wiki 三 Tab、MCP Token 管理）及 `/wiki/` 原版图谱优先 Visualizer 全部完整保留，默认可继续使用。
- **独立新版交互 + 一键切换按钮**：
  - 在 Portal 顶栏与 Visualizer 顶栏统一提供 **「✨ 体验新版知识工作台 / ↩️ 切回旧版经典界面」** 切换按钮；
  - 切换状态持久化至 `localStorage.openwiki_ui_mode`（`"classic"` | `"v2"`）并支持 `?ui=classic|v2` URL 参数覆盖，零停机灰度、随时可回退。

---

## 3. 安全与架构边界

- **CSP 兼容**：`src/visualize/page.ts` 保持 `default-src 'none'` + `connect-src 'self'`；所有阅读器内 `Ask AI` 请求走同源 `/qa/chat`（由 Nginx → Portal 注入 HMAC 身份头），严禁直连 `:3009`。
- **导出沙箱**：`export-wiki` 仅打包 `openwiki/**/*.md` 与 `openwiki/knowledge/` 图片资产，严格排除 `.claims/`、`.git/` 与 `..` 路径穿越。
- **权限一致性**：`/api/search` 严格复用 `AuthContext.AuthorizeProjectRead` 与域权限过滤，禁止跨业务域泄漏 `domain`/`private` 项目检索片段。

