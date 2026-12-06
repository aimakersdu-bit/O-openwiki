package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
	"github.com/openwiki/orchestrator/internal/knowledge"
	"github.com/openwiki/orchestrator/internal/scheduler"
)

// SetKnowledgeGovernance attaches the dual-state knowledge governance managers to the API server.
func (s *Server) SetKnowledgeGovernance(
	gitOps *knowledge.StaticGitOpsManager,
	dynPub *knowledge.DynamicGitPublisher,
	drift *knowledge.DriftTriggerEngine,
) {
	s.staticGitOps = gitOps
	s.dynamicPublisher = dynPub
	s.driftEngine = drift
}

func writeJSONStatus(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// canDirectlyPublishStatic reports whether authCtx may publish directly to the static Git repo
// for the given scopeType and targetDomain without creating a pending change request.
func canDirectlyPublishStatic(authCtx *AuthContext, scopeType, targetDomain string) bool {
	if authCtx == nil {
		return false
	}
	if isSuperAdminRole(authCtx.Role) {
		return true
	}
	if authCtx.Role != "group_leader" {
		return false
	}
	if strings.TrimSpace(scopeType) == "global" {
		return false
	}
	domain := strings.TrimSpace(targetDomain)
	if domain == "" {
		return false
	}
	for _, d := range authCtx.AuthorizedDomains {
		if strings.EqualFold(strings.TrimSpace(d), domain) {
			return true
		}
	}
	return false
}

// verifyWebhookSignature validates incoming GitLab (X-Gitlab-Token) or GitHub/Gitea (X-Hub-Signature-256)
// webhook requests against the configured secret.
func verifyWebhookSignature(r *http.Request, body []byte, secret string) bool {
	trimmedSecret := strings.TrimSpace(secret)
	if trimmedSecret == "" {
		return true
	}
	if token := strings.TrimSpace(r.Header.Get("X-Gitlab-Token")); token != "" {
		return hmac.Equal([]byte(token), []byte(trimmedSecret))
	}
	if hubSig := strings.TrimSpace(r.Header.Get("X-Hub-Signature-256")); hubSig != "" {
		const prefix = "sha256="
		if !strings.HasPrefix(strings.ToLower(hubSig), prefix) {
			return false
		}
		mac := hmac.New(sha256.New, []byte(trimmedSecret))
		mac.Write(body)
		expected := prefix + hex.EncodeToString(mac.Sum(nil))
		return hmac.Equal([]byte(strings.ToLower(hubSig)), []byte(expected))
	}
	return false
}

func maskKnowledgeConfig(cfg db.KnowledgeReposConfig) db.KnowledgeReposConfig {
	if strings.TrimSpace(cfg.WebhookSecret) != "" {
		cfg.WebhookSecret = "***"
	}
	return cfg
}

func (s *Server) resolveScopeDomain(database *db.DB, scopeType, scopeID string) string {
	if database == nil {
		return ""
	}
	switch strings.TrimSpace(scopeType) {
	case "repo":
		if repo, err := database.GetRepo(scopeID); err == nil && repo != nil {
			return strings.TrimSpace(repo.BusinessDomain)
		}
	case "project":
		if proj, err := database.GetProject(scopeID); err == nil && proj != nil {
			return strings.TrimSpace(proj.BusinessDomain)
		}
	}
	return ""
}

// ReconcileStaticKnowledgeIndex scans static-hub and synchronizes static_knowledge_docs in DB.
func (s *Server) ReconcileStaticKnowledgeIndex(headSHA string) (int, error) {
	if s.staticGitOps == nil {
		return 0, errors.New("static gitops manager not configured")
	}
	database := s.getDB()
	if database == nil {
		return 0, errors.New("database unavailable")
	}
	docs, err := s.staticGitOps.ScanAllDocs()
	if err != nil {
		return 0, err
	}
	validIDs := make(map[string]bool, len(docs))
	for _, d := range docs {
		watchReposJSON, _ := json.Marshal(d.Frontmatter.WatchRepos)
		watchPathsJSON, _ := json.Marshal(d.Frontmatter.WatchPaths)
		watchDynamicJSON := "false"
		if d.Frontmatter.WatchDynamicDocs {
			watchDynamicJSON = "true"
		}
		commitSHA := d.CommitSHA
		if commitSHA == "" {
			commitSHA = headSHA
		}
		rec := &db.StaticKnowledgeDoc{
			ID:                   d.DocID,
			ScopeType:            d.ScopeType,
			ScopeID:              d.ScopeID,
			RelPath:              d.RelPath,
			Title:                d.Frontmatter.Title,
			Owner:                d.Frontmatter.Owner,
			Status:               d.Frontmatter.Status,
			ReviewCycleDays:      d.Frontmatter.ReviewCycleDays,
			LastReviewedAt:       d.Frontmatter.LastReviewedAt,
			WatchMode:            d.Frontmatter.WatchMode,
			WatchReposJSON:       string(watchReposJSON),
			WatchPathsJSON:       string(watchPathsJSON),
			WatchDynamicDocsJSON: watchDynamicJSON,
			GitCommitSHA:         commitSHA,
		}
		if err := database.UpsertStaticKnowledgeDoc(rec); err != nil {
			return 0, err
		}
		validIDs[d.DocID] = true
	}
	if _, err := database.DeleteStaticDocsNotInSet(validIDs); err != nil {
		return 0, err
	}
	if strings.TrimSpace(headSHA) != "" {
		_ = database.UpdateStaticKnowledgeSyncStatus(headSHA)
	}
	return len(docs), nil
}

func (s *Server) triggerKnowledgeOnlyForScopes(scopes []knowledge.ScopeRef) {
	if len(scopes) == 0 {
		return
	}
	database := s.getDB()
	if database == nil {
		return
	}

	repoSet := make(map[string]bool)
	projectSet := make(map[string]bool)
	includeAll := false

	for _, sc := range scopes {
		switch sc.ScopeType {
		case "global":
			includeAll = true
		case "repo":
			if strings.TrimSpace(sc.ScopeID) != "" {
				repoSet[sc.ScopeID] = true
			}
		case "project":
			if strings.TrimSpace(sc.ScopeID) != "" {
				projectSet[sc.ScopeID] = true
			}
		}
	}

	if includeAll {
		if repos, err := database.ListRepos(); err == nil {
			for _, r := range repos {
				repoSet[r.ID] = true
			}
		}
		if projs, err := database.ListProjects(); err == nil {
			for _, p := range projs {
				projectSet[p.ID] = true
			}
		}
	}

	if len(repoSet) > 0 && s.scheduler != nil && s.scheduler.GetBuilder() != nil {
		builder := s.scheduler.GetBuilder()
		repoIDs := make([]string, 0, len(repoSet))
		for id := range repoSet {
			repoIDs = append(repoIDs, id)
		}
		if linkedProjects, err := database.GetProjectIDsByRepoIDs(repoIDs); err == nil {
			for _, pid := range linkedProjects {
				projectSet[pid] = true
			}
		}
		go func(ids []string) {
			for _, repoID := range ids {
				repo, err := database.GetRepo(repoID)
				if err != nil || repo == nil || strings.TrimSpace(repo.LocalPath) == "" {
					continue
				}
				res := builder.BuildRepoWithModeCtx(context.Background(), 0, repo.ID, repo.LocalPath, repo.WikiDir, scheduler.BuildModeKnowledgeOnly)
				if !res.Success {
					log.Printf("[knowledge] BuildModeKnowledgeOnly for repo %s failed: %s", repo.ID, res.Error)
				}
				_ = database.MarkProjectsDigestDirtyByRepo(repo.ID)
			}
		}(repoIDs)
	}

	if len(projectSet) > 0 {
		pids := make([]string, 0, len(projectSet))
		for pid := range projectSet {
			pids = append(pids, pid)
		}
		s.enqueueProjectBuilds(pids)
	}
}

// handleKnowledgeReposConfig handles GET and PUT /api/knowledge/repos-config.
func (s *Server) handleKnowledgeReposConfig(w http.ResponseWriter, r *http.Request) {
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}

	switch r.Method {
	case http.MethodGet:
		cfg, err := database.GetKnowledgeReposConfig()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSONStatus(w, http.StatusOK, maskKnowledgeConfig(*cfg))

	case http.MethodPut:
		authCtx := GetAuthContext(r)
		if authCtx == nil || !isSuperAdminRole(authCtx.Role) {
			writeJSONError(w, http.StatusForbidden, "仅超级管理员可修改知识库 Git 仓库配置")
			return
		}
		var req db.KnowledgeReposConfig
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid json: %v", err))
			return
		}
		if strings.TrimSpace(req.WebhookSecret) == "***" {
			if existing, err := database.GetKnowledgeReposConfig(); err == nil && existing != nil {
				req.WebhookSecret = existing.WebhookSecret
			} else {
				req.WebhookSecret = ""
			}
		}
		if err := database.SaveKnowledgeReposConfig(req); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if s.dynamicPublisher != nil {
			s.dynamicPublisher.Configure(req.DynamicEnabled, req.DynamicGitURL, req.DynamicBranch)
		}
		saved, err := database.GetKnowledgeReposConfig()
		if err != nil {
			writeJSONStatus(w, http.StatusOK, maskKnowledgeConfig(req))
			return
		}
		writeJSONStatus(w, http.StatusOK, maskKnowledgeConfig(*saved))

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleKnowledgeReposConfigTest handles POST /api/knowledge/repos-config/test.
func (s *Server) handleKnowledgeReposConfigTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	authCtx := GetAuthContext(r)
	if authCtx == nil || !isSuperAdminRole(authCtx.Role) {
		writeJSONError(w, http.StatusForbidden, "仅超级管理员可测试知识库 Git 连接")
		return
	}
	var req struct {
		GitURL string `json:"git_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid json: %v", err))
		return
	}
	gitURL := strings.TrimSpace(req.GitURL)
	if gitURL == "" {
		writeJSONError(w, http.StatusBadRequest, "git_url is required")
		return
	}
	creds, _ := s.resolveGitCredentialsWithMeta()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := scheduler.TestGitConnection(ctx, gitURL, creds); err != nil {
		writeJSONStatus(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "连接成功",
	})
}

// handleKnowledgeStaticSync handles POST /api/knowledge/static/sync.
func (s *Server) handleKnowledgeStaticSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	authCtx := GetAuthContext(r)
	if authCtx == nil || (!isSuperAdminRole(authCtx.Role) && authCtx.Role != "group_leader") {
		writeJSONError(w, http.StatusForbidden, "需要管理员或组长权限")
		return
	}
	if s.staticGitOps == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "static gitops manager not configured")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	cfg, err := database.GetKnowledgeReposConfig()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if strings.TrimSpace(cfg.StaticGitURL) == "" {
		writeJSONError(w, http.StatusBadRequest, "static_git_url is not configured")
		return
	}
	syncRes, err := s.staticGitOps.SyncFromRemote(cfg.StaticGitURL, cfg.StaticBranch, "")
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("sync failed: %v", err))
		return
	}
	indexedCount, err := s.ReconcileStaticKnowledgeIndex(syncRes.AfterSHA)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("reconcile index failed: %v", err))
		return
	}
	s.triggerKnowledgeOnlyForScopes(syncRes.ImpactedScopes)
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"sync":         syncRes,
		"indexed_docs": indexedCount,
	})
}

// handleKnowledgeStaticWebhook handles POST /api/knowledge/static/webhook.
func (s *Server) handleKnowledgeStaticWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.staticGitOps == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "static gitops manager not configured")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	cfg, err := database.GetKnowledgeReposConfig()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !verifyWebhookSignature(r, body, cfg.WebhookSecret) {
		writeJSONError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}
	if strings.TrimSpace(cfg.StaticGitURL) == "" {
		writeJSONError(w, http.StatusBadRequest, "static_git_url is not configured")
		return
	}

	var payload struct {
		After       string `json:"after"`
		CheckoutSHA string `json:"checkout_sha"`
	}
	_ = json.Unmarshal(body, &payload)
	afterSHA := strings.TrimSpace(payload.After)
	if afterSHA == "" {
		afterSHA = strings.TrimSpace(payload.CheckoutSHA)
	}

	syncRes, err := s.staticGitOps.SyncFromRemote(cfg.StaticGitURL, cfg.StaticBranch, afterSHA)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("sync failed: %v", err))
		return
	}
	if syncRes.SkippedSelfPush {
		writeJSONStatus(w, http.StatusOK, map[string]any{
			"status":    "skipped",
			"reason":    "self_push",
			"after_sha": syncRes.AfterSHA,
		})
		return
	}

	indexedCount, err := s.ReconcileStaticKnowledgeIndex(syncRes.AfterSHA)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("reconcile index failed: %v", err))
		return
	}
	s.triggerKnowledgeOnlyForScopes(syncRes.ImpactedScopes)
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"status":       "synced",
		"sync":         syncRes,
		"indexed_docs": indexedCount,
	})
}

// handleKnowledgeStaticDocs handles GET /api/knowledge/static/docs.
func (s *Server) handleKnowledgeStaticDocs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	q := r.URL.Query()
	docs, err := database.ListStaticKnowledgeDocs(q.Get("scope_type"), q.Get("scope_id"), q.Get("status"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if docs == nil {
		docs = []db.StaticKnowledgeDoc{}
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{"docs": docs})
}

// handleKnowledgeStaticDoc handles GET /api/knowledge/static/doc.
func (s *Server) handleKnowledgeStaticDoc(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	q := r.URL.Query()
	docID := strings.TrimSpace(q.Get("id"))
	if docID == "" && q.Get("scope_type") != "" && q.Get("rel_path") != "" {
		scopeID := q.Get("scope_id")
		if q.Get("scope_type") == "global" && scopeID == "" {
			scopeID = "global"
		}
		docID = knowledge.ComputeDocID(q.Get("scope_type"), scopeID, q.Get("rel_path"))
	}
	if docID == "" {
		writeJSONError(w, http.StatusBadRequest, "id (or scope_type + rel_path) is required")
		return
	}
	doc, err := database.GetStaticKnowledgeDoc(docID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if doc == nil {
		writeJSONError(w, http.StatusNotFound, "static knowledge doc not found")
		return
	}

	var content string
	var fm knowledge.StaticFrontmatter
	if s.staticGitOps != nil {
		if raw, parsedFM, readErr := s.staticGitOps.ReadDoc(doc.ScopeType, doc.ScopeID, doc.RelPath); readErr == nil {
			content = raw
			fm = parsedFM
		}
	}

	tasks, _ := database.ListStaticReviewTasks("open", doc.ScopeType, doc.ScopeID)
	var docTasks []db.StaticReviewTask
	for _, t := range tasks {
		if t.DocID == doc.ID {
			docTasks = append(docTasks, t)
		}
	}
	if docTasks == nil {
		docTasks = []db.StaticReviewTask{}
	}

	writeJSONStatus(w, http.StatusOK, map[string]any{
		"doc":               doc,
		"content":           content,
		"frontmatter":       fm,
		"open_review_tasks": docTasks,
	})
}

// handleKnowledgeStaticPublish handles POST /api/knowledge/static/publish.
func (s *Server) handleKnowledgeStaticPublish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}

	var req struct {
		ScopeType     string                 `json:"scope_type"`
		ScopeID       string                 `json:"scope_id"`
		Title         string                 `json:"title"`
		CommitMessage string                 `json:"commit_message"`
		Files         []knowledge.FileChange `json:"files"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid json: %v", err))
		return
	}
	if req.ScopeType == "global" && strings.TrimSpace(req.ScopeID) == "" {
		req.ScopeID = "global"
	}
	if _, err := knowledge.ScopeRootRel(req.ScopeType, req.ScopeID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Files) == 0 {
		writeJSONError(w, http.StatusBadRequest, "files must not be empty")
		return
	}
	if len(req.Files) > knowledge.MaxBatchUploadFiles {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("batch exceeds maximum of %d files", knowledge.MaxBatchUploadFiles))
		return
	}
	for i := range req.Files {
		cleanRel, err := knowledge.SanitizeRelPath(req.Files[i].RelPath)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid rel_path %q: %v", req.Files[i].RelPath, err))
			return
		}
		req.Files[i].RelPath = cleanRel
		action := strings.ToLower(strings.TrimSpace(req.Files[i].Action))
		if action != "delete" && len(req.Files[i].Content) > knowledge.MaxSingleUploadBytes {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("file %q exceeds maximum size of %d bytes", cleanRel, knowledge.MaxSingleUploadBytes))
			return
		}
	}

	authCtx := GetAuthContext(r)
	author := "system"
	if authCtx != nil && strings.TrimSpace(authCtx.User) != "" {
		author = authCtx.User
	}
	commitMsg := strings.TrimSpace(req.CommitMessage)
	if commitMsg == "" {
		commitMsg = fmt.Sprintf("docs(knowledge): update %s/%s", req.ScopeType, req.ScopeID)
	}

	targetDomain := s.resolveScopeDomain(database, req.ScopeType, req.ScopeID)
	if canDirectlyPublishStatic(authCtx, req.ScopeType, targetDomain) {
		if s.staticGitOps == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "static gitops manager not configured")
			return
		}
		cfg, err := database.GetKnowledgeReposConfig()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if strings.TrimSpace(cfg.StaticGitURL) == "" {
			writeJSONError(w, http.StatusBadRequest, "static_git_url is not configured")
			return
		}
		pubRes, err := s.staticGitOps.PublishFiles(cfg.StaticGitURL, cfg.StaticBranch, req.ScopeType, req.ScopeID, req.Files, commitMsg, author)
		if err != nil {
			if errors.Is(err, scheduler.ErrGitRebaseConflict) {
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			}
			writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("publish failed: %v", err))
			return
		}
		_, _ = s.ReconcileStaticKnowledgeIndex(pubRes.CommitSHA)
		s.triggerKnowledgeOnlyForScopes([]knowledge.ScopeRef{{ScopeType: req.ScopeType, ScopeID: req.ScopeID}})
		writeJSONStatus(w, http.StatusOK, map[string]any{
			"status":        "published",
			"commit_sha":    pubRes.CommitSHA,
			"files_changed": pubRes.FilesChanged,
		})
		return
	}

	filesJSON, err := json.Marshal(req.Files)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = fmt.Sprintf("Update %s (%d files)", req.Files[0].RelPath, len(req.Files))
	}
	cr := &db.StaticChangeRequest{
		ScopeType:     req.ScopeType,
		ScopeID:       req.ScopeID,
		Title:         title,
		Submitter:     author,
		FilesJSON:     string(filesJSON),
		CommitMessage: commitMsg,
		Status:        "pending",
	}
	id, err := database.CreateStaticChangeRequest(cr)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSONStatus(w, http.StatusAccepted, map[string]any{
		"status":            "pending_review",
		"change_request_id": id,
	})
}

