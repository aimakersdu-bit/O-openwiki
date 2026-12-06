// Shared API Client Wrapper for Portal & Orchestrator REST/SSE endpoints
window.API = {
  // Fetch repos list via Portal proxy
  async getRepos() {
    const res = await fetch('/portal/repos');
    if (!res.ok) throw new Error('无法获取仓库列表 (' + res.status + ')');
    return await res.json();
  },

  // Register new repo via Orchestrator API
  async registerRepo(repoData) {
    const res = await fetch('/portal/repos', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(repoData)
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '注册仓库失败');
    }
    return await res.json();
  },

  // Update existing repo configuration
  async updateRepo(repoData) {
    const res = await fetch('/portal/repos', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(repoData)
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '更新仓库失败');
    }
    return await res.json();
  },

  // Delete repo configuration
  async deleteRepo(repoId) {
    const res = await fetch(`/portal/repos?id=${encodeURIComponent(repoId)}`, {
      method: 'DELETE'
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '删除仓库失败');
    }
    return await res.json();
  },

  // Trigger manual build for a repo
  async triggerBuild(repoId) {
    const res = await fetch('/api/build/trigger', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ repo_id: repoId })
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '触发构建失败');
    }
    return await res.json();
  },

  // Fetch build history for a repo (summary by default; pass includeLog=true for log viewer modal)
  async getBuildHistory(repoId, includeLog = false) {
    const extra = includeLog ? '&include_log=1&limit=1' : '';
    const res = await fetch(`/api/build/status?repo_id=${encodeURIComponent(repoId)}${extra}`);
    if (!res.ok) throw new Error('无法获取构建历史 (' + res.status + ')');
    return await res.json();
  },

  // Fetch QA Chat Log History (for Audit Page history.html)
  async getQASessions(id, isProject = false) {
    const param = isProject ? `project_id=${encodeURIComponent(id)}` : `repo_id=${encodeURIComponent(id)}`;
    const res = await fetch(`/portal/sessions?${param}`);
    if (!res.ok) throw new Error('无法获取问答历史 (' + res.status + ')');
    return await res.json();
  },

  // Fetch user QA sessions for a repo or project
  async getUserQASessions(id, isProject = false) {
    const param = isProject ? `project_id=${encodeURIComponent(id)}` : `repo_id=${encodeURIComponent(id)}`;
    const res = await fetch(`/portal/qa/sessions?${param}`);
    if (!res.ok) throw new Error('无法获取历史会话列表 (' + res.status + ')');
    return await res.json();
  },

  // Fetch messages for a specific QA session
  async getQASessionMessages(sessionId) {
    const res = await fetch(`/portal/qa/messages?session_id=${encodeURIComponent(sessionId)}`);
    if (!res.ok) throw new Error('无法获取会话消息历史 (' + res.status + ')');
    return await res.json();
  },

  // Delete a specific QA session
  async deleteQASession(sessionId) {
    const res = await fetch(`/portal/qa/sessions?session_id=${encodeURIComponent(sessionId)}`, {
      method: 'DELETE'
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '删除会话失败');
    }
    return await res.json();
  },

  // Fetch projects list via Portal proxy
  async getProjects() {
    const res = await fetch('/portal/projects');
    if (!res.ok) throw new Error('无法获取项目列表 (' + res.status + ')');
    return await res.json();
  },

  // Create new project
  async createProject(projectData) {
    const res = await fetch('/portal/projects', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(projectData)
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '创建项目失败');
    }
    return await res.json();
  },

  // Update existing project
  async updateProject(projectData) {
    const res = await fetch('/portal/projects', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(projectData)
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '更新项目失败');
    }
    return await res.json();
  },

  // Delete project
  async deleteProject(projectId) {
    const res = await fetch(`/portal/projects?id=${encodeURIComponent(projectId)}`, {
      method: 'DELETE'
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '删除项目失败');
    }
    return await res.json();
  },

  // Trigger project build
  async triggerProjectBuild(projectId) {
    const res = await fetch('/portal/projects/build', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ project_id: projectId })
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '触发项目构建失败');
    }
    return await res.json();
  },


  // Format timestamp into local YYYY-MM-DD HH:mm:ss
  formatDate(dateStr) {
    if (!dateStr) return '-';
    // If dateStr is already formatted as local "YYYY-MM-DD HH:mm:ss", return directly
    if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/.test(dateStr)) {
      return dateStr;
    }
    try {
      const d = new Date(dateStr);
      if (isNaN(d.getTime())) return dateStr;
      return d.getFullYear() + '-' +
        String(d.getMonth() + 1).padStart(2, '0') + '-' +
        String(d.getDate()).padStart(2, '0') + ' ' +
        String(d.getHours()).padStart(2, '0') + ':' +
        String(d.getMinutes()).padStart(2, '0') + ':' +
        String(d.getSeconds()).padStart(2, '0');
    } catch (e) {
      return dateStr;
    }
  },

  // Helper for escaping HTML special characters
  escapeHTML(str) {
    return (str || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  },

  // Helper for rendering Markdown text to HTML
  renderMarkdown(str) {
    if (!str) return '';
    if (typeof window.marked !== 'undefined' && typeof window.marked.parse === 'function') {
      try {
        return window.marked.parse(str);
      } catch (e) {
        console.warn('marked parsing error:', e);
      }
    }
    // Fallback simple renderer
    const escaped = this.escapeHTML(str);
    return escaped
      .replace(/^### (.*$)/gim, '<h3>$1</h3>')
      .replace(/^## (.*$)/gim, '<h2>$1</h2>')
      .replace(/^# (.*$)/gim, '<h1>$1</h1>')
      .replace(/`([^`]+)`/g, '<code>$1</code>')
      .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
      .replace(/\n/g, '<br>');
  },

  // Batch Import Repos
  async batchImportRepos(data) {
    const res = await fetch('/portal/repos/batch-import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data)
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '批量导入失败');
    }
    return await res.json();
  },

  // Update Dynamic Concurrency
  async updateBatchConcurrency(batchId, concurrency) {
    const res = await fetch('/portal/batch/concurrency', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ batch_id: batchId, concurrency: Number(concurrency) })
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '调整并发失败');
    }
    return await res.json();
  },

  // Get Detailed Batch Status & ETA
  async getBatchStatus(batchId) {
    const url = batchId ? `/portal/batch/status?batch_id=${encodeURIComponent(batchId)}` : '/portal/batch/status';
    const res = await fetch(url);
    if (!res.ok) throw new Error('无法获取批跑进度 (' + res.status + ')');
    return await res.json();
  },

  // Batch Control (start / pause / resume / cancel / disable-night-mode / retry-failed)
  async controlBatch(batchId, action, payload = null) {
    const opts = { method: 'POST' };
    if (payload) {
      opts.headers = { 'Content-Type': 'application/json' };
      opts.body = JSON.stringify(payload);
    }
    const res = await fetch(`/portal/batch/${action}?batch_id=${encodeURIComponent(batchId)}`, opts);
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || `操作 ${action} 失败 (${res.status})`);
    }
    return await res.json();
  },

  // Fetch Daily Token Stats
  async getDailyTokens(limit = 14) {
    const res = await fetch(`/portal/telemetry/tokens/daily?limit=${limit}`);
    if (!res.ok) throw new Error('无法获取Token消耗统计 (' + res.status + ')');
    return await res.json();
  },

  // Export Daily Tokens TSV (for Feishu)
  async getTokensExportTSV() {
    const res = await fetch('/portal/telemetry/tokens/export?format=tsv');
    if (!res.ok) throw new Error('获取飞书导出数据失败 (' + res.status + ')');
    return await res.text();
  },

  // Project Symlinks Health & Repair (Task 16)
  async getProjectLinksHealth(projectId) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/links/health`);
    if (!res.ok) throw new Error('获取跨盘软链状态失败 (' + res.status + ')');
    return await res.json();
  },

  async repairProjectLinks(projectId) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/links/repair`, {
      method: 'POST'
    });
    if (!res.ok) throw new Error('修复跨盘软链失败 (' + res.status + ')');
    return await res.json();
  },

  // LLM Quota Settings (Task 17)
  async getLLMQuota() {
    const res = await fetch('/api/settings/llm-quota');
    if (!res.ok) throw new Error('获取LLM配额设置失败 (' + res.status + ')');
    return await res.json();
  },

  async updateLLMQuota(quotaData) {
    const res = await fetch('/api/settings/llm-quota', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(quotaData)
    });
    if (!res.ok) throw new Error('更新LLM配额失败 (' + res.status + ')');
    return await res.json();
  },

  async getGitCredentials() {
    const res = await fetch('/api/settings/git-credentials');
    if (!res.ok) {
      let msg = '获取 Git 认证配置失败 (' + res.status + ')';
      try {
        const body = await res.json();
        if (body && body.error) msg = body.error;
      } catch (_) {}
      throw new Error(msg);
    }
    return await res.json();
  },

  async updateGitCredentials(payload) {
    const res = await fetch('/api/settings/git-credentials', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    const body = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(body.error || '保存 Git 认证配置失败 (' + res.status + ')');
    }
    return body;
  },

  async testGitCredentials(payload) {
    const res = await fetch('/api/settings/git-credentials/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    const body = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(body.error || 'Git 认证测试失败 (' + res.status + ')');
    }
    return body;
  },

  // Storage Pool & Volumes (Task 17)
  async getStorageVolumes() {
    const res = await fetch('/api/storage/volumes');
    if (!res.ok) throw new Error('获取存储卷列表失败 (' + res.status + ')');
    return await res.json();
  },

  async registerStorageVolume(data) {
    const res = await fetch('/api/storage/volumes', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data)
    });
    if (!res.ok) {
      const err = await res.text();
      throw new Error(err || '注册存储卷失败 (' + res.status + ')');
    }
    return await res.json();
  },

  async deleteStorageVolume(id) {
    const res = await fetch(`/api/storage/volumes?id=${encodeURIComponent(id)}`, {
      method: 'DELETE'
    });
    if (!res.ok) {
      const err = await res.text();
      throw new Error(err || '删除存储卷失败 (' + res.status + ')');
    }
    return await res.json();
  },

  async getRebalancePlan() {
    const res = await fetch('/api/storage/rebalance/plan');
    if (!res.ok) throw new Error('生成均衡计划失败 (' + res.status + ')');
    return await res.json();
  },

  async executeMigration(migrationData) {
    const res = await fetch('/api/storage/migrations', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(migrationData)
    });
    if (!res.ok) throw new Error('发起存储迁移失败 (' + res.status + ')');
    return await res.json();
  },

  // User RBAC & Business Domains (Task 17)
  async getUsers() {
    const res = await fetch('/portal/users');
    if (!res.ok) throw new Error('获取用户列表失败 (' + res.status + ')');
    return await res.json();
  },

  async setUserRole(userId, role) {
    const res = await fetch('/portal/users/role', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ user_id: userId, role })
    });
    if (!res.ok) throw new Error('更新用户角色失败 (' + res.status + ')');
    return await res.json();
  },

  async grantDomain(userId, domain) {
    const res = await fetch('/portal/users/grant', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ user_id: userId, business_domain: domain })
    });
    if (!res.ok) throw new Error('授权业务域失败 (' + res.status + ')');
    return await res.json();
  },

  async revokeDomain(userId, domain) {
    const res = await fetch('/portal/users/revoke', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ user_id: userId, business_domain: domain })
    });
    if (!res.ok) throw new Error('收回业务域失败 (' + res.status + ')');
    return await res.json();
  },

  // Business Domain Dictionary (configurable domain list)
  async getDomains() {
    const res = await fetch('/portal/domains');
    if (!res.ok) throw new Error('获取业务域列表失败 (' + res.status + ')');
    return await res.json();
  },

  async createDomain(data) {
    const res = await fetch('/portal/domains', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data)
    });
    if (!res.ok) {
      const e = await res.json().catch(() => ({}));
      throw new Error(e.error || ('创建业务域失败 (' + res.status + ')'));
    }
    return await res.json();
  },

  async updateDomain(data) {
    const res = await fetch('/portal/domains', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data)
    });
    if (!res.ok) throw new Error('更新业务域失败 (' + res.status + ')');
    return await res.json();
  },

  async deleteDomain(id) {
    const res = await fetch(`/portal/domains?id=${encodeURIComponent(id)}`, { method: 'DELETE' });
    if (!res.ok) throw new Error('删除业务域失败 (' + res.status + ')');
    return await res.json();
  },

  async getAuditLogs(limit = 50) {
    const res = await fetch(`/portal/audit?limit=${limit}`);
    if (!res.ok) throw new Error('获取审计日志失败 (' + res.status + ')');
    return await res.json();
  },

  // Dedicated Log Disk Management (Task 17)
  async getLogStats() {
    const res = await fetch('/api/logs/stats');
    if (!res.ok) throw new Error('获取日志盘状态失败 (' + res.status + ')');
    return await res.json();
  },

  async cleanupLogs(cleanupData) {
    const res = await fetch('/api/logs/cleanup', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(cleanupData)
    });
    if (!res.ok) throw new Error('清理日志失败 (' + res.status + ')');
    return await res.json();
  },

  // Per-repo Qoder-style Custom Wiki APIs
  async getRepoInstructions(repoId) {
    const res = await fetch(`/api/repos/instructions?repo_id=${encodeURIComponent(repoId)}`);
    if (!res.ok) throw new Error('获取生成规范失败 (' + res.status + ')');
    return await res.json();
  },

  async saveRepoInstructions(repoId, customInstructions) {
    const res = await fetch(`/api/repos/instructions?repo_id=${encodeURIComponent(repoId)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ custom_instructions: customInstructions })
    });
    if (!res.ok) throw new Error('保存生成规范失败 (' + res.status + ')');
    return await res.json();
  },

  async listRepoCustomPages(repoId) {
    const res = await fetch(`/api/repos/custom-pages?repo_id=${encodeURIComponent(repoId)}`);
    if (!res.ok) throw new Error('获取自定义专题页失败 (' + res.status + ')');
    return await res.json();
  },

  async saveRepoCustomPage(repoId, page) {
    const res = await fetch(`/api/repos/custom-pages?repo_id=${encodeURIComponent(repoId)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(page)
    });
    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || '保存自定义页面失败 (' + res.status + ')');
    }
    return await res.json();
  },

  async deleteRepoCustomPage(repoId, pageId) {
    const res = await fetch(`/api/repos/custom-pages?repo_id=${encodeURIComponent(repoId)}&id=${encodeURIComponent(pageId)}`, {
      method: 'DELETE'
    });
    if (!res.ok) throw new Error('删除自定义页面失败 (' + res.status + ')');
    return await res.json();
  },

  async generateRepoCustomPage(repoId, pageId) {
    const res = await fetch(`/api/repos/custom-pages/generate?repo_id=${encodeURIComponent(repoId)}&id=${encodeURIComponent(pageId)}`, {
      method: 'POST'
    });
    const text = await res.text();
    if (!res.ok) {
      let msg = text;
      try { msg = JSON.parse(text).error || text; } catch {}
      throw new Error(msg || '生成自定义页面失败 (' + res.status + ')');
    }
    try { return JSON.parse(text); } catch { return { status: 'ok' }; }
  },

  async reviewRepoCustomPage(repoId, pageId) {
    const res = await fetch(`/api/repos/custom-pages/review?repo_id=${encodeURIComponent(repoId)}&id=${encodeURIComponent(pageId)}`, {
      method: 'POST'
    });
    if (!res.ok) throw new Error('标记已复核失败 (' + res.status + ')');
    return await res.json();
  },

  // Plan 3: Project Defaults, Custom Docs, Freshness & MCP Tokens
  async getProjectDefaults() {
    const res = await fetch('/api/settings/project-defaults');
    if (!res.ok) throw new Error('获取多仓默认配置失败 (' + res.status + ')');
    return await res.json();
  },

  async updateProjectDefaults(payload) {
    const res = await fetch('/api/settings/project-defaults', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    if (!res.ok) throw new Error('保存多仓默认配置失败 (' + res.status + ')');
    return await res.json();
  },

  async getProjectCustomDocs(projectId) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/custom-docs`);
    if (!res.ok) throw new Error('获取项目静态文档失败 (' + res.status + ')');
    return await res.json();
  },

  async saveProjectCustomDoc(projectId, doc) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/custom-docs`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(doc)
    });
    if (!res.ok) throw new Error(await res.text() || '保存项目静态文档失败 (' + res.status + ')');
    return await res.json();
  },

  async deleteProjectCustomDoc(projectId, docId) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/custom-docs?id=${encodeURIComponent(docId)}`, {
      method: 'DELETE'
    });
    if (!res.ok) throw new Error('删除项目静态文档失败 (' + res.status + ')');
    return await res.json();
  },

  async reviewProjectCustomDoc(projectId, docId) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/custom-docs/${encodeURIComponent(docId)}/review`, {
      method: 'POST'
    });
    if (!res.ok) throw new Error('标记复核失败 (' + res.status + ')');
    return await res.json();
  },

  async getProjectFreshness(projectId) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/freshness`);
    if (!res.ok) throw new Error('获取文档保鲜状态失败 (' + res.status + ')');
    return await res.json();
  },

  async listMCPTokens() {
    const res = await fetch('/api/mcp/tokens');
    if (!res.ok) throw new Error('获取 MCP Token 列表失败 (' + res.status + ')');
    return await res.json();
  },

  async createMCPToken(payload) {
    const res = await fetch('/api/mcp/tokens', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    if (!res.ok) throw new Error(await res.text() || '签发 MCP Token 失败 (' + res.status + ')');
    return await res.json();
  },

  async revokeMCPToken(id) {
    const res = await fetch(`/api/mcp/tokens?id=${encodeURIComponent(id)}`, {
      method: 'DELETE'
    });
    if (!res.ok) throw new Error('吊销 MCP Token 失败 (' + res.status + ')');
    return await res.json();
  },

  // Plan 5: Global CJK Search, Scope Inspector, Recommender & Export
  async searchGlobalWiki(query, limit = 12) {
    const res = await fetch(`/api/search?q=${encodeURIComponent(query)}&limit=${encodeURIComponent(limit)}`);
    if (!res.ok) throw new Error('全局检索失败 (' + res.status + ')');
    return await res.json();
  },

  async getRepoScope(repoId) {
    const res = await fetch(`/api/repos/scope?repo_id=${encodeURIComponent(repoId)}`);
    if (!res.ok) throw new Error('获取仓库范围体检失败 (' + res.status + ')');
    return await res.json();
  },

  async updateRepoScope(repoId, ignoreContent) {
    const res = await fetch(`/api/repos/scope?repo_id=${encodeURIComponent(repoId)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ignore_content: ignoreContent })
    });
    if (!res.ok) throw new Error('保存 .openwikiignore 失败 (' + res.status + ')');
    return await res.json();
  },

  async recommendCustomPages(repoId) {
    const res = await fetch(`/api/repos/custom-pages/recommend?repo_id=${encodeURIComponent(repoId)}`, {
      method: 'POST'
    });
    if (!res.ok) throw new Error('获取专题推荐失败 (' + res.status + ')');
    return await res.json();
  },

  getWikiExportURL(kind, id) {
    return kind === 'project'
      ? `/api/repos/export-wiki?project_id=${encodeURIComponent(id)}`
      : `/api/repos/export-wiki?repo_id=${encodeURIComponent(id)}`;
  },

  async syncProjectKnowledgeGit(projectId, knowledgeGitUrl, knowledgeBranch = 'main') {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/sync-knowledge`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ knowledge_git_url: knowledgeGitUrl, knowledge_branch: knowledgeBranch })
    });
    if (!res.ok) throw new Error(await res.text() || '同步项目知识仓失败 (' + res.status + ')');
    return await res.json();
  },

  async batchSaveProjectCustomDocs(projectId, docs) {
    const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/custom-docs/batch`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ docs })
    });
    if (!res.ok) throw new Error(await res.text() || '批量保存项目静态文档失败 (' + res.status + ')');
    return await res.json();
  },

  async getRepoKnowledgeGit(repoId) {
    const res = await fetch(`/api/repos/knowledge-git?repo_id=${encodeURIComponent(repoId)}`);
    if (!res.ok) throw new Error('获取仓库知识库 Git 配置失败 (' + res.status + ')');
    return await res.json();
  },

  async syncRepoKnowledgeGit(repoId, knowledgeGitUrl, knowledgeBranch = 'main') {
    const res = await fetch(`/api/repos/knowledge-git?repo_id=${encodeURIComponent(repoId)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ knowledge_git_url: knowledgeGitUrl, knowledge_branch: knowledgeBranch })
    });
    if (!res.ok) throw new Error(await res.text() || '同步仓库知识库失败 (' + res.status + ')');
    return await res.json();
  },

  async batchSaveRepoCustomPages(repoId, pages) {
    const res = await fetch(`/api/repos/custom-pages/batch?repo_id=${encodeURIComponent(repoId)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pages })
    });
    if (!res.ok) throw new Error(await res.text() || '批量上传自定义页面失败 (' + res.status + ')');
    return await res.json();
  },

  // Dual-State Knowledge Governance APIs (Task 7)
  _buildQuery(params) {
    const sp = new URLSearchParams();
    Object.entries(params || {}).forEach(([k, v]) => {
      if (v !== undefined && v !== null && String(v).trim() !== '') {
        sp.set(k, String(v).trim());
      }
    });
    const q = sp.toString();
    return q ? `?${q}` : '';
  },

  async _parseError(res, fallbackMsg) {
    if (res.status === 401) {
      setTimeout(() => {
        if (!window.location.pathname.endsWith('/login.html')) {
          window.location.href = '/portal/login.html';
        }
      }, 1200);
      return 'Portal 登录会话已过期 (401)，正在跳转登录页...';
    }
    const text = await res.text().catch(() => '');
    if (text) {
      try {
        const parsed = JSON.parse(text);
        if (parsed && parsed.error) return parsed.error;
      } catch (_) {}
      return text;
    }
    return `${fallbackMsg} (${res.status})`;
  },

  async getKnowledgeReposConfig() {
    const res = await fetch('/api/knowledge/repos-config');
    if (!res.ok) throw new Error(await this._parseError(res, '获取全局知识库配置失败'));
    return await res.json();
  },

  async saveKnowledgeReposConfig(payload) {
    const res = await fetch('/api/knowledge/repos-config', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload || {})
    });
    if (!res.ok) throw new Error(await this._parseError(res, '保存全局知识库配置失败'));
    return await res.json();
  },

  async testKnowledgeRepoConnection(gitUrl) {
    const res = await fetch('/api/knowledge/repos-config/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ git_url: gitUrl })
    });
    if (!res.ok) throw new Error(await this._parseError(res, '测试知识库 Git 连接失败'));
    return await res.json();
  },

  async syncStaticKnowledge() {
    const res = await fetch('/api/knowledge/static/sync', { method: 'POST' });
    if (!res.ok) throw new Error(await this._parseError(res, '同步静态知识库失败'));
    return await res.json();
  },

  async listStaticKnowledgeDocs(params = {}) {
    const res = await fetch(`/api/knowledge/static/docs${this._buildQuery(params)}`);
    if (!res.ok) throw new Error(await this._parseError(res, '获取静态文档列表失败'));
    return await res.json();
  },

  async getStaticKnowledgeDoc(scopeType, scopeId, relPath) {
    let q = '';
    if (scopeId === undefined && relPath === undefined && scopeType) {
      q = this._buildQuery({ id: scopeType });
    } else {
      q = this._buildQuery({ scope_type: scopeType, scope_id: scopeId, rel_path: relPath });
    }
    const res = await fetch(`/api/knowledge/static/doc${q}`);
    if (!res.ok) throw new Error(await this._parseError(res, '获取静态文档详情失败'));
    return await res.json();
  },

  async publishStaticKnowledge(payload) {
    const res = await fetch('/api/knowledge/static/publish', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload || {})
    });
    if (!res.ok) throw new Error(await this._parseError(res, '发布静态知识失败'));
    return await res.json();
  },

  async listStaticChangeRequests(params = {}) {
    const res = await fetch(`/api/knowledge/static/changes${this._buildQuery(params)}`);
    if (!res.ok) throw new Error(await this._parseError(res, '获取审校队列失败'));
    return await res.json();
  },

  async approveStaticChangeRequest(id, comment = '') {
    const res = await fetch(`/api/knowledge/static/changes/${encodeURIComponent(id)}/approve`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ comment })
    });
    if (!res.ok) throw new Error(await this._parseError(res, '批准静态变更失败'));
    return await res.json();
  },

  async rejectStaticChangeRequest(id, comment = '') {
    const res = await fetch(`/api/knowledge/static/changes/${encodeURIComponent(id)}/reject`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ comment })
    });
    if (!res.ok) throw new Error(await this._parseError(res, '驳回静态变更失败'));
    return await res.json();
  },

  async listStaticReviewTasks(params = {}) {
    const res = await fetch(`/api/knowledge/static/reviews${this._buildQuery(params)}`);
    if (!res.ok) throw new Error(await this._parseError(res, '获取保鲜复核任务失败'));
    return await res.json();
  },

  async confirmStaticReviewTask(id) {
    const res = await fetch(`/api/knowledge/static/reviews/${encodeURIComponent(id)}/confirm`, {
      method: 'POST'
    });
    if (!res.ok) throw new Error(await this._parseError(res, '确认保鲜失败'));
    return await res.json();
  },

  async suggestStaticReviewDraft(id) {
    const res = await fetch(`/api/knowledge/static/reviews/${encodeURIComponent(id)}/suggest`, {
      method: 'POST'
    });
    if (!res.ok) throw new Error(await this._parseError(res, '生成修订建议草稿失败'));
    return await res.json();
  },

  async migrateLegacyStaticKnowledge() {
    const res = await fetch('/api/knowledge/static/migrate-legacy', { method: 'POST' });
    if (!res.ok) throw new Error(await this._parseError(res, '迁移历史静态文档失败'));
    return await res.json();
  }
};
