document.addEventListener('DOMContentLoaded', () => {
  localStorage.setItem('openwiki_ui_mode', 'v2');

  const switchClassic = document.getElementById('switchToClassicBtn');
  if (switchClassic) {
    switchClassic.addEventListener('click', () => {
      localStorage.setItem('openwiki_ui_mode', 'classic');
    });
  }

  const searchInput = document.getElementById('wsGlobalSearchInput');
  const searchStatus = document.getElementById('wsSearchStatus');
  const searchResults = document.getElementById('wsSearchResults');
  const cardsGrid = document.getElementById('wsCardsGrid');
  const tabProjects = document.getElementById('wsTabProjects');
  const tabRepos = document.getElementById('wsTabRepos');
  const refreshBtn = document.getElementById('wsRefreshBtn');

  let activeTab = 'projects';
  let cachedProjects = [];
  let cachedRepos = [];
  let searchTimer = null;

  // Cmd+K / Ctrl+K shortcut
  window.addEventListener('keydown', (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      searchInput?.focus();
    }
  });

  async function runGlobalSearch(q) {
    if (!q) {
      if (searchResults) searchResults.innerHTML = '';
      if (searchStatus) searchStatus.textContent = '输入关键词实时联邦检索';
      return;
    }
    if (searchStatus) searchStatus.textContent = '正在联邦检索...';
    try {
      const res = await API.searchGlobalWiki(q, 12);
      const hits = res.results || [];
      if (searchStatus) searchStatus.textContent = `命中 ${hits.length} 条章节${res.cached ? ' (缓存)' : ''}`;
      if (!searchResults) return;
      if (!hits.length) {
        searchResults.innerHTML = '<div style="font-size:0.85rem; color:var(--text-secondary);">未找到匹配的 Wiki 章节。</div>';
        return;
      }
      searchResults.innerHTML = hits.map(h => `
        <a class="ws-hit-card" href="${API.escapeHTML(h.wiki_url)}" target="_blank">
          <div class="ws-hit-title">${API.escapeHTML(h.target_name || h.target_id)}</div>
          <div class="ws-hit-meta">${API.escapeHTML(h.ref || '')}</div>
          <div class="ws-hit-snippet">${API.escapeHTML(h.snippet || '')}</div>
        </a>
      `).join('');
    } catch (err) {
      if (searchStatus) searchStatus.textContent = '检索失败: ' + err.message;
    }
  }

  searchInput?.addEventListener('input', (e) => {
    const q = e.target.value.trim();
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => runGlobalSearch(q), 300);
  });

  function renderCards() {
    if (!cardsGrid) return;
    if (activeTab === 'projects') {
      if (!cachedProjects.length) {
        cardsGrid.innerHTML = '<p style="color:var(--text-secondary);">暂无微服务聚合项目。</p>';
        return;
      }
      cardsGrid.innerHTML = cachedProjects.map(p => {
        const wikiHref = `/wiki/projects/${encodeURIComponent(p.id)}/?ui=v2`;
        const exportHref = API.getWikiExportURL('project', p.id);
        return `<div class="repo-card">
          <div class="repo-card-header">
            <h3>${API.escapeHTML(p.name)}</h3>
            <span class="badge">${API.escapeHTML(p.workspace_mode || 'digest')}</span>
          </div>
          <p class="repo-desc">${API.escapeHTML(p.description || '微服务聚合项目')}</p>
          <div style="font-size:0.8rem; color:var(--text-secondary); margin-bottom:0.75rem;">
            域: ${API.escapeHTML(p.business_domain || '-')} · 可见性: ${API.escapeHTML(p.visibility || 'public')} · Key: <code>${API.escapeHTML(p.query_key || p.id)}</code>
          </div>
          <div style="display:flex; gap:0.4rem; flex-wrap:wrap;">
            <a class="btn btn-primary btn-sm" href="${wikiHref}" target="_blank">📖 阅读 Wiki</a>
            <a class="btn btn-secondary btn-sm" href="${exportHref}">📦 导出 ZIP</a>
          </div>
        </div>`;
      }).join('');
      return;
    }

    if (!cachedRepos.length) {
      cardsGrid.innerHTML = '<p style="color:var(--text-secondary);">暂无代码仓库。</p>';
      return;
    }
    cardsGrid.innerHTML = cachedRepos.map(r => {
      const wikiHref = `/wiki/${r.id}/?ui=v2`;
      const exportHref = API.getWikiExportURL('repo', r.id);
      return `<div class="repo-card">
        <div class="repo-card-header">
          <h3>${API.escapeHTML(r.name || r.id)}</h3>
          <span class="badge">${API.escapeHTML(r.task_status || r.status || 'ready')}</span>
        </div>
        <p class="repo-desc">${API.escapeHTML(r.business_domain || '-')}</p>
        <div style="display:flex; gap:0.4rem; flex-wrap:wrap; margin-top:0.5rem;">
          <a class="btn btn-primary btn-sm" href="${wikiHref}" target="_blank">📖 阅读 Wiki</a>
          <a class="btn btn-secondary btn-sm" href="${exportHref}">📦 导出 ZIP</a>
        </div>
      </div>`;
    }).join('');
  }

  async function loadAll() {
    const [projs, repos] = await Promise.all([
      API.getProjects().catch(() => []),
      API.getRepos().catch(() => [])
    ]);
    cachedProjects = Array.isArray(projs) ? projs : [];
    cachedRepos = Array.isArray(repos) ? repos : [];
    renderCards();
  }

  tabProjects?.addEventListener('click', () => {
    activeTab = 'projects';
    tabProjects.className = 'btn btn-sm btn-primary';
    tabRepos.className = 'btn btn-sm btn-secondary';
    renderCards();
  });
  tabRepos?.addEventListener('click', () => {
    activeTab = 'repos';
    tabRepos.className = 'btn btn-sm btn-primary';
    tabProjects.className = 'btn btn-sm btn-secondary';
    renderCards();
  });
  refreshBtn?.addEventListener('click', loadAll);

  loadAll();
});