// handleKnowledgeStaticChanges handles GET /api/knowledge/static/changes.
func (s *Server) handleKnowledgeStaticChanges(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	q := r.URL.Query()
	reqs, err := database.ListStaticChangeRequests(q.Get("status"), q.Get("scope_type"), q.Get("scope_id"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if reqs == nil {
		reqs = []db.StaticChangeRequest{}
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{"changes": reqs})
}

func parseIDAndAction(urlPath, prefix string) (int64, string, bool) {
	rest := strings.TrimPrefix(urlPath, prefix)
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 {
		return 0, "", false
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		return 0, "", false
	}
	return id, parts[1], true
}

// handleKnowledgeStaticChangeAction handles POST /api/knowledge/static/changes/{id}/approve and /reject.
func (s *Server) handleKnowledgeStaticChangeAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, action, ok := parseIDAndAction(r.URL.Path, "/api/knowledge/static/changes/")
	if !ok || (action != "approve" && action != "reject") {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	cr, err := database.GetStaticChangeRequest(id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cr == nil {
		writeJSONError(w, http.StatusNotFound, "change request not found")
		return
	}
	if cr.Status != "pending" {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("change request is already %s", cr.Status))
		return
	}

	authCtx := GetAuthContext(r)
	targetDomain := s.resolveScopeDomain(database, cr.ScopeType, cr.ScopeID)
	if !canDirectlyPublishStatic(authCtx, cr.ScopeType, targetDomain) {
		writeJSONError(w, http.StatusForbidden, "无权审批该域的静态知识变更请求")
		return
	}

	var reqBody struct {
		Comment string `json:"comment"`
	}
	_ = json.NewDecoder(r.Body).Decode(&reqBody)
	reviewer := "system"
	if authCtx != nil && strings.TrimSpace(authCtx.User) != "" {
		reviewer = authCtx.User
	}

	if action == "reject" {
		if err := database.UpdateStaticChangeRequestStatus(id, "rejected", reviewer, reqBody.Comment, ""); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSONStatus(w, http.StatusOK, map[string]any{"status": "rejected"})
		return
	}

	if s.staticGitOps == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "static gitops manager not configured")
		return
	}
	cfg, err := database.GetKnowledgeReposConfig()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if strings.TrimSpace(cfg.StaticGitURL) == "" {
		writeJSONError(w, http.StatusBadRequest, "static_git_url is not configured")
		return
	}
	var files []knowledge.FileChange
	if err := json.Unmarshal([]byte(cr.FilesJSON), &files); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("invalid stored files_json: %v", err))
		return
	}
	commitMsg := strings.TrimSpace(cr.CommitMessage)
	if commitMsg == "" {
		commitMsg = fmt.Sprintf("docs(knowledge): approve change #%d", id)
	}
	pubRes, err := s.staticGitOps.PublishFiles(cfg.StaticGitURL, cfg.StaticBranch, cr.ScopeType, cr.ScopeID, files, commitMsg, cr.Submitter)
	if err != nil {
		if errors.Is(err, scheduler.ErrGitRebaseConflict) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("publish failed: %v", err))
		return
	}
	if err := database.UpdateStaticChangeRequestStatus(id, "approved", reviewer, reqBody.Comment, pubRes.CommitSHA); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.ReconcileStaticKnowledgeIndex(pubRes.CommitSHA)
	s.triggerKnowledgeOnlyForScopes([]knowledge.ScopeRef{{ScopeType: cr.ScopeType, ScopeID: cr.ScopeID}})
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"status":     "approved",
		"commit_sha": pubRes.CommitSHA,
	})
}

