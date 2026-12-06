package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/openwiki/orchestrator/internal/db"
	"github.com/openwiki/orchestrator/internal/scheduler"
)

type InstructionTemplate struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

var defaultInstructionTemplates = []InstructionTemplate{
	{
		ID:          "clearing-settlement",
		Name:        "清结算资金链路规范",
		Description: "聚焦资金流、账务分录、日终批处理与差错冲正机制",
		Content:     "请重点梳理以下内容：\n1. 核心资金交易链路与状态机流转（下单、扣款、入账、冲正、退款）；\n2. 账务分录表结构、幂等控制与并发锁机制；\n3. 日终批处理（T+1 对账、差错挂账、调账）调度入口与异常处理；\n4. 严禁输出任何密钥、Token、真实生产 IP 或内部账号信息。",
	},
	{
		ID:          "api-contracts",
		Name:        "对外接口与契约规范",
		Description: "聚焦 HTTP/RPC/MQ 契约、鉴权校验与错误码口径",
		Content:     "请重点梳理以下内容：\n1. 对外暴露的 HTTP/REST、Feign/gRPC 接口清单、核心入参/出参及签名鉴权机制；\n2. 生产与消费的 MQ Topic（Kafka/RocketMQ）消息体格式、重试与死信策略；\n3. 业务错误码体系与上下游超时/熔断降级配置。",
	},
	{
		ID:          "security-compliance",
		Name:        "安全合规与审计规范",
		Description: "聚焦认证授权、敏感数据脱敏、审计日志与越权防护",
		Content:     "请重点梳理以下内容：\n1. 认证方式（OAuth2/JWT/HMAC/Session）与 RBAC 细粒度权限拦截点；\n2. 敏感字段（身份证、银行卡、手机号、密钥）的加密存储与日志脱敏实现；\n3. 关键操作审计流水落库机制与防重放/防注入校验。",
	},
	{
		ID:          "ops-troubleshooting",
		Name:        "生产运维与排障指南",
		Description: "聚焦启动配置、健康检查、关键告警指标与常见故障定位",
		Content:     "请重点梳理以下内容：\n1. 服务启动依赖（MySQL/Redis/MQ/配置中心）与关键环境变量说明；\n2. 核心定时任务、线程池/连接池参数与熔断阈值；\n3. 高频异常日志特征、典型故障排查路径与应急降级开关。",
	},
}

