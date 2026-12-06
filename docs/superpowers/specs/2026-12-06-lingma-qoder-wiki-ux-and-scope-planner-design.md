# Lingma / Qoder 对齐级 Repo Wiki 交互与能力设计规范（Plan 5 · v2 Review 定稿）

**日期**：2026-12-06（v2：已吸收全代码库契约 Review 修正）  
**定位**：在 Plan 1~4 已落地的底座（五级增量漏斗、单仓自定义页、`digest` 二级摘要工作区、CJK Bigram 联邦检索、全链路 RBAC）之上，以**物理隔离的双轨 UI 架构**对标阿里云 **通义灵码（Lingma）Repo Wiki** 与 **Qoder Repo Wiki** 的前端阅读体验、生成前干预与知识中心闭环能力。

---

## 1. 双轨共存与物理隔离原则（零破坏、可随时回退）

- **老交互 100% 物理保留**：
  - 现有 Portal `index.html`（+ `js/dashboard.js`）与 `admin.html`（+ `js/admin.js`）**不做破坏性改造**，仅在顶部导航栏追加一个独立按钮 **「✨ 体验新版知识工作台」** 跳转至独立页面 **`/portal/workspace.html`**（配套独立 `js/workspace.js`），避免向 3,000+ 行的历史脚本里硬塞 `if (v2)` 分支导致回归。
  - 新版工作台 `/portal/workspace.html` 顶部常驻 **「↩️ 切回经典控制台」** 按钮，并通过 `localStorage.openwiki_ui_mode`（`"classic"` | `"v2"`）与 `?ui=classic|v2` URL 参数持久化用户偏好。
- **Visualizer（`/wiki/`）单包双态热切换**：
  - 同一套离线静态资源通过 `localStorage.openwiki_ui_mode` / `?ui=classic|v2` 在 **「原版图谱优先」** 与 **「新版文档双栏 + TOC + Ask AI」** 间无缝切换；
  - 同步修正 `deploy/unit1-orchestrator/internal/scheduler/builder.go` 中 `resolveVisualizerFile()` 的查找顺序，确保新构建的 `dist/visualize/` 不会被陈旧的 `/opt/openwiki/assets/` 静默覆盖，且 100% 离线零外部 CDN 依赖。

---

## 2. 核心能力设计（v2 契约对齐版）

1. **沉浸式阅读器与真实 `.claims/` 源码溯源（Phase A · `src/visualize/`）**：
   - 默认提供 **📖 文档阅读模式**（左：模块树 + 过滤；中：正文 + Mermaid 工具栏；右：TOC + 折叠式 Ask AI），右上角可一键切回 **🕸️ 图谱模式**。
   - **真实源码溯源**：v0.9.0 AI 生成页的 Frontmatter 仅含 `type`/`title`/`description`/`tags`，真实代码引用存于 **`openwiki/.claims/<page>.json` sidecar 的 `evidence[].resource`**。因此 `src/visualize/graph.ts` 的 `readNode()` 必须同时读取 `.claims/<id>.json` 提取去重后的 `sources: string[]`，并兼容人工静态页 frontmatter 中的 `owner` / `reviewed_at`。
   - **角色感知页内治理动作**：阅读器通过 `GET /portal/me` 识别角色，仅对 `super_admin` / `admin` / 同域 `group_leader` 查询 `/api/repos/custom-pages` 或 `/api/projects/{id}/custom-docs` 建立 `doc_path → id (int64)` 映射，按页类型精准展示「⚡ 定向重生成此页」或「✅ 标记已复核」；普通 `viewer` 自动隐藏管理按钮。

2. **页内悬浮 Ask AI 助手与划词追问（Phase A · 对齐真实 `POST /api/chat`）**：
   - 悬浮抽屉与划词浮动条（选中文本 →「💬 让 AI 解释这段」）调用真实后端接口 **`POST /api/chat`**（由 Nginx → Portal `/api/` 反向代理自动注入 HMAC 身份头），携带通过 `GET /portal/me` 获取的 `user_id`（未登录降级 `anonymous`）与自动拼接的当前 `repo_id`/`project_id` + 页面路径 + 划词片段，复用 `dashboard.js` 同款 SSE 解析逻辑。

3. **整库 Wiki ZIP 导出与单页 Markdown 下载（Phase A）**：
   - Orchestrator 新增 `GET /api/repos/export-wiki?repo_id=...`（或 `project_id=...`），基于 Go 标准库 `archive/zip` 流式输出，严格排除 `.claims/`、`.git/`、隐藏目录与软链，并校验项目可见性权限。

4. **Portal 新版知识工作台与批量 CJK 全局检索（Phase B · `workspace.html` + `GET /api/search`）**：
   - 扩展 `scripts/federated-retrieval.mjs` 新增 **`action: "search_multi"`**（**单次 Node 进程**批量检索传入的已授权项目/仓库列表，彻底规避 600 仓 N+1 子进程风暴）；
   - Orchestrator 新增 `GET /api/search?q=...&limit=12`：按 `AuthContext` 严格过滤可见项目与仓库，增加 `5s` 超时与 `30s` 内存缓存；前端 `Cmd+K` 输入框强制 `300ms` debounce。

5. **生成前 `.openwikiignore` 范围体检与专题页推荐（Phase C · 对标 Lingma `wiki_plan.yaml`）**：
   - Orchestrator 新增 `GET/PUT /api/repos/scope?repo_id=...`：`InspectRepoScope` 读写 `.openwikiignore`，带 **`maxWalk = 50,000`、`2s` 超时、跳过 `.git` 与符号链接** 防护，返回纳管文件数、是否超出 `10,000` 推荐上限、`truncated` 标记与 Top-10 大目录；
   - 新增 `POST /api/repos/custom-pages/recommend?repo_id=...`，基于目录结构推荐专题页模板，一键导入 `repo_custom_pages`；同时在经典 `admin.html` `#customWikiModal` 与新版 `workspace.html` 均可访问。

---

## 3. 安全与离线边界
- **CSP 与离线兼容**：`src/visualize/page.ts` 保持 `default-src 'none'` + `connect-src 'self'`，绝不引入任何新外部 CDN，纯原生 CSS/SVG + 本地 `vendor/`。
- **权限一致性**：`/api/chat`、`/api/search`、`/api/repos/export-wiki`、`/api/repos/scope` 全部经 Portal `/api/` 注入 HMAC 并走统一 RBAC 鉴权。