// handleKnowledgeStaticReviews handles GET /api/knowledge/static/reviews.
func (s *Server) handleKnowledgeStaticReviews(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	q := r.URL.Query()
	tasks, err := database.ListStaticReviewTasks(q.Get("state"), q.Get("scope_type"), q.Get("scope_id"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tasks == nil {
		tasks = []db.StaticReviewTask{}
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{"reviews": tasks})
}

// handleKnowledgeStaticReviewAction handles POST /api/knowledge/static/reviews/{id}/confirm and /suggest.
func (s *Server) handleKnowledgeStaticReviewAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, action, ok := parseIDAndAction(r.URL.Path, "/api/knowledge/static/reviews/")
	if !ok || (action != "confirm" && action != "suggest") {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	task, err := database.GetStaticReviewTask(id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if task == nil {
		writeJSONError(w, http.StatusNotFound, "review task not found")
		return
	}
	doc, err := database.GetStaticKnowledgeDoc(task.DocID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if doc == nil {
		writeJSONError(w, http.StatusNotFound, "static knowledge doc not found")
		return
	}

	if action == "suggest" {
		s.handleKnowledgeStaticReviewSuggest(w, r, task, doc)
		return
	}

	// confirm action
	authCtx := GetAuthContext(r)
	reviewer := "system"
	if authCtx != nil && strings.TrimSpace(authCtx.User) != "" {
		reviewer = authCtx.User
	}
	targetDomain := s.resolveScopeDomain(database, doc.ScopeType, doc.ScopeID)
	if !canDirectlyPublishStatic(authCtx, doc.ScopeType, targetDomain) {
		writeJSONError(w, http.StatusForbidden, "无权确认该域的文档复核")
		return
	}
	if s.staticGitOps == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "static gitops manager not configured")
		return
	}
	cfg, err := database.GetKnowledgeReposConfig()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if strings.TrimSpace(cfg.StaticGitURL) == "" {
		writeJSONError(w, http.StatusBadRequest, "static_git_url is not configured")
		return
	}
	raw, _, err := s.staticGitOps.ReadDoc(doc.ScopeType, doc.ScopeID, doc.RelPath)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("read doc failed: %v", err))
		return
	}
	today := time.Now().UTC().Format("2006-01-02")
	stamped := knowledge.StampReviewedAt(raw, path.Base(doc.RelPath), today, reviewer)
	commitMsg := fmt.Sprintf("chore(knowledge): confirm review for %s", doc.RelPath)
	pubRes, err := s.staticGitOps.PublishFiles(cfg.StaticGitURL, cfg.StaticBranch, doc.ScopeType, doc.ScopeID, []knowledge.FileChange{
		{RelPath: doc.RelPath, Content: stamped, Action: "upsert"},
	}, commitMsg, reviewer)
	if err != nil {
		if errors.Is(err, scheduler.ErrGitRebaseConflict) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("publish failed: %v", err))
		return
	}
	if err := database.ResolveStaticReviewTask(id, "resolved", reviewer); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := database.UpdateStaticKnowledgeDocStatus(doc.ID, "approved", today); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = s.ReconcileStaticKnowledgeIndex(pubRes.CommitSHA)
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"status":           "confirmed",
		"commit_sha":       pubRes.CommitSHA,
		"last_reviewed_at": today,
	})
}