func (s *Server) authorizeRepoAccess(w http.ResponseWriter, r *http.Request, repoID string) (*db.Repo, bool) {
	if strings.TrimSpace(repoID) == "" {
		http.Error(w, `{"error":"repo_id query parameter is required"}`, http.StatusBadRequest)
		return nil, false
	}
	database := s.getDB()
	if database == nil {
		http.Error(w, `{"error":"database unavailable"}`, http.StatusServiceUnavailable)
		return nil, false
	}
	repo, err := database.GetRepo(repoID)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"query repo failed: %s"}`, err.Error()), http.StatusInternalServerError)
		return nil, false
	}
	if repo == nil {
		http.Error(w, `{"error":"repository not found"}`, http.StatusNotFound)
		return nil, false
	}

	authCtx := GetAuthContext(r)
	if authCtx.Role == "super_admin" || authCtx.Role == "admin" {
		return repo, true
	}
	if authCtx.Role == "group_leader" && authCtx.IsDomainAuthorized(repo.BusinessDomain) {
		return repo, true
	}
	http.Error(w, fmt.Sprintf(`{"error":"Forbidden: not authorized for domain '%s'"}`, repo.BusinessDomain), http.StatusForbidden)
	return nil, false
}

// handleRepoInstructions serves GET/PUT /api/repos/instructions?repo_id=...
func (s *Server) handleRepoInstructions(w http.ResponseWriter, r *http.Request) {
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"repo_id":             repo.ID,
			"custom_instructions": repo.CustomInstructions,
			"templates":           defaultInstructionTemplates,
		})
	case http.MethodPut:
		var req struct {
			CustomInstructions string `json:"custom_instructions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid JSON payload"}`, http.StatusBadRequest)
			return
		}
		database := s.getDB()
		if err := database.UpdateRepoCustomInstructions(repo.ID, req.CustomInstructions); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"save instructions failed: %s"}`, err.Error()), http.StatusInternalServerError)
			return
		}
		if repo.LocalPath != "" {
			if _, gitErr := os.Stat(filepath.Join(repo.LocalPath, ".git")); gitErr == nil {
				wikiDir := repo.WikiDir
				if wikiDir == "" {
					wikiDir = filepath.Join(repo.LocalPath, "openwiki")
				}
				_ = scheduler.SyncRepoInstructionsBeforeBuild(repo.LocalPath, wikiDir, req.CustomInstructions)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":              "saved",
			"repo_id":             repo.ID,
			"custom_instructions": req.CustomInstructions,
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleRepoCustomPages serves GET/POST/DELETE /api/repos/custom-pages?repo_id=...&id=...
func (s *Server) handleRepoCustomPages(w http.ResponseWriter, r *http.Request) {
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}
	database := s.getDB()

	switch r.Method {
	case http.MethodGet:
		pages, err := database.ListRepoCustomPages(repo.ID)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"list custom pages failed: %s"}`, err.Error()), http.StatusInternalServerError)
			return
		}
		if pages == nil {
			pages = []db.RepoCustomPage{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pages)

	case http.MethodPost, http.MethodPut:
		var req db.RepoCustomPage
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid JSON payload"}`, http.StatusBadRequest)
			return
		}
		req.RepoID = repo.ID
		if strings.TrimSpace(req.Title) == "" {
			http.Error(w, `{"error":"title is required"}`, http.StatusBadRequest)
			return
		}
		if err := database.UpsertRepoCustomPage(&req); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(req)

	case http.MethodDelete:
		idStr := strings.TrimSpace(r.URL.Query().Get("id"))
		pageID, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || pageID <= 0 {
			http.Error(w, `{"error":"valid id query parameter is required"}`, http.StatusBadRequest)
			return
		}
		if err := database.DeleteRepoCustomPage(repo.ID, pageID); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"delete failed: %s"}`, err.Error()), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"deleted"}`))

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleRepoCustomPageGenerate serves POST /api/repos/custom-pages/generate?repo_id=...&id=...
func (s *Server) handleRepoCustomPageGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}
	idStr := strings.TrimSpace(r.URL.Query().Get("id"))
	pageID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || pageID <= 0 {
		http.Error(w, `{"error":"valid id query parameter is required"}`, http.StatusBadRequest)
		return
	}

	database := s.getDB()
	page, err := database.GetRepoCustomPage(repo.ID, pageID)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"query page failed: %s"}`, err.Error()), http.StatusInternalServerError)
		return
	}
	if page == nil {
		http.Error(w, `{"error":"custom page not found"}`, http.StatusNotFound)
		return
	}

	if s.scheduler == nil || s.scheduler.GetPipeline() == nil || s.scheduler.GetBuilder() == nil {
		http.Error(w, `{"error":"scheduler pipeline unavailable"}`, http.StatusServiceUnavailable)
		return
	}

	// Human static pages publish synchronously in ~1-2s via BuildModeKnowledgeOnly (0 LLM tokens)
	if page.Kind == db.CustomPageKindHumanStatic {
		res := s.scheduler.GetBuilder().BuildRepoWithModeCtx(r.Context(), 0, repo.ID, repo.LocalPath, repo.WikiDir, scheduler.BuildModeKnowledgeOnly)
		if !res.Success {
			http.Error(w, fmt.Sprintf(`{"error":"knowledge-only publish failed: %s"}`, res.Error), http.StatusInternalServerError)
			return
		}
		_ = database.MarkRepoCustomPageGenerated(repo.ID, page.ID)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     "published",
			"build_kind": "knowledge_only",
			"doc_path":   page.DocPath,
		})
		return
	}

	// Pre-flight check before launching async scoped AI build
	wikiDir := repo.WikiDir
	if wikiDir == "" {
		wikiDir = repo.LocalPath + "/openwiki"
	}
	if !s.scheduler.GetBuilder().IsWikiComplete(wikiDir) || scheduler.HasInterruptedInitRun(wikiDir) {
		http.Error(w, `{"error":"仓库尚未完成基础 Wiki 初始化（或存在中断的 init 任务），请先触发一次全量构建后再生成自定义 AI 专题页"}`, http.StatusConflict)
		return
	}

	pipe := s.scheduler.GetPipeline()
	go func(rCopy db.Repo, pCopy db.RepoCustomPage) {
		if _, gErr := pipe.ExecuteScopedPage(context.Background(), &rCopy, &pCopy); gErr != nil {
			if errors.Is(gErr, scheduler.ErrBuildAlreadyInProgress) || errors.Is(gErr, scheduler.ErrRepoNotInitializedForScopedUpdate) {
				logPrintf("scoped page %s/%s skipped: %v", rCopy.ID, pCopy.DocPath, gErr)
			} else {
				logPrintf("scoped page %s/%s failed: %v", rCopy.ID, pCopy.DocPath, gErr)
			}
		}
	}(*repo, *page)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "queued",
		"build_kind": "scoped_custom",
		"doc_path":   page.DocPath,
	})
}

// handleRepoCustomPageReview serves POST /api/repos/custom-pages/review?repo_id=...&id=...
func (s *Server) handleRepoCustomPageReview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}
	idStr := strings.TrimSpace(r.URL.Query().Get("id"))
	pageID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || pageID <= 0 {
		http.Error(w, `{"error":"valid id query parameter is required"}`, http.StatusBadRequest)
		return
	}
	if err := s.getDB().MarkRepoCustomPageReviewed(repo.ID, pageID); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"mark reviewed failed: %s"}`, err.Error()), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"reviewed"}`))
}

// handleRepoKnowledgeGit serves GET/PUT/POST /api/repos/knowledge-git?repo_id=...
func (s *Server) handleRepoKnowledgeGit(w http.ResponseWriter, r *http.Request) {
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"repo_id":           repo.ID,
			"knowledge_git_url": repo.KnowledgeGitURL,
			"knowledge_branch":  repo.KnowledgeBranch,
		})
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		KnowledgeGitURL string `json:"knowledge_git_url"`
		KnowledgeBranch string `json:"knowledge_branch"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	gitURL := strings.TrimSpace(req.KnowledgeGitURL)
	if gitURL == "" {
		gitURL = strings.TrimSpace(repo.KnowledgeGitURL)
	}
	branch := strings.TrimSpace(req.KnowledgeBranch)
	if branch == "" {
		branch = strings.TrimSpace(repo.KnowledgeBranch)
	}
	if branch == "" {
		branch = "main"
	}
	if gitURL == "" {
		http.Error(w, `{"error":"knowledge_git_url is required"}`, http.StatusBadRequest)
		return
	}
	if err := s.getDB().UpdateRepoKnowledgeGit(repo.ID, gitURL, branch); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"save failed: %v"}`, err), http.StatusInternalServerError)
		return
	}
	if repo.LocalPath == "" {
		http.Error(w, `{"error":"repository local_path is empty"}`, http.StatusBadRequest)
		return
	}
	gitKnowledgeDir := filepath.Join(repo.LocalPath, "_knowledge_git")
	if err := syncKnowledgeGitRepo(gitURL, branch, gitKnowledgeDir); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"git sync failed: %v"}`, err), http.StatusBadGateway)
		return
	}
	wikiDir := repo.WikiDir
	if wikiDir == "" {
		wikiDir = filepath.Join(repo.LocalPath, "openwiki")
	}
	count, err := scheduler.IngestKnowledgeDocs(gitKnowledgeDir, filepath.Join(wikiDir, "knowledge", "git-sync"))
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"ingest failed: %v"}`, err), http.StatusInternalServerError)
		return
	}
	if s.scheduler != nil && s.scheduler.GetBuilder() != nil {
		_ = s.scheduler.GetBuilder().BuildRepoWithModeCtx(r.Context(), 0, repo.ID, repo.LocalPath, wikiDir, scheduler.BuildModeKnowledgeOnly)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":            "synced",
		"repo_id":           repo.ID,
		"knowledge_git_url": gitURL,
		"knowledge_branch":  branch,
		"ingested_count":    count,
	})
}

// handleRepoCustomPagesBatch serves POST /api/repos/custom-pages/batch?repo_id=...
func (s *Server) handleRepoCustomPagesBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}
	var req struct {
		Pages []db.RepoCustomPage `json:"pages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return
	}
	if len(req.Pages) == 0 {
		http.Error(w, `{"error":"pages array is empty"}`, http.StatusBadRequest)
		return
	}
	database := s.getDB()
	savedCount := 0
	hasHumanStatic := false
	for i := range req.Pages {
		p := req.Pages[i]
		p.RepoID = repo.ID
		if strings.TrimSpace(p.Title) == "" {
			p.Title = filepath.Base(p.DocPath)
		}
		if err := database.UpsertRepoCustomPage(&p); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"invalid page %q: %v"}`, p.DocPath, err), http.StatusBadRequest)
			return
		}
		if p.Kind == db.CustomPageKindHumanStatic {
			hasHumanStatic = true
		}
		savedCount++
	}
	if hasHumanStatic && s.scheduler != nil && s.scheduler.GetBuilder() != nil {
		wikiDir := repo.WikiDir
		if wikiDir == "" {
			wikiDir = filepath.Join(repo.LocalPath, "openwiki")
		}
		_ = s.scheduler.GetBuilder().BuildRepoWithModeCtx(r.Context(), 0, repo.ID, repo.LocalPath, wikiDir, scheduler.BuildModeKnowledgeOnly)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":      "saved",
		"saved_count": savedCount,
	})
}

