// Governance-State Static Knowledge Console (governance.html)
document.addEventListener('DOMContentLoaded', async () => {
  const currentUser = await Auth.checkAuth(true);
  if (!currentUser) return;
  Auth.renderNavbarUser(currentUser);

  const MAX_BATCH_FILES = 100;
  const MAX_SINGLE_FILE_BYTES = 2 * 1024 * 1024; // 2MB

  let allRepos = [];
  let allProjects = [];
  let docsCache = [];
  let reviewsCache = [];
  let selectedReviewTask = null;
  let selectedReviewDoc = null;
  let activeDocLastReviewedAt = '';

  const alertEl = document.getElementById('govAlert');
  const scopeTypeEl = document.getElementById('govScopeType');
  const scopeTargetEl = document.getElementById('govScopeTarget');
  const statusFilterEl = document.getElementById('govStatusFilter');
  const docsListEl = document.getElementById('govDocsList');
  const docsCountEl = document.getElementById('govDocsCount');
  const syncStaticBtn = document.getElementById('govSyncStaticBtn');
  const publishBtn = document.getElementById('govPublishBtn');
  const roleHintEl = document.getElementById('govRoleHint');

  function showAlert(msg, type = 'success') {
    if (!alertEl) return;
    alertEl.className = `alert alert-${type}`;
    alertEl.textContent = msg;
    alertEl.style.display = 'block';
    clearTimeout(alertEl._timer);
    alertEl._timer = setTimeout(() => { alertEl.style.display = 'none'; }, 6000);
  }

  function isSuperAdmin() {
    return currentUser && (currentUser.role === 'super_admin' || currentUser.role === 'admin');
  }

  function isGroupLeader() {
    return currentUser && currentUser.role === 'group_leader';
  }

  function resolveScopeDomain(scopeType, scopeId) {
    if (scopeType === 'repo') {
      const r = allRepos.find(item => item.id === scopeId);
      return r ? (r.business_domain || '') : '';
    }
    if (scopeType === 'project') {
      const p = allProjects.find(item => item.id === scopeId);
      return p ? (p.business_domain || '') : '';
    }
    return '';
  }

  function canDirectPublish(scopeType, scopeId) {
    if (isSuperAdmin()) return true;
    if (!isGroupLeader() || scopeType === 'global') return false;
    const domain = resolveScopeDomain(scopeType, scopeId).trim().toLowerCase();
    if (!domain) return false;
    const authorized = Array.isArray(currentUser.authorized_domains) ? currentUser.authorized_domains : [];
    return authorized.some(d => String(d || '').trim().toLowerCase() === domain);
  }

  function currentScope() {
    const scopeType = scopeTypeEl ? scopeTypeEl.value : 'global';
    const scopeId = scopeType === 'global' ? 'global' : (scopeTargetEl?.value || '');
    return { scopeType, scopeId };
  }

  function updateRoleAwareUI() {
    const { scopeType, scopeId } = currentScope();
    const direct = canDirectPublish(scopeType, scopeId);
    if (publishBtn) {
      publishBtn.textContent = direct ? '🚀 直接发布入仓' : '📨 提交人工审核';
    }
    if (roleHintEl) {
      roleHintEl.textContent = direct
        ? '当前作用域您拥有直接发布权限（将直接提交静态仓）'
        : '当前作用域需人工审校（提交后进入审校发布队列）';
    }
    if (syncStaticBtn) {
      syncStaticBtn.style.display = (isSuperAdmin() || isGroupLeader()) ? 'inline-flex' : 'none';
    }
  }

  function switchTab(tabName) {
    document.querySelectorAll('.gov-tab-btn').forEach(btn => {
      btn.classList.toggle('active', btn.getAttribute('data-gov-tab') === tabName);
    });
    document.querySelectorAll('.gov-tab-panel').forEach(panel => {
      panel.classList.toggle('hidden', panel.id !== `gov-panel-${tabName}`);
    });
  }

  document.querySelectorAll('.gov-tab-btn').forEach(btn => {
    btn.addEventListener('click', () => {
      const tab = btn.getAttribute('data-gov-tab');
      switchTab(tab);
      if (tab === 'reviews') loadReviewTasks();
      if (tab === 'changes') loadChangeRequests();
    });
  });

  function renderScopeTargets(preferredScopeId = '') {
    if (!scopeTargetEl) return;
    const st = scopeTypeEl?.value || 'global';
    if (st === 'global') {
      scopeTargetEl.style.display = 'none';
      scopeTargetEl.innerHTML = '<option value="global">global</option>';
      updateRoleAwareUI();
      loadStaticDocs();
      return;
    }
    scopeTargetEl.style.display = 'inline-block';
    const items = st === 'repo' ? allRepos : allProjects;
    scopeTargetEl.innerHTML = items.length
      ? items.map(it => `<option value="${API.escapeHTML(it.id)}">${API.escapeHTML(it.name || it.id)} (${API.escapeHTML(it.id)})</option>`).join('')
      : '<option value="">暂无可用目标</option>';
    if (typeof preferredScopeId === 'string' && preferredScopeId) {
      scopeTargetEl.value = preferredScopeId;
    }
    updateRoleAwareUI();
    loadStaticDocs();
  }

  function statusBadgeHTML(status) {
    const st = status || 'approved';
    return `<span class="gov-status-badge gov-status-${API.escapeHTML(st)}">${API.escapeHTML(st)}</span>`;
  }

  function stripFrontmatter(raw) {
    if (!raw || !raw.startsWith('---')) return raw || '';
    const endIdx = raw.indexOf('\n---', 3);
    if (endIdx === -1) return raw;
    const nextNewline = raw.indexOf('\n', endIdx + 1);
    return nextNewline === -1 ? '' : raw.slice(nextNewline + 1).replace(/^\n+/, '');
  }

  function parseJSONArray(raw) {
    if (!raw) return [];
    if (Array.isArray(raw)) return raw;
    try {
      const parsed = JSON.parse(raw);
      return Array.isArray(parsed) ? parsed : [];
    } catch (_) {
      return [];
    }
  }

  function yamlQuote(str) {
    const s = String(str ?? '');
    if (/^[a-zA-Z0-9._/-]+$/.test(s)) return s;
    return `"${s.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"`;
  }

  function buildMarkdownWithFrontmatter() {
    const relPath = document.getElementById('govRelPath').value.trim();
    const title = document.getElementById('govTitle').value.trim() || relPath.split('/').pop().replace(/\.md$/i, '');
    const owner = document.getElementById('govOwner').value.trim() || currentUser.username || currentUser.user_id || 'maintainer';
    const cycle = parseInt(document.getElementById('govReviewCycleDays').value, 10) || 90;
    const watchMode = document.getElementById('govWatchMode').value || 'auto';
    const watchRepos = document.getElementById('govWatchRepos').value.split(',').map(s => s.trim()).filter(Boolean);
    const watchPaths = document.getElementById('govWatchPaths').value.split(',').map(s => s.trim()).filter(Boolean);
    const body = document.getElementById('govContent').value || '';

    const lines = [
      '---',
      `title: ${yamlQuote(title)}`,
      `owner: ${yamlQuote(owner)}`,
      `status: approved`,
      `review_cycle_days: ${cycle}`,
      `watch_mode: ${yamlQuote(watchMode)}`
    ];
    if (activeDocLastReviewedAt) {
      lines.push(`last_reviewed_at: ${yamlQuote(activeDocLastReviewedAt)}`);
    }
    if (watchRepos.length) {
      lines.push('watch_repos:');
      watchRepos.forEach(r => lines.push(`  - ${yamlQuote(r)}`));
    }
    if (watchPaths.length) {
      lines.push('watch_paths:');
      watchPaths.forEach(p => lines.push(`  - ${yamlQuote(p)}`));
    }
    lines.push('---', '', body);
    return lines.join('\n');
  }

  function clearEditor() {
    activeDocLastReviewedAt = '';
    document.getElementById('govRelPath').value = '';
    document.getElementById('govTitle').value = '';
    document.getElementById('govOwner').value = currentUser.username || currentUser.user_id || '';
    document.getElementById('govReviewCycleDays').value = '90';
    document.getElementById('govWatchMode').value = 'auto';
    document.getElementById('govWatchRepos').value = '';
    document.getElementById('govWatchPaths').value = '';
    document.getElementById('govContent').value = '';
    docsListEl?.querySelectorAll('.gov-doc-item').forEach(el => el.classList.remove('active'));
  }

  async function loadDocIntoEditor(scopeType, scopeId, relPath) {
    try {
      const res = await API.getStaticKnowledgeDoc(scopeType, scopeId, relPath);
      const doc = res.doc || {};
      const fm = res.frontmatter || {};
      activeDocLastReviewedAt = fm.LastReviewedAt || doc.last_reviewed_at || '';

      document.getElementById('govRelPath').value = doc.rel_path || relPath || '';
      document.getElementById('govTitle').value = fm.Title || doc.title || '';
      document.getElementById('govOwner').value = fm.Owner || doc.owner || '';
      document.getElementById('govReviewCycleDays').value = String(fm.ReviewCycleDays || doc.review_cycle_days || 90);
      document.getElementById('govWatchMode').value = fm.WatchMode || doc.watch_mode || 'auto';

      const watchRepos = Array.isArray(fm.WatchRepos) && fm.WatchRepos.length
        ? fm.WatchRepos
        : parseJSONArray(doc.watch_repos_json);
      const watchPaths = Array.isArray(fm.WatchPaths) && fm.WatchPaths.length
        ? fm.WatchPaths
        : parseJSONArray(doc.watch_paths_json);

      document.getElementById('govWatchRepos').value = watchRepos.join(', ');
      document.getElementById('govWatchPaths').value = watchPaths.join(', ');
      document.getElementById('govContent').value = stripFrontmatter(res.content || '');
    } catch (err) {
      showAlert(`加载文档失败: ${err.message}`, 'error');
    }
  }

  async function loadStaticDocs() {
    const { scopeType, scopeId } = currentScope();
    if (scopeType !== 'global' && !scopeId) {
      docsCache = [];
      if (docsListEl) docsListEl.innerHTML = '<div style="font-size:0.85rem; color:var(--text-secondary);">请先选择仓库或项目</div>';
      if (docsCountEl) docsCountEl.textContent = '0 篇';
      return;
    }
    const statusVal = statusFilterEl?.value || 'all';
    const params = {
      scope_type: scopeType,
      scope_id: scopeId,
      status: statusVal === 'all' ? '' : statusVal
    };
    try {
      const res = await API.listStaticKnowledgeDocs(params);
      docsCache = res.docs || [];
      if (docsCountEl) docsCountEl.textContent = `${docsCache.length} 篇`;
      if (!docsListEl) return;
      if (!docsCache.length) {
        docsListEl.innerHTML = '<div style="font-size:0.85rem; color:var(--text-secondary);">当前作用域暂无静态知识文档</div>';
        return;
      }
      docsListEl.innerHTML = docsCache.map((d, idx) => `
        <button type="button" class="gov-doc-item" data-doc-idx="${idx}">
          <div style="display:flex; justify-content:space-between; align-items:center; gap:0.5rem; margin-bottom:0.25rem;">
            <strong style="font-size:0.88rem; overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">${API.escapeHTML(d.title || d.rel_path)}</strong>
            ${statusBadgeHTML(d.status)}
          </div>
          <div style="font-size:0.76rem; color:var(--text-secondary); font-family:monospace; overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">
            ${API.escapeHTML(d.rel_path)}
          </div>
          <div style="font-size:0.74rem; color:var(--text-secondary); margin-top:0.2rem;">
            责任人: ${API.escapeHTML(d.owner || '-')} · 周期: ${d.review_cycle_days || 90}d
          </div>
        </button>
      `).join('');

      docsListEl.querySelectorAll('.gov-doc-item').forEach(btn => {
        btn.addEventListener('click', () => {
          docsListEl.querySelectorAll('.gov-doc-item').forEach(el => el.classList.remove('active'));
          btn.classList.add('active');
          const d = docsCache[parseInt(btn.getAttribute('data-doc-idx'), 10)];
          if (d) loadDocIntoEditor(d.scope_type, d.scope_id, d.rel_path);
        });
      });
    } catch (err) {
      showAlert(`加载静态文档列表失败: ${err.message}`, 'error');
    }
  }

  scopeTypeEl?.addEventListener('change', renderScopeTargets);
  scopeTargetEl?.addEventListener('change', () => {
    updateRoleAwareUI();
    loadStaticDocs();
  });
  statusFilterEl?.addEventListener('change', loadStaticDocs);
  document.getElementById('govRefreshDocsBtn')?.addEventListener('click', loadStaticDocs);
  document.getElementById('govNewDocBtn')?.addEventListener('click', clearEditor);

  syncStaticBtn?.addEventListener('click', async () => {
    syncStaticBtn.disabled = true;
    try {
      const res = await API.syncStaticKnowledge();
      showAlert(`静态仓同步完成：已索引 ${res.indexed_docs ?? 0} 篇文档！`);
      await loadStaticDocs();
      await loadReviewTasks();
    } catch (err) {
      showAlert(`同步失败: ${err.message}`, 'error');
    } finally {
      syncStaticBtn.disabled = false;
    }
  });

  publishBtn?.addEventListener('click', async () => {
    const { scopeType, scopeId } = currentScope();
    if (scopeType !== 'global' && !scopeId) {
      showAlert('请先选择目标仓库或项目', 'error');
      return;
    }
    const relPath = document.getElementById('govRelPath').value.trim().replace(/^\/+/, '');
    if (!relPath) {
      showAlert('请填写相对路径 (rel_path)', 'error');
      return;
    }
    const title = document.getElementById('govTitle').value.trim() || relPath;
    const fullContent = buildMarkdownWithFrontmatter();
    if (new Blob([fullContent]).size > MAX_SINGLE_FILE_BYTES) {
      showAlert('单篇文档超过 2MB 上限', 'error');
      return;
    }

    publishBtn.disabled = true;
    try {
      const res = await API.publishStaticKnowledge({
        scope_type: scopeType,
        scope_id: scopeId,
        title: `Update ${relPath}`,
        commit_message: `docs(knowledge): update ${scopeType}/${scopeId}/${relPath}`,
        files: [{ rel_path: relPath, content: fullContent, action: 'upsert' }]
      });
      if (res.status === 'published') {
        showAlert(`🚀 已直接发布至静态仓 (SHA: ${(res.commit_sha || '').slice(0, 8)})！`);
        await loadStaticDocs();
      } else {
        showAlert(`📨 已提交人工审核队列 (变更单 #${res.change_request_id || '-'})！`);
        await loadChangeRequests();
      }
    } catch (err) {
      showAlert(`提交失败: ${err.message}`, 'error');
    } finally {
      publishBtn.disabled = false;
    }
  });

  async function handleBatchUpload(fileList) {
    const { scopeType, scopeId } = currentScope();
    if (scopeType !== 'global' && !scopeId) {
      showAlert('请先选择目标仓库或项目', 'error');
      return;
    }
    if (!fileList || !fileList.length) return;
    const files = Array.from(fileList).filter(f => /\.(md|markdown|txt)$/i.test(f.name));
    if (!files.length) {
      showAlert('请选择 .md / .markdown / .txt 文件', 'error');
      return;
    }
    if (files.length > MAX_BATCH_FILES) {
      showAlert(`单批最多上传 ${MAX_BATCH_FILES} 篇文档，当前选择了 ${files.length} 篇`, 'error');
      return;
    }
    for (const f of files) {
      if (f.size > MAX_SINGLE_FILE_BYTES) {
        showAlert(`文件 ${f.name} 超过 2MB 限制`, 'error');
        return;
      }
    }

    try {
      const payloadFiles = await Promise.all(files.map(async f => {
        const rel = (f.webkitRelativePath || f.name).replace(/^\/+/, '');
        return {
          rel_path: rel,
          content: await f.text(),
          action: 'upsert'
        };
      }));
      const res = await API.publishStaticKnowledge({
        scope_type: scopeType,
        scope_id: scopeId,
        title: `Batch upload ${payloadFiles.length} docs`,
        commit_message: `docs(knowledge): batch upload ${payloadFiles.length} files to ${scopeType}/${scopeId}`,
        files: payloadFiles
      });
      if (res.status === 'published') {
        showAlert(`🚀 批量发布成功：${payloadFiles.length} 篇文档已入仓！`);
        await loadStaticDocs();
      } else {
        showAlert(`📨 批量变更已提交人工审核 (变更单 #${res.change_request_id || '-'}，共 ${payloadFiles.length} 篇)！`);
        await loadChangeRequests();
      }
    } catch (err) {
      showAlert(`批量导入失败: ${err.message}`, 'error');
    }
  }

  const batchFilesBtn = document.getElementById('govBatchFilesBtn');
  const batchFilesIn = document.getElementById('govBatchFilesInput');
  if (batchFilesBtn && batchFilesIn) {
    batchFilesBtn.addEventListener('click', () => { batchFilesIn.value = ''; batchFilesIn.click(); });
    batchFilesIn.addEventListener('change', () => handleBatchUpload(batchFilesIn.files));
  }
  const batchDirBtn = document.getElementById('govBatchDirBtn');
  const batchDirIn = document.getElementById('govBatchDirInput');
  if (batchDirBtn && batchDirIn) {
    batchDirBtn.addEventListener('click', () => { batchDirIn.value = ''; batchDirIn.click(); });
    batchDirIn.addEventListener('change', () => handleBatchUpload(batchDirIn.files));
  }

  // =========================================================================
  // TAB 2: 保鲜与漂移复核台
  // =========================================================================
  const reviewListEl = document.getElementById('govReviewTasksList');
  const reviewEmptyEl = document.getElementById('govReviewEmpty');
  const reviewDetailEl = document.getElementById('govReviewDetail');
  const openReviewsBadge = document.getElementById('govOpenReviewsBadge');

  async function selectReviewTask(task) {
    selectedReviewTask = task;
    selectedReviewDoc = null;
    if (reviewEmptyEl) reviewEmptyEl.style.display = 'none';
    if (reviewDetailEl) reviewDetailEl.style.display = 'block';
    document.getElementById('govReviewSuggestionBox').style.display = 'none';

    document.getElementById('govReviewDocTitle').textContent = `复核任务 #${task.id} (${task.trigger_type || 'drift'})`;
    document.getElementById('govReviewMeta').textContent = `Doc ID: ${task.doc_id} · 创建于: ${API.formatDate(task.created_at)}`;
    document.getElementById('govReviewTriggerInfo').textContent =
      `触发仓库: ${task.trigger_repo_id || '-'} · Commit: ${task.trigger_commit || '-'} · 变更文件: ${task.changed_files_json || '[]'}`;
    document.getElementById('govReviewDiffExcerpt').textContent = task.dynamic_diff_excerpt || '(无动态 Diff 摘要)';
    document.getElementById('govReviewStaticContent').textContent = '正在读取静态权威文档...';

    try {
      const res = await API.getStaticKnowledgeDoc(task.doc_id);
      selectedReviewDoc = res.doc || null;
      if (selectedReviewDoc) {
        document.getElementById('govReviewDocTitle').textContent = `${selectedReviewDoc.title || selectedReviewDoc.rel_path} (${selectedReviewDoc.status})`;
        document.getElementById('govReviewMeta').textContent =
          `${selectedReviewDoc.scope_type}/${selectedReviewDoc.scope_id}/${selectedReviewDoc.rel_path} · 责任人: ${selectedReviewDoc.owner || '-'}`;
      }
      document.getElementById('govReviewStaticContent').textContent = res.content || '(文档内容为空)';
    } catch (err) {
      document.getElementById('govReviewStaticContent').textContent = `读取失败: ${err.message}`;
    }
  }

  async function loadReviewTasks() {
    try {
      const res = await API.listStaticReviewTasks({ state: 'open' });
      reviewsCache = res.reviews || [];
      if (openReviewsBadge) openReviewsBadge.textContent = String(reviewsCache.length);
      if (!reviewListEl) return;
      if (!reviewsCache.length) {
        reviewListEl.innerHTML = '<div style="font-size:0.85rem; color:var(--text-secondary);">暂无待处理保鲜或漂移复核任务 🎉</div>';
        if (reviewEmptyEl) reviewEmptyEl.style.display = 'block';
        if (reviewDetailEl) reviewDetailEl.style.display = 'none';
        return;
      }
      reviewListEl.innerHTML = reviewsCache.map((t, idx) => `
        <button type="button" class="gov-doc-item" data-rev-idx="${idx}">
          <div style="display:flex; justify-content:space-between; align-items:center; margin-bottom:0.2rem;">
            <strong style="font-size:0.86rem;">任务 #${t.id}</strong>
            ${statusBadgeHTML(t.trigger_type === 'expiry' ? 'stale' : 'needs_review')}
          </div>
          <div style="font-size:0.76rem; color:var(--text-secondary); font-family:monospace; overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">
            ${API.escapeHTML(t.trigger_repo_id || t.doc_id)}
          </div>
          <div style="font-size:0.74rem; color:var(--text-secondary); margin-top:0.15rem;">
            触发类型: ${API.escapeHTML(t.trigger_type || '-')} · ${API.formatDate(t.created_at)}
          </div>
        </button>
      `).join('');

      reviewListEl.querySelectorAll('.gov-doc-item').forEach(btn => {
        btn.addEventListener('click', () => {
          reviewListEl.querySelectorAll('.gov-doc-item').forEach(el => el.classList.remove('active'));
          btn.classList.add('active');
          const task = reviewsCache[parseInt(btn.getAttribute('data-rev-idx'), 10)];
          if (task) selectReviewTask(task);
        });
      });
    } catch (err) {
      showAlert(`加载复核任务失败: ${err.message}`, 'error');
    }
  }

  document.getElementById('govRefreshReviewsBtn')?.addEventListener('click', loadReviewTasks);

  document.getElementById('govConfirmFreshBtn')?.addEventListener('click', async () => {
    if (!selectedReviewTask) return;
    const btn = document.getElementById('govConfirmFreshBtn');
    btn.disabled = true;
    try {
      const res = await API.confirmStaticReviewTask(selectedReviewTask.id);
      showAlert(`✅ 已确认保鲜 (last_reviewed_at: ${res.last_reviewed_at || '-'})！`);
      selectedReviewTask = null;
      selectedReviewDoc = null;
      if (reviewDetailEl) reviewDetailEl.style.display = 'none';
      if (reviewEmptyEl) reviewEmptyEl.style.display = 'block';
      await loadReviewTasks();
      await loadStaticDocs();
    } catch (err) {
      showAlert(`确认保鲜失败: ${err.message}`, 'error');
    } finally {
      btn.disabled = false;
    }
  });

  document.getElementById('govSuggestDraftBtn')?.addEventListener('click', async () => {
    if (!selectedReviewTask) return;
    const btn = document.getElementById('govSuggestDraftBtn');
    btn.disabled = true;
    btn.textContent = '🤖 生成中...';
    try {
      const res = await API.suggestStaticReviewDraft(selectedReviewTask.id);
      const box = document.getElementById('govReviewSuggestionBox');
      const textEl = document.getElementById('govReviewSuggestionText');
      if (box) box.style.display = 'block';
      if (textEl) textEl.textContent = res.suggestion || '(无建议内容)';
    } catch (err) {
      showAlert(`生成修订建议失败: ${err.message}`, 'error');
    } finally {
      btn.disabled = false;
      btn.textContent = '🤖 生成修订建议草稿';
    }
  });

  document.getElementById('govLoadToEditorBtn')?.addEventListener('click', async () => {
    if (!selectedReviewDoc) {
      showAlert('当前文档信息尚未加载完成', 'error');
      return;
    }
    switchTab('assets');
    if (scopeTypeEl) scopeTypeEl.value = selectedReviewDoc.scope_type || 'global';
    renderScopeTargets(selectedReviewDoc.scope_id);
    await loadDocIntoEditor(selectedReviewDoc.scope_type, selectedReviewDoc.scope_id, selectedReviewDoc.rel_path);
    showAlert('已将文档载入编辑器，修订后点击发布即可更新静态仓');
  });

  // =========================================================================
  // TAB 3: 审校发布队列
  // =========================================================================
  const changesListEl = document.getElementById('govChangesList');
  const changeStatusFilterEl = document.getElementById('govChangeStatusFilter');
  const pendingChangesBadge = document.getElementById('govPendingChangesBadge');

  async function loadChangeRequests() {
    const status = changeStatusFilterEl ? changeStatusFilterEl.value : 'pending';
    try {
      const res = await API.listStaticChangeRequests({ status });
      const changes = res.changes || [];
      if (status === 'pending' && pendingChangesBadge) {
        pendingChangesBadge.textContent = String(changes.length);
      }
      if (!changesListEl) return;
      if (!changes.length) {
        changesListEl.innerHTML = '<div style="font-size:0.85rem; color:var(--text-secondary);">当前筛选条件下暂无变更请求。</div>';
        return;
      }

      changesListEl.innerHTML = changes.map(cr => {
        const files = parseJSONArray(cr.files_json);
        const canReview = cr.status === 'pending' && canDirectPublish(cr.scope_type, cr.scope_id);
        const filesPreview = files.map(f => {
          const snippet = (f.content || '').slice(0, 600);
          return `<div style="margin-top:0.45rem; border:1px solid var(--border-color); border-radius:6px; padding:0.5rem; background:var(--bg-primary);">
            <div style="font-size:0.78rem; font-family:monospace; color:#c4b5fd; margin-bottom:0.25rem;">
              [${API.escapeHTML(f.action || 'upsert')}] ${API.escapeHTML(f.rel_path)}
            </div>
            <pre style="margin:0; font-size:0.76rem; white-space:pre-wrap; word-break:break-word; color:#cbd5e1; max-height:160px; overflow-y:auto;">${API.escapeHTML(snippet)}${(f.content || '').length > 600 ? '\n...(已截断)' : ''}</pre>
          </div>`;
        }).join('');

        return `
          <div class="gov-card">
            <div style="display:flex; justify-content:space-between; align-items:center; flex-wrap:wrap; gap:0.5rem;">
              <div>
                <strong>#${cr.id} ${API.escapeHTML(cr.title || '静态知识变更')}</strong>
                ${statusBadgeHTML(cr.status)}
              </div>
              <span style="font-size:0.78rem; color:var(--text-secondary);">
                作用域: <code>${API.escapeHTML(cr.scope_type)}/${API.escapeHTML(cr.scope_id)}</code> · 提交人: ${API.escapeHTML(cr.submitter)} · ${API.formatDate(cr.created_at)}
              </span>
            </div>
            <div style="font-size:0.8rem; color:var(--text-secondary); margin-top:0.35rem;">
              Commit Message: <code>${API.escapeHTML(cr.commit_message || '-')}</code>
              ${cr.published_commit_sha ? ` · SHA: <code>${API.escapeHTML(cr.published_commit_sha)}</code>` : ''}
              ${cr.reviewer ? ` · 审校人: ${API.escapeHTML(cr.reviewer)}` : ''}
              ${cr.review_comment ? ` · 意见: ${API.escapeHTML(cr.review_comment)}` : ''}
            </div>
            ${filesPreview}
            ${canReview ? `
              <div style="display:flex; align-items:center; gap:0.5rem; margin-top:0.75rem; flex-wrap:wrap;">
                <input type="text" class="gov-input gov-cr-comment" data-cr-id="${cr.id}" placeholder="审校意见（可选）" style="flex:1; min-width:200px;">
                <button type="button" class="btn btn-primary btn-sm gov-cr-approve" data-cr-id="${cr.id}">✅ 批准并提交静态仓</button>
                <button type="button" class="btn btn-secondary btn-sm gov-cr-reject" data-cr-id="${cr.id}" style="color:#f87171;">❌ 驳回</button>
              </div>
            ` : ''}
          </div>
        `;
      }).join('');

      changesListEl.querySelectorAll('.gov-cr-approve').forEach(btn => {
        btn.addEventListener('click', async () => {
          const id = btn.getAttribute('data-cr-id');
          const comment = changesListEl.querySelector(`.gov-cr-comment[data-cr-id="${id}"]`)?.value.trim() || '';
          btn.disabled = true;
          try {
            const res = await API.approveStaticChangeRequest(id, comment);
            showAlert(`✅ 变更 #${id} 已批准并提交静态仓 (SHA: ${(res.commit_sha || '').slice(0, 8)})！`);
            await loadChangeRequests();
            await loadStaticDocs();
          } catch (err) {
            showAlert(`批准失败: ${err.message}`, 'error');
            btn.disabled = false;
          }
        });
      });

      changesListEl.querySelectorAll('.gov-cr-reject').forEach(btn => {
        btn.addEventListener('click', async () => {
          const id = btn.getAttribute('data-cr-id');
          const comment = changesListEl.querySelector(`.gov-cr-comment[data-cr-id="${id}"]`)?.value.trim() || '';
          btn.disabled = true;
          try {
            await API.rejectStaticChangeRequest(id, comment);
            showAlert(`已驳回变更 #${id}`);
            await loadChangeRequests();
          } catch (err) {
            showAlert(`驳回失败: ${err.message}`, 'error');
            btn.disabled = false;
          }
        });
      });
    } catch (err) {
      showAlert(`加载审校队列失败: ${err.message}`, 'error');
    }
  }

  changeStatusFilterEl?.addEventListener('change', loadChangeRequests);
  document.getElementById('govRefreshChangesBtn')?.addEventListener('click', loadChangeRequests);

  // =========================================================================
  // Bootstrap
  // =========================================================================
  try {
    const [reposRes, projsRes] = await Promise.all([
      API.getRepos().catch(() => []),
      API.getProjects().catch(() => [])
    ]);
    allRepos = Array.isArray(reposRes) ? reposRes : (reposRes.repos || []);
    allProjects = Array.isArray(projsRes) ? projsRes : (projsRes.projects || []);
  } catch (_) {}

  document.getElementById('govOwner').value = currentUser.username || currentUser.user_id || '';
  renderScopeTargets();
  loadReviewTasks();
  loadChangeRequests();
});