func (s *Server) handleKnowledgeStaticReviewSuggest(w http.ResponseWriter, r *http.Request, task *db.StaticReviewTask, doc *db.StaticKnowledgeDoc) {
	var rawDoc string
	if s.staticGitOps != nil {
		rawDoc, _, _ = s.staticGitOps.ReadDoc(doc.ScopeType, doc.ScopeID, doc.RelPath)
	}

	if s.config != nil && strings.TrimSpace(s.config.OpenAIUpstreamURL) != "" && strings.TrimSpace(s.config.OpenwikiAPIKey) != "" {
		if suggestion, err := s.callLLMForReviewSuggestion(r.Context(), task, doc, rawDoc); err == nil && strings.TrimSpace(suggestion) != "" {
			writeJSONStatus(w, http.StatusOK, map[string]any{
				"suggestion": suggestion,
				"source":     "llm",
			})
			return
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "复核建议 (%s / %s):\n", doc.Title, doc.RelPath)
	fmt.Fprintf(&b, "- 触发类型: %s\n", task.TriggerType)
	if strings.TrimSpace(task.TriggerRepoID) != "" {
		fmt.Fprintf(&b, "- 关联仓库: %s (commit %s)\n", task.TriggerRepoID, task.TriggerCommit)
	}
	if strings.TrimSpace(task.ChangedFilesJSON) != "" && task.ChangedFilesJSON != "[]" {
		fmt.Fprintf(&b, "- 变更文件: %s\n", task.ChangedFilesJSON)
	}
	if strings.TrimSpace(task.DynamicDiffExcerpt) != "" {
		fmt.Fprintf(&b, "- 变更摘要:\n%s\n", task.DynamicDiffExcerpt)
	} else {
		b.WriteString("- 建议核对文档中的架构描述、接口契约与配置参数是否仍然有效。\n")
	}

	writeJSONStatus(w, http.StatusOK, map[string]any{
		"suggestion": b.String(),
		"source":     "fallback",
	})
}

func (s *Server) callLLMForReviewSuggestion(ctx context.Context, task *db.StaticReviewTask, doc *db.StaticKnowledgeDoc, rawDoc string) (string, error) {
	model := strings.TrimSpace(s.config.OpenwikiModel)
	if model == "" {
		model = "gpt-4o-mini"
	}
	endpoint := strings.TrimRight(strings.TrimSpace(s.config.OpenAIUpstreamURL), "/") + "/chat/completions"
	prompt := fmt.Sprintf("You are a technical documentation reviewer. Static doc %q (%s) was flagged for review (trigger=%s, repo=%s, changed_files=%s).\n\nDiff excerpt:\n%s\n\nCurrent doc:\n%s\n\nProvide concise, actionable update suggestions.",
		doc.Title, doc.RelPath, task.TriggerType, task.TriggerRepoID, task.ChangedFilesJSON, task.DynamicDiffExcerpt, db.TruncateDiffExcerpt(rawDoc, 8192))

	reqBody, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
		"temperature": 0.2,
	})
	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+s.config.OpenwikiAPIKey)

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("llm status %d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("empty choices")
	}
	return parsed.Choices[0].Message.Content, nil
}

