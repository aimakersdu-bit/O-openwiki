document.addEventListener('DOMContentLoaded', () => {
  localStorage.setItem('openwiki_ui_mode', 'v2');
  if (window.mermaid) {
    mermaid.initialize({ startOnLoad: false, theme: 'dark' });
  }
  if (window.marked) {
    marked.setOptions({ breaks: false, gfm: true });
  }

  let portalUser = { user_id: 'anonymous', role: 'viewer' };
  let allProjects = [];
  let allRepos = [];
  let currentTarget = null; // { kind: 'repo'|'project', id, name }
  let currentGraph = null;
  let currentNode = null;
  let currentCustomPages = [];
  let hubMode = 'projects';
  let graphInstance = null;
  let searchTimer = null;
  let pendingSelection = '';
  const sessionId = `ws-ask-${Date.now()}`;

  const toastEl = document.getElementById('wsToast');
  function showToast(msg) {
    if (!toastEl) return;
    toastEl.textContent = msg;
    toastEl.classList.remove('ws-hidden');
    clearTimeout(toastEl._t);
    toastEl._t = setTimeout(() => toastEl.classList.add('ws-hidden'), 2500);
  }

  document.getElementById('switchToClassicBtn')?.addEventListener('click', () => {
    localStorage.setItem('openwiki_ui_mode', 'classic');
  });

  // Tab switching
  function switchTab(tabName) {
    document.querySelectorAll('.ws-tab-btn').forEach(b => {
      b.classList.toggle('active', b.getAttribute('data-ws-tab') === tabName);
    });
    ['reader', 'hub', 'planner'].forEach(name => {
      document.getElementById(`ws-panel-${name}`)?.classList.toggle('ws-hidden', name !== tabName);
    });
    if (tabName === 'planner') {
      const sel = document.getElementById('wsPlannerRepoSelect');
      if (sel?.value) loadPlannerRepo(sel.value);
    }
  }
  document.querySelectorAll('.ws-tab-btn').forEach(b => {
    b.addEventListener('click', () => switchTab(b.getAttribute('data-ws-tab')));
  });

  // Cmd+K shortcut -> jump to Hub Search
  window.addEventListener('keydown', (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      switchTab('hub');
      document.getElementById('wsGlobalSearchInput')?.focus();
    }
  });

  // Modal close
  const modal = document.getElementById('wsModal');
  document.getElementById('wsModalClose')?.addEventListener('click', () => modal?.classList.add('ws-hidden'));
  modal?.addEventListener('click', (e) => { if (e.target === modal) modal.classList.add('ws-hidden'); });

  // Reader Mode Toggle (Doc vs Graph)
  function setReaderView(mode) {
    const isDoc = mode === 'doc';
    document.getElementById('wsDocWrap')?.classList.toggle('ws-hidden', !isDoc);
    document.getElementById('wsGraphWrap')?.classList.toggle('ws-hidden', isDoc);
    document.getElementById('wsModeDocBtn')?.classList.toggle('ws-btn-primary', isDoc);
    document.getElementById('wsModeGraphBtn')?.classList.toggle('ws-btn-primary', !isDoc);
    if (!isDoc) renderForceGraph();
  }
  document.getElementById('wsModeDocBtn')?.addEventListener('click', () => setReaderView('doc'));
  document.getElementById('wsModeGraphBtn')?.addEventListener('click', () => setReaderView('graph'));
  document.getElementById('wsToggleRightBtn')?.addEventListener('click', () => {
    document.getElementById('wsRightRail')?.classList.toggle('ws-hidden');
  });

  function graphBaseURL(target) {
    return target.kind === 'project'
      ? `/wiki/projects/${encodeURIComponent(target.id)}`
      : `/wiki/${target.id}`;
  }

  function stripFrontmatter(body) {
    if (!body || !body.startsWith('---')) return body || '';
    const end = body.indexOf('\n---', 3);
    return end === -1 ? body : body.slice(body.indexOf('\n', end + 1) + 1);
  }

  async function loadTargetGraph(target, preferredPageId = '') {
    currentTarget = target;
    const base = graphBaseURL(target);
    const treeEl = document.getElementById('wsTreeList');
    if (treeEl) treeEl.innerHTML = '<div style="font-size:12px; color:var(--ws-muted);">加载目录中...</div>';

    // Load custom pages if admin
    currentCustomPages = [];
    const isAdmin = ['super_admin', 'admin', 'group_leader'].includes(portalUser.role);
    if (isAdmin && target.kind === 'repo') {
      try { currentCustomPages = await API.listRepoCustomPages(target.id); } catch (_) {}
    } else if (isAdmin && target.kind === 'project') {
      try {
        const res = await API.getProjectCustomDocs(target.id);
        currentCustomPages = (res.docs || []).map(d => ({ ...d, kind: 'human_static' }));
      } catch (_) {}
    }

    try {
      const resp = await fetch(`${base}/api/graph`, { credentials: 'same-origin' });
      if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
      currentGraph = await resp.json();
      renderPageTree('');
      const nodes = currentGraph.nodes || [];
      const pick = (preferredPageId && nodes.find(n => n.id === preferredPageId))
        || nodes.find(n => n.id === 'quickstart')
        || nodes[0];
      if (pick) selectNode(pick.id);
    } catch (err) {
      currentGraph = null;
      if (treeEl) treeEl.innerHTML = `<div style="font-size:12px; color:var(--ws-warning);">该目标尚未生成静态 Wiki (${API.escapeHTML(err.message)})</div>`;
      document.getElementById('wsDocTitle').textContent = target.name || target.id;
      document.getElementById('wsDocBody').innerHTML = '<p style="color:var(--ws-muted);">当前仓库或项目尚未完成 Wiki 构建，请在控制台触发构建后再试。</p>';
    }
  }

  function renderPageTree(filter) {
    const treeEl = document.getElementById('wsTreeList');
    if (!treeEl || !currentGraph) return;
    const f = filter.toLowerCase();
    const nodes = (currentGraph.nodes || []).filter(n =>
      !f || (n.title || '').toLowerCase().includes(f) || n.id.toLowerCase().includes(f)
    );
    const groups = new Map();
    nodes.forEach(n => {
      const parts = n.id.split('/');
      const grp = parts.length > 1 ? parts[0] : '概览';
      if (!groups.has(grp)) groups.set(grp, []);
      groups.get(grp).push(n);
    });
    let html = '';
    groups.forEach((items, grp) => {
      html += `<div class="ws-tree-group">${API.escapeHTML(grp)}</div>`;
      items.forEach(n => {
        const active = currentNode && currentNode.id === n.id ? 'active' : '';
        html += `<button class="ws-tree-item ${active}" data-node-id="${API.escapeHTML(n.id)}" title="${API.escapeHTML(n.id)}">${API.escapeHTML(n.title || n.id)}</button>`;
      });
    });
    treeEl.innerHTML = html || '<div style="font-size:12px; color:var(--ws-muted);">无匹配页面</div>';
    treeEl.querySelectorAll('.ws-tree-item').forEach(btn => {
      btn.addEventListener('click', () => selectNode(btn.getAttribute('data-node-id')));
    });
  }
  document.getElementById('wsTreeFilter')?.addEventListener('input', (e) => renderPageTree(e.target.value.trim()));

  function selectNode(nodeId) {
    if (!currentGraph) return;
    const node = (currentGraph.nodes || []).find(n => n.id === nodeId);
    if (!node) return;
    currentNode = node;
    setReaderView('doc');
    renderPageTree(document.getElementById('wsTreeFilter')?.value.trim() || '');

    document.getElementById('wsPageBreadcrumb').textContent = `${node.id}.md`;
    document.getElementById('wsAskCtxTag').textContent = node.id.split('/').pop() || node.id;
    document.getElementById('wsDocType').textContent = node.type || 'Reference';
    document.getElementById('wsDocTitle').textContent = node.title || node.id;

    // Provenance pills (.claims sources + owner/reviewedAt)
    const pills = [];
    if (node.id.startsWith('knowledge/')) pills.push('<span class="ws-pill ws-pill-static">🛡️ 人工静态 (AI 只读)</span>');
    if (node.owner) pills.push(`<span class="ws-pill">👤 ${API.escapeHTML(node.owner)}</span>`);
    if (node.reviewedAt) pills.push(`<span class="ws-pill">✅ 复核: ${API.escapeHTML(node.reviewedAt)}</span>`);
    (node.sources || []).slice(0, 6).forEach(s => pills.push(`<span class="ws-pill">📄 ${API.escapeHTML(s)}</span>`));
    if ((node.sources || []).length > 6) pills.push(`<span class="ws-pill">+${node.sources.length - 6} 源码</span>`);
    document.getElementById('wsProvBar').innerHTML = pills.join('');

    // Render Markdown
    const rawMd = stripFrontmatter(node.body || '');
    const parsedHtml = window.marked ? marked.parse(rawMd) : rawMd;
    const safeHtml = window.DOMPurify ? DOMPurify.sanitize(parsedHtml) : parsedHtml;
    const bodyEl = document.getElementById('wsDocBody');
    bodyEl.innerHTML = safeHtml;
    document.getElementById('wsCenterPane').scrollTop = 0;

    // Rewrite relative .md links inside doc
    const dir = node.id.includes('/') ? node.id.slice(0, node.id.lastIndexOf('/')) : '';
    bodyEl.querySelectorAll('a[href]').forEach(a => {
      const href = a.getAttribute('href') || '';
      if (!href || href.startsWith('http') || href.startsWith('#')) return;
      if (href.endsWith('.md')) {
        const clean = href.replace(/^\.\//, '').replace(/\.md$/, '');
        const candidate = dir && !href.startsWith('/') ? `${dir}/${clean}` : clean.replace(/^\//, '');
        if ((currentGraph.nodes || []).some(n => n.id === candidate)) {
          a.addEventListener('click', (e) => { e.preventDefault(); selectNode(candidate); });
        }
      }
    });

    // Render TOC
    const tocList = document.getElementById('wsTocList');
    const headings = Array.from(bodyEl.querySelectorAll('h2, h3'));
    headings.forEach(h => { if (!h.id) h.id = (h.textContent || '').trim(); });
    tocList.innerHTML = headings.length
      ? headings.map(h => `<li style="padding-left:${h.tagName === 'H3' ? '10px' : '0'}"><a href="#${encodeURIComponent(h.id)}">${API.escapeHTML(h.textContent || '')}</a></li>`).join('')
      : '<li style="font-size:12px; color:var(--ws-muted);">暂无子标题</li>';
    tocList.querySelectorAll('a').forEach((a, idx) => {
      a.addEventListener('click', (e) => { e.preventDefault(); headings[idx]?.scrollIntoView({ behavior: 'smooth' }); });
    });

    // Upgrade Mermaid blocks with Zoom + Copy toolbar
    const mermaidPres = [];
    bodyEl.querySelectorAll('code.language-mermaid').forEach(code => {
      const src = code.textContent || '';
      const card = document.createElement('div');
      card.className = 'ws-mermaid-card';
      const bar = document.createElement('div');
      bar.className = 'ws-mermaid-bar';
      const zoomBtn = document.createElement('button');
      zoomBtn.className = 'ws-btn ws-btn-sm';
      zoomBtn.textContent = '🔍 放大';
      const copyBtn = document.createElement('button');
      copyBtn.className = 'ws-btn ws-btn-sm';
      copyBtn.textContent = '📋 复制源码';
      copyBtn.addEventListener('click', () => {
        navigator.clipboard?.writeText(src);
        showToast('已复制 Mermaid 源码');
      });
      const pre = document.createElement('pre');
      pre.className = 'mermaid';
      pre.textContent = src;
      zoomBtn.addEventListener('click', () => {
        document.getElementById('wsModalTitle').textContent = 'Mermaid 图表放大预览';
        document.getElementById('wsModalBody').innerHTML = pre.innerHTML || `<pre>${API.escapeHTML(src)}</pre>`;
        modal?.classList.remove('ws-hidden');
      });
      bar.append(zoomBtn, copyBtn);
      card.append(bar, pre);
      code.closest('pre')?.replaceWith(card);
      mermaidPres.push(pre);
    });
    if (mermaidPres.length && window.mermaid) {
      try { mermaid.run({ nodes: mermaidPres }); } catch (_) {}
    }

    syncGovernanceButtons(node.id);
  }

  function syncGovernanceButtons(nodeId) {
    const regenBtn = document.getElementById('wsRegenScopedBtn');
    const reviewBtn = document.getElementById('wsReviewDocBtn');
    if (!regenBtn || !reviewBtn) return;
    const isAdmin = ['super_admin', 'admin', 'group_leader'].includes(portalUser.role);
    if (!isAdmin || !currentTarget) {
      regenBtn.classList.add('ws-hidden');
      reviewBtn.classList.add('ws-hidden');
      return;
    }
    const clean = nodeId.replace(/^knowledge\//, '');
    const match = currentCustomPages.find(p => {
      const dp = (p.doc_path || '').replace(/\.md$/i, '');
      return dp === nodeId || dp === clean;
    });
    if (!match) {
      regenBtn.classList.add('ws-hidden');
      reviewBtn.classList.add('ws-hidden');
      return;
    }
    const isHuman = match.kind === 'human_static' || nodeId.startsWith('knowledge/');
    reviewBtn.classList.toggle('ws-hidden', !isHuman);
    regenBtn.classList.toggle('ws-hidden', isHuman || currentTarget.kind !== 'repo');
    reviewBtn.dataset.pageId = String(match.id);
    regenBtn.dataset.pageId = String(match.id);
  }

  function renderForceGraph() {
    const wrap = document.getElementById('wsGraphWrap');
    if (!wrap || !currentGraph || !window.ForceGraph) return;
    wrap.innerHTML = '';
    const nodes = (currentGraph.nodes || []).map(n => ({ id: n.id, title: n.title || n.id, type: n.type }));
    const links = (currentGraph.edges || []).map(e => ({ source: e.source, target: e.target }));
    graphInstance = ForceGraph()(wrap)
      .width(wrap.clientWidth || 720)
      .height(wrap.clientHeight || 520)
      .graphData({ nodes, links })
      .nodeLabel(n => `${n.title} (${n.id})`)
      .nodeAutoColorBy('type')
      .linkColor(() => 'rgba(148,163,184,0.35)')
      .onNodeClick(n => selectNode(n.id));
  }

  // Export .md & .zip
  document.getElementById('wsExportMdBtn')?.addEventListener('click', () => {
    if (!currentNode) return showToast('请先选择一篇文档');
    const blob = new Blob([currentNode.body || ''], { type: 'text/markdown;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `${currentNode.id.split('/').pop() || 'doc'}.md`;
    a.click();
    URL.revokeObjectURL(url);
    showToast(`已导出 ${a.download}`);
  });
  document.getElementById('wsExportZipBtn')?.addEventListener('click', () => {
    if (!currentTarget) return;
    window.location.href = API.getWikiExportURL(currentTarget.kind, currentTarget.id);
  });

  // Governance actions
  document.getElementById('wsRegenScopedBtn')?.addEventListener('click', async (e) => {
    const pid = e.currentTarget.dataset.pageId;
    if (!pid || !currentTarget) return;
    try {
      await API.generateRepoCustomPage(currentTarget.id, pid);
      showToast('⚡ 已触发 Scoped Update 定向重生成');
    } catch (err) { showToast(err.message); }
  });
  document.getElementById('wsReviewDocBtn')?.addEventListener('click', async (e) => {
    const pid = e.currentTarget.dataset.pageId;
    if (!pid || !currentTarget) return;
    try {
      if (currentTarget.kind === 'repo') await API.reviewRepoCustomPage(currentTarget.id, pid);
      else await API.reviewProjectCustomDoc(currentTarget.id, pid);
      showToast('✅ 已标记为已复核');
    } catch (err) { showToast(err.message); }
  });

  // Ask This Page (POST /api/chat SSE) + Selection-to-Ask
  async function sendAskQuestion(rawQ, snippet = '') {
    if (!currentTarget) return showToast('请先选择仓库或项目');
    document.getElementById('wsRightRail')?.classList.remove('ws-hidden');
    const msgs = document.getElementById('wsAskMsgs');
    const pagePath = currentNode ? `${currentNode.id}.md` : 'quickstart.md';
    const fullQuestion = snippet
      ? `[当前阅读页面: ${pagePath} | 选中片段: "${snippet.slice(0, 400)}"]\n${rawQ}`
      : `[当前阅读页面: ${pagePath}]\n${rawQ}`;

    const uDiv = document.createElement('div');
    uDiv.className = 'ws-msg ws-msg-user';
    uDiv.textContent = snippet ? `[引用片段] ${rawQ}` : rawQ;
    msgs.appendChild(uDiv);

    const bDiv = document.createElement('div');
    bDiv.className = 'ws-msg ws-msg-bot';
    bDiv.textContent = '正在思考...';
    msgs.appendChild(bDiv);
    msgs.scrollTop = msgs.scrollHeight;

    try {
      const payload = currentTarget.kind === 'project'
        ? { project_id: currentTarget.id, user_id: portalUser.user_id, session_id: sessionId, question: fullQuestion }
        : { repo_id: currentTarget.id, user_id: portalUser.user_id, session_id: sessionId, question: fullQuestion };
      const resp = await fetch('/api/chat', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (!resp.ok || !resp.body) {
        bDiv.textContent = `问答失败 (${resp.status})`;
        return;
      }
      const reader = resp.body.getReader();
      const decoder = new TextDecoder('utf-8');
      let buf = '';
      let text = '';
      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += decoder.decode(value, { stream: true });
        const lines = buf.split('\n');
        buf = lines.pop() ?? '';
        for (const line of lines) {
          const t = line.trim();
          if (!t.startsWith('data: ')) continue;
          const raw = t.slice(6);
          if (raw === '[DONE]') continue;
          try {
            const obj = JSON.parse(raw);
            const piece = obj.token ?? obj.chunk ?? obj.text ?? '';
            if (piece) {
              text += piece;
              bDiv.textContent = text;
              msgs.scrollTop = msgs.scrollHeight;
            }
          } catch {
            text += raw;
            bDiv.textContent = text;
          }
        }
      }
      if (!text) bDiv.textContent = '已完成，无返回文本。';
    } catch (err) {
      bDiv.textContent = `请求出错: ${err.message}`;
    }
  }

  document.getElementById('wsAskForm')?.addEventListener('submit', (e) => {
    e.preventDefault();
    const inp = document.getElementById('wsAskInput');
    const q = inp?.value.trim() || '';
    if (!q) return;
    inp.value = '';
    sendAskQuestion(q);
  });

  const selBar = document.getElementById('wsSelectionBar');
  document.getElementById('wsCenterPane')?.addEventListener('mouseup', () => {
    const sel = window.getSelection()?.toString().trim() || '';
    if (sel.length >= 6) {
      pendingSelection = sel;
      document.getElementById('wsSelPreview').textContent = `选中: "${sel.slice(0, 26)}..."`;
      selBar?.classList.remove('ws-hidden');
    } else {
      selBar?.classList.add('ws-hidden');
    }
  });
  document.getElementById('wsSelAskBtn')?.addEventListener('click', () => {
    selBar?.classList.add('ws-hidden');
    const snippet = pendingSelection;
    pendingSelection = '';
    sendAskQuestion('请结合当前文档解释这段内容的核心逻辑与约束。', snippet);
  });

  // Surface 2: Global Search & Hub Cards
  async function runGlobalSearch(q) {
    const status = document.getElementById('wsSearchStatus');
    const resultsEl = document.getElementById('wsSearchResults');
    if (!q) {
      if (resultsEl) resultsEl.innerHTML = '';
      if (status) status.textContent = '输入关键词开始检索';
      return;
    }
    if (status) status.textContent = '正在联邦检索...';
    try {
      const res = await API.searchGlobalWiki(q, 12);
      const hits = res.results || [];
      if (status) status.textContent = `命中 ${hits.length} 条章节${res.cached ? ' (30s缓存)' : ''}`;
      resultsEl.innerHTML = hits.length
        ? hits.map((h, idx) => `
          <div class="ws-item-card ws-search-hit" data-idx="${idx}" style="cursor:pointer;">
            <div style="font-weight:600; color:var(--ws-primary); font-size:13px;">${API.escapeHTML(h.target_name || h.target_id)}</div>
            <div style="font-size:11px; font-family:monospace; color:var(--ws-muted);">${API.escapeHTML(h.ref || '')}</div>
            <div style="font-size:12px; color:#cbd5e1;">${API.escapeHTML(h.snippet || '')}</div>
          </div>`).join('')
        : '<div style="font-size:12.5px; color:var(--ws-muted);">未找到匹配的 Wiki 章节。</div>';
      resultsEl.querySelectorAll('.ws-search-hit').forEach(card => {
        card.addEventListener('click', () => {
          const h = hits[parseInt(card.getAttribute('data-idx'), 10)];
          const pageId = (h.ref || '').split('#')[0].replace(/^\/?openwiki\//, '').replace(/\.md$/, '');
          switchTab('reader');
          const sel = document.getElementById('wsTargetSelect');
          if (sel) sel.value = `${h.target_type}:${h.target_id}`;
          loadTargetGraph({ kind: h.target_type, id: h.target_id, name: h.target_name }, pageId);
        });
      });
    } catch (err) {
      if (status) status.textContent = `检索失败: ${err.message}`;
    }
  }
  document.getElementById('wsGlobalSearchInput')?.addEventListener('input', (e) => {
    const q = e.target.value.trim();
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => runGlobalSearch(q), 300);
  });

  function renderHubCards() {
    const grid = document.getElementById('wsCardsGrid');
    if (!grid) return;
    if (hubMode === 'projects') {
      grid.innerHTML = allProjects.length
        ? allProjects.map(p => `<div class="ws-item-card">
            <div style="display:flex; justify-content:space-between; align-items:center;">
              <strong>${API.escapeHTML(p.name)}</strong>
              <span class="ws-pill">${API.escapeHTML(p.workspace_mode || 'digest')}</span>
            </div>
            <div style="font-size:12px; color:var(--ws-muted);">${API.escapeHTML(p.description || '微服务聚合项目')}</div>
            <div style="font-size:11.5px; color:var(--ws-muted);">域: ${API.escapeHTML(p.business_domain || '-')} · 可见性: ${API.escapeHTML(p.visibility || 'public')} · Key: <code>${API.escapeHTML(p.query_key || p.id)}</code></div>
            <div style="display:flex; gap:6px; flex-wrap:wrap; margin-top:4px;">
              <button class="ws-btn ws-btn-primary ws-btn-sm ws-open-target" data-kind="project" data-id="${API.escapeHTML(p.id)}" data-name="${API.escapeHTML(p.name)}">📖 在阅读器打开</button>
              <a class="ws-btn ws-btn-sm" href="${API.getWikiExportURL('project', p.id)}">📦 导出 ZIP</a>
            </div>
          </div>`).join('')
        : '<div style="color:var(--ws-muted); font-size:13px;">暂无微服务项目</div>';
    } else {
      grid.innerHTML = allRepos.length
        ? allRepos.map(r => `<div class="ws-item-card">
            <div style="display:flex; justify-content:space-between; align-items:center;">
              <strong>${API.escapeHTML(r.name || r.id)}</strong>
              <span class="ws-pill">${API.escapeHTML(r.task_status || r.status || 'ready')}</span>
            </div>
            <div style="font-size:12px; color:var(--ws-muted);">业务域: ${API.escapeHTML(r.business_domain || '-')} · 分支: <code>${API.escapeHTML(r.branch || 'main')}</code></div>
            <div style="display:flex; gap:6px; flex-wrap:wrap; margin-top:4px;">
              <button class="ws-btn ws-btn-primary ws-btn-sm ws-open-target" data-kind="repo" data-id="${API.escapeHTML(r.id)}" data-name="${API.escapeHTML(r.name || r.id)}">📖 在阅读器打开</button>
              <a class="ws-btn ws-btn-sm" href="${API.getWikiExportURL('repo', r.id)}">📦 导出 ZIP</a>
              <button class="ws-btn ws-btn-sm ws-open-scope" data-id="${API.escapeHTML(r.id)}">🎯 范围体检</button>
            </div>
          </div>`).join('')
        : '<div style="color:var(--ws-muted); font-size:13px;">暂无代码仓库</div>';
    }

    grid.querySelectorAll('.ws-open-target').forEach(btn => {
      btn.addEventListener('click', () => {
        const t = { kind: btn.getAttribute('data-kind'), id: btn.getAttribute('data-id'), name: btn.getAttribute('data-name') };
        switchTab('reader');
        const sel = document.getElementById('wsTargetSelect');
        if (sel) sel.value = `${t.kind}:${t.id}`;
        loadTargetGraph(t);
      });
    });
    grid.querySelectorAll('.ws-open-scope').forEach(btn => {
      btn.addEventListener('click', () => {
        const rid = btn.getAttribute('data-id');
        const sel = document.getElementById('wsPlannerRepoSelect');
        if (sel) sel.value = rid;
        switchTab('planner');
      });
    });
  }

  document.getElementById('wsHubProjectsBtn')?.addEventListener('click', () => {
    hubMode = 'projects';
    document.getElementById('wsHubProjectsBtn').className = 'ws-btn ws-btn-primary ws-btn-sm';
    document.getElementById('wsHubReposBtn').className = 'ws-btn ws-btn-sm';
    renderHubCards();
    renderWsKgTargets();
  });
  document.getElementById('wsHubReposBtn')?.addEventListener('click', () => {
    hubMode = 'repos';
    document.getElementById('wsHubReposBtn').className = 'ws-btn ws-btn-primary ws-btn-sm';
    document.getElementById('wsHubProjectsBtn').className = 'ws-btn ws-btn-sm';
    renderHubCards();
    renderWsKgTargets();
  });

  // Surface 3: Scope Inspector & Custom Page Recommender
  async function loadPlannerRepo(repoId) {
    if (!repoId) return;
    try {
      const rep = await API.getRepoScope(repoId);
      const pct = Math.min(100, ((rep.included_files || 0) / 10000) * 100);
      document.getElementById('wsScopeCount').textContent = `${rep.included_files} / 10,000${rep.truncated ? ' (已截断)' : ''}`;
      const bar = document.getElementById('wsScopeBar');
      bar.style.width = `${pct}%`;
      bar.style.background = rep.exceeds_recommended_limit ? 'var(--ws-danger)' : 'var(--ws-success)';
      const badge = document.getElementById('wsScopeBadge');
      badge.textContent = rep.exceeds_recommended_limit ? '⚠️ 超出推荐上限' : '✅ 范围健康';
      badge.style.color = rep.exceeds_recommended_limit ? 'var(--ws-danger)' : 'var(--ws-success)';
      document.getElementById('wsIgnoreTextarea').value = rep.ignore_content || '';
      document.getElementById('wsScopeTopDirs').innerHTML = (rep.top_dirs || []).slice(0, 6)
        .map(d => `<span class="ws-pill">${API.escapeHTML(d.name)}: ${d.files}</span>`).join('');
    } catch (err) {
      document.getElementById('wsScopeBadge').textContent = err.message;
    }

    try {
      const kg = await API.getRepoKnowledgeGit(repoId);
      const urlEl = document.getElementById('wsKnowledgeGitUrl');
      const brEl = document.getElementById('wsKnowledgeGitBranch');
      if (urlEl) urlEl.value = kg.knowledge_git_url || '';
      if (brEl) brEl.value = kg.knowledge_branch || 'main';
    } catch (_) {}

    try {
      const pages = await API.listRepoCustomPages(repoId);
      const listEl = document.getElementById('wsExistingCustomList');
      listEl.innerHTML = pages.length
        ? pages.map(p => `<div style="display:flex; justify-content:space-between; align-items:center; padding:6px 8px; border:1px solid var(--ws-border); border-radius:6px; font-size:12px;">
            <div><strong>${API.escapeHTML(p.title || p.doc_path)}</strong> <code>${API.escapeHTML(p.doc_path)}</code></div>
            <span class="ws-pill">${API.escapeHTML(p.kind || 'ai_dynamic')}</span>
          </div>`).join('')
        : '<div style="font-size:12px; color:var(--ws-muted);">暂无自定义页面</div>';
    } catch (_) {}
  }

  document.getElementById('wsPlannerRepoSelect')?.addEventListener('change', (e) => loadPlannerRepo(e.target.value));
  document.querySelectorAll('.ws-ignore-preset').forEach(btn => {
    btn.addEventListener('click', () => {
      const txt = document.getElementById('wsIgnoreTextarea');
      const pat = btn.getAttribute('data-pat') || '';
      if (!txt || !pat) return;
      const lines = txt.value.split('\n').map(s => s.trim()).filter(Boolean);
      if (!lines.includes(pat)) { lines.push(pat); txt.value = lines.join('\n') + '\n'; }
    });
  });
  document.getElementById('wsSaveScopeBtn')?.addEventListener('click', async () => {
    const repoId = document.getElementById('wsPlannerRepoSelect')?.value;
    if (!repoId) return;
    try {
      await API.updateRepoScope(repoId, document.getElementById('wsIgnoreTextarea')?.value || '');
      showToast('已保存 .openwikiignore 并重算文件数');
      loadPlannerRepo(repoId);
    } catch (err) { showToast(err.message); }
  });
  document.getElementById('wsRunRecommendBtn')?.addEventListener('click', async () => {
    const repoId = document.getElementById('wsPlannerRepoSelect')?.value;
    if (!repoId) return;
    try {
      const res = await API.recommendCustomPages(repoId);
      const recs = res.recommendations || [];
      const box = document.getElementById('wsRecommendList');
      box.innerHTML = recs.map((r, idx) => `<div style="display:flex; justify-content:space-between; align-items:center; padding:8px; border:1px solid var(--ws-border); border-radius:8px; font-size:12px;">
        <div><strong>${API.escapeHTML(r.title)}</strong> <code>${API.escapeHTML(r.doc_path)}</code><div style="color:var(--ws-muted);">${API.escapeHTML((r.seed_paths || []).join(', '))}</div></div>
        <button class="ws-btn ws-btn-primary ws-btn-sm ws-import-rec" data-idx="${idx}">导入</button>
      </div>`).join('');
      box.querySelectorAll('.ws-import-rec').forEach(b => {
        b.addEventListener('click', async () => {
          const r = recs[parseInt(b.getAttribute('data-idx'), 10)];
          await API.saveRepoCustomPage(repoId, { doc_path: r.doc_path, title: r.title, kind: 'ai_dynamic', seed_paths: r.seed_paths, prompt: r.prompt });
          showToast(`已导入 ${r.title}`);
          loadPlannerRepo(repoId);
        });
      });
    } catch (err) { showToast(err.message); }
  });

  document.getElementById('wsSyncKnowledgeGitBtn')?.addEventListener('click', async () => {
    const repoId = document.getElementById('wsPlannerRepoSelect')?.value;
    if (!repoId) return;
    const url = document.getElementById('wsKnowledgeGitUrl')?.value.trim() || '';
    const branch = document.getElementById('wsKnowledgeGitBranch')?.value.trim() || 'main';
    try {
      const res = await API.syncRepoKnowledgeGit(repoId, url, branch);
      showToast(url ? `知识库 Git 已同步（${res.synced_files ?? 0} 篇文档，0-Token）` : '已清空外部知识库 Git 配置');
    } catch (err) { showToast(err.message); }
  });

  const wsBatchBtn = document.getElementById('wsBatchUploadBtn');
  const wsBatchFiles = document.getElementById('wsBatchUploadFiles');
  if (wsBatchBtn && wsBatchFiles) {
    wsBatchBtn.addEventListener('click', () => { wsBatchFiles.value = ''; wsBatchFiles.click(); });
    wsBatchFiles.addEventListener('change', async () => {
      const repoId = document.getElementById('wsPlannerRepoSelect')?.value;
      if (!repoId || !wsBatchFiles.files?.length) return;
      const files = Array.from(wsBatchFiles.files).filter(f => /\.(md|markdown|txt)$/i.test(f.name));
      if (!files.length) { showToast('请选择 .md / .markdown / .txt 文件'); return; }
      try {
        const pages = await Promise.all(files.map(async (f) => {
          const rel = (f.webkitRelativePath || f.name).replace(/^\/+/, '');
          return {
            doc_path: `knowledge/${rel}`,
            title: f.name.replace(/\.(md|markdown|txt)$/i, ''),
            kind: 'human_static',
            owner: 'workspace-batch',
            review_cycle_days: 90,
            static_content: await f.text()
          };
        }));
        const res = await API.batchSaveRepoCustomPages(repoId, pages);
        showToast(`批量导入 ${res.saved_count ?? pages.length} 篇静态知识成功`);
        loadPlannerRepo(repoId);
      } catch (err) { showToast(err.message); }
    });
  }

  // Surface 4: Standalone Knowledge Git Config & Batch Upload
  const wsKgType = document.getElementById('wsKgTargetType');
  const wsKgId = document.getElementById('wsKgTargetId');
  const wsKgUrl = document.getElementById('wsKgGitUrl');
  const wsKgBranch = document.getElementById('wsKgGitBranch');
  const wsKgStatus = document.getElementById('wsKgStatusText');
  const wsKgDocs = document.getElementById('wsKgDocsList');

  async function loadWsKgDetail() {
    const t = wsKgType?.value || 'repo';
    const id = wsKgId?.value || '';
    if (!id) return;
    if (t === 'repo') {
      try {
        const kg = await API.getRepoKnowledgeGit(id);
        if (wsKgUrl) wsKgUrl.value = kg.knowledge_git_url || '';
        if (wsKgBranch) wsKgBranch.value = kg.knowledge_branch || 'main';
      } catch (_) {}
      try {
        const pages = await API.listRepoCustomPages(id);
        if (wsKgDocs) {
          wsKgDocs.innerHTML = pages.length
            ? pages.map(p => `<div style="display:flex; justify-content:space-between; padding:6px 8px; border:1px solid var(--ws-border); border-radius:6px; font-size:12px;">
                <span><strong>${API.escapeHTML(p.title || p.doc_path)}</strong> <code>${API.escapeHTML(p.doc_path)}</code></span>
                <span class="ws-pill">${API.escapeHTML(p.kind || 'human_static')}</span>
              </div>`).join('')
            : '<div style="font-size:12px; color:var(--ws-muted);">暂无静态/自定义文档</div>';
        }
      } catch (_) {}
    } else {
      const proj = allProjects.find(p => p.id === id);
      if (wsKgUrl) wsKgUrl.value = (proj && proj.knowledge_git_url) || '';
      if (wsKgBranch) wsKgBranch.value = (proj && proj.knowledge_branch) || 'main';
      try {
        const res = await API.getProjectCustomDocs(id);
        const docs = res.docs || [];
        if (wsKgDocs) {
          wsKgDocs.innerHTML = docs.length
            ? docs.map(d => `<div style="display:flex; justify-content:space-between; padding:6px 8px; border:1px solid var(--ws-border); border-radius:6px; font-size:12px;">
                <span><strong>${API.escapeHTML(d.title || d.doc_path)}</strong> <code>${API.escapeHTML(d.doc_path)}</code></span>
                <span class="ws-pill">${API.escapeHTML(d.owner || 'doc')}</span>
              </div>`).join('')
            : '<div style="font-size:12px; color:var(--ws-muted);">暂无项目静态文档</div>';
        }
      } catch (_) {}
    }
  }

  function renderWsKgTargets() {
    if (!wsKgId) return;
    const t = wsKgType?.value || 'repo';
    const items = t === 'repo' ? allRepos : allProjects;
    wsKgId.innerHTML = items.length
      ? items.map(it => `<option value="${API.escapeHTML(it.id)}">${API.escapeHTML(it.name || it.id)} (${API.escapeHTML(it.id)})</option>`).join('')
      : '<option value="">暂无可用目标</option>';
    loadWsKgDetail();
  }

  wsKgType?.addEventListener('change', renderWsKgTargets);
  wsKgId?.addEventListener('change', loadWsKgDetail);

  document.getElementById('wsKgSyncBtn')?.addEventListener('click', async () => {
    const t = wsKgType?.value || 'repo';
    const id = wsKgId?.value || '';
    if (!id) return;
    const url = wsKgUrl?.value.trim() || '';
    const branch = wsKgBranch?.value.trim() || 'main';
    try {
      if (t === 'repo') {
        const res = await API.syncRepoKnowledgeGit(id, url, branch);
        const msg = url ? `已同步 ${res.ingested_count ?? res.synced_files ?? 0} 篇文档（0-Token）` : '已清空配置';
        if (wsKgStatus) wsKgStatus.textContent = msg;
        showToast(msg);
      } else {
        const res = await API.syncProjectKnowledgeGit(id, url, branch);
        const msg = url ? `项目已同步 ${res.synced_files ?? 0} 篇文档（0-Token）` : '已清空配置';
        if (wsKgStatus) wsKgStatus.textContent = msg;
        showToast(msg);
      }
      loadWsKgDetail();
    } catch (err) { showToast(err.message); }
  });

  async function handleWsKgBatch(fileList) {
    const t = wsKgType?.value || 'repo';
    const id = wsKgId?.value || '';
    if (!id || !fileList?.length) return;
    const files = Array.from(fileList).filter(f => /\.(md|markdown|txt)$/i.test(f.name));
    if (!files.length) { showToast('请选择 .md / .markdown / .txt 文件'); return; }
    try {
      if (t === 'repo') {
        const pages = await Promise.all(files.map(async f => ({
          doc_path: `knowledge/${(f.webkitRelativePath || f.name).replace(/^\/+/, '')}`,
          title: f.name.replace(/\.(md|markdown|txt)$/i, ''),
          kind: 'human_static',
          owner: 'workspace-batch',
          review_cycle_days: 90,
          static_content: await f.text()
        })));
        const res = await API.batchSaveRepoCustomPages(id, pages);
        showToast(`批量导入 ${res.saved_count ?? pages.length} 篇文档成功`);
      } else {
        const docs = await Promise.all(files.map(async f => ({
          doc_path: `knowledge/${(f.webkitRelativePath || f.name).replace(/^\/+/, '')}`,
          title: f.name.replace(/\.(md|markdown|txt)$/i, ''),
          owner: 'workspace-batch',
          review_cycle_days: 90,
          content: await f.text()
        })));
        const res = await API.batchSaveProjectCustomDocs(id, docs);
        showToast(`项目批量导入 ${res.saved_count ?? docs.length} 篇文档成功`);
      }
      loadWsKgDetail();
    } catch (err) { showToast(err.message); }
  }
  const wsKgFilesBtn = document.getElementById('wsKgBatchFilesBtn');
  const wsKgFilesIn = document.getElementById('wsKgBatchFiles');
  if (wsKgFilesBtn && wsKgFilesIn) {
    wsKgFilesBtn.addEventListener('click', () => { wsKgFilesIn.value = ''; wsKgFilesIn.click(); });
    wsKgFilesIn.addEventListener('change', () => handleWsKgBatch(wsKgFilesIn.files));
  }
  const wsKgDirBtn = document.getElementById('wsKgBatchDirBtn');
  const wsKgDirIn = document.getElementById('wsKgBatchDir');
  if (wsKgDirBtn && wsKgDirIn) {
    wsKgDirBtn.addEventListener('click', () => { wsKgDirIn.value = ''; wsKgDirIn.click(); });
    wsKgDirIn.addEventListener('change', () => handleWsKgBatch(wsKgDirIn.files));
  }

  // Bootstrap all data
  async function bootstrap() {
    try {
      const meResp = await fetch('/portal/me', { credentials: 'same-origin' });
      if (meResp.ok) {
        const me = await meResp.json();
        if (me.user_id) portalUser = { user_id: me.user_id, role: me.role || 'viewer' };
      }
    } catch (_) {}

    const [projs, repos] = await Promise.all([
      API.getProjects().catch(() => []),
      API.getRepos().catch(() => []),
    ]);
    allProjects = Array.isArray(projs) ? projs : [];
    allRepos = Array.isArray(repos) ? repos : [];

    // Populate target selector in Reader
    const targetSel = document.getElementById('wsTargetSelect');
    const plannerSel = document.getElementById('wsPlannerRepoSelect');
    if (targetSel) {
      let opts = '';
      if (allRepos.length) {
        opts += '<optgroup label="📦 代码仓库">' + allRepos.map(r => `<option value="repo:${API.escapeHTML(r.id)}">${API.escapeHTML(r.name || r.id)}</option>`).join('') + '</optgroup>';
      }
      if (allProjects.length) {
        opts += '<optgroup label="🏢 微服务项目">' + allProjects.map(p => `<option value="project:${API.escapeHTML(p.id)}">${API.escapeHTML(p.name)}</option>`).join('') + '</optgroup>';
      }
      targetSel.innerHTML = opts;
      targetSel.addEventListener('change', () => {
        const [kind, ...rest] = targetSel.value.split(':');
        const id = rest.join(':');
        const obj = kind === 'project' ? allProjects.find(p => p.id === id) : allRepos.find(r => r.id === id);
        loadTargetGraph({ kind, id, name: obj?.name || id });
      });
    }
    if (plannerSel) {
      plannerSel.innerHTML = allRepos.map(r => `<option value="${API.escapeHTML(r.id)}">${API.escapeHTML(r.name || r.id)}</option>`).join('');
    }

    renderHubCards();
    renderWsKgTargets();
    // Auto-select first ready repo (prefer O-feishu or first completed repo)
    const preferred = allRepos.find(r => r.id === 'O-feishu') || allRepos.find(r => r.task_status === 'completed') || allRepos[0];
    if (preferred) {
      if (targetSel) targetSel.value = `repo:${preferred.id}`;
      loadTargetGraph({ kind: 'repo', id: preferred.id, name: preferred.name || preferred.id });
    } else if (allProjects[0]) {
      if (targetSel) targetSel.value = `project:${allProjects[0].id}`;
      loadTargetGraph({ kind: 'project', id: allProjects[0].id, name: allProjects[0].name });
    }
  }

  document.getElementById('wsRefreshBtn')?.addEventListener('click', bootstrap);
  bootstrap();
});