// handleKnowledgeStaticMigrateLegacy handles POST /api/knowledge/static/migrate-legacy.
func (s *Server) handleKnowledgeStaticMigrateLegacy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	authCtx := GetAuthContext(r)
	if authCtx == nil || !isSuperAdminRole(authCtx.Role) {
		writeJSONError(w, http.StatusForbidden, "仅超级管理员可执行存量静态文档迁移")
		return
	}
	if s.staticGitOps == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "static gitops manager not configured")
		return
	}
	database := s.getDB()
	if database == nil {
		writeJSONError(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	cfg, err := database.GetKnowledgeReposConfig()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if strings.TrimSpace(cfg.StaticGitURL) == "" {
		writeJSONError(w, http.StatusBadRequest, "static_git_url is not configured")
		return
	}

	type scopeBatch struct {
		scopeType string
		scopeID   string
		files     []knowledge.FileChange
	}
	var batches []scopeBatch

	if repos, err := database.ListRepos(); err == nil {
		for _, repo := range repos {
			pages, err := database.ListRepoCustomPages(repo.ID)
			if err != nil {
				continue
			}
			var files []knowledge.FileChange
			for _, p := range pages {
				if p.Kind != db.CustomPageKindHumanStatic {
					continue
				}
				relPath, err := knowledge.SanitizeRelPath(p.DocPath)
				if err != nil {
					continue
				}
				fm := knowledge.StaticFrontmatter{
					Title:           p.Title,
					Owner:           p.Owner,
					Status:          "approved",
					ReviewCycleDays: p.ReviewCycleDays,
					LastReviewedAt:  p.ReviewedAt,
					WatchMode:       "auto",
				}
				content := knowledge.RenderFrontmatter(fm, p.StaticContent)
				files = append(files, knowledge.FileChange{
					RelPath: relPath,
					Content: content,
					Action:  "upsert",
				})
			}
			if len(files) > 0 {
				batches = append(batches, scopeBatch{scopeType: "repo", scopeID: repo.ID, files: files})
			}
		}
	}

	if projs, err := database.ListProjects(); err == nil {
		for _, proj := range projs {
			docs, err := database.ListProjectCustomDocs(proj.ID)
			if err != nil {
				continue
			}
			var files []knowledge.FileChange
			for _, d := range docs {
				relPath, err := knowledge.SanitizeRelPath(d.DocPath)
				if err != nil {
					continue
				}
				fm := knowledge.StaticFrontmatter{
					Title:           d.Title,
					Owner:           d.Owner,
					Status:          "approved",
					ReviewCycleDays: d.ReviewCycleDays,
					LastReviewedAt:  d.ReviewedAt,
					WatchMode:       "auto",
				}
				content := knowledge.RenderFrontmatter(fm, d.Content)
				files = append(files, knowledge.FileChange{
					RelPath: relPath,
					Content: content,
					Action:  "upsert",
				})
			}
			if len(files) > 0 {
				batches = append(batches, scopeBatch{scopeType: "project", scopeID: proj.ID, files: files})
			}
		}
	}

	totalFiles := 0
	var lastSHA string
	var impacted []knowledge.ScopeRef
	for _, b := range batches {
		msg := fmt.Sprintf("chore(knowledge): migrate legacy %s/%s static docs", b.scopeType, b.scopeID)
		res, err := s.staticGitOps.PublishFiles(cfg.StaticGitURL, cfg.StaticBranch, b.scopeType, b.scopeID, b.files, msg, authCtx.User)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("migrate %s/%s failed: %v", b.scopeType, b.scopeID, err))
			return
		}
		totalFiles += res.FilesChanged
		lastSHA = res.CommitSHA
		impacted = append(impacted, knowledge.ScopeRef{ScopeType: b.scopeType, ScopeID: b.scopeID})
	}

	if totalFiles > 0 {
		_, _ = s.ReconcileStaticKnowledgeIndex(lastSHA)
		s.triggerKnowledgeOnlyForScopes(impacted)
	}

	writeJSONStatus(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"migrated_files": totalFiles,
		"scopes":         len(batches),
		"commit_sha":     lastSHA,
	})
}
