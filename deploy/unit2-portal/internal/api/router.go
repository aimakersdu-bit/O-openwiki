package api

import (
	"encoding/json"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openwiki/portal/internal/config"
	"github.com/openwiki/portal/internal/version"
)

type Server struct {
	config     *config.Config
	httpClient *http.Client
	mux        *http.ServeMux
	publicFS   http.Handler
}

func NewServer(cfg *config.Config, publicFS http.Handler) *Server {
	s := &Server{
		config: cfg,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
		mux:      http.NewServeMux(),
		publicFS: publicFS,
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	// Redirect root / to /portal/
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/portal/", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	})

	// Authentication
	s.mux.HandleFunc("/portal/login", s.handleLogin)
	s.mux.HandleFunc("/portal/logout", s.handleLogout)
	s.mux.HandleFunc("/portal/me", s.handleMe)

	// Portal data APIs
	s.mux.HandleFunc("/portal/repos", s.handleRepos)
	s.mux.HandleFunc("/api/repos/instructions", s.handleRepoCustomWikiProxy)
	s.mux.HandleFunc("/api/repos/custom-pages", s.handleRepoCustomWikiProxy)
	s.mux.HandleFunc("/api/repos/custom-pages/generate", s.handleRepoCustomWikiProxy)
	s.mux.HandleFunc("/api/repos/custom-pages/review", s.handleRepoCustomWikiProxy)
	s.mux.HandleFunc("/portal/projects", s.handleProjects)
	s.mux.HandleFunc("/portal/projects/build", s.handleProjectBuildTrigger)
	s.mux.HandleFunc("/portal/sessions", s.handleSessions)
	s.mux.HandleFunc("/portal/qa/sessions", s.handleQASessions)
	s.mux.HandleFunc("/portal/qa/messages", s.handleQAMessages)
	s.mux.HandleFunc("/portal/build/trigger", s.handleBuildTrigger)
	s.mux.HandleFunc("/portal/audit", s.handleAudit)

	// Batch Scheduler & Telemetry APIs
	s.mux.HandleFunc("/portal/repos/batch-import", s.handlePortalBatchImport)
	s.mux.HandleFunc("/portal/batch/concurrency", s.handlePortalBatchConcurrency)
	s.mux.HandleFunc("/portal/batch/status", s.handlePortalBatchStatus)
	s.mux.HandleFunc("/portal/batch/start", s.handlePortalBatchControl)
	s.mux.HandleFunc("/portal/batch/pause", s.handlePortalBatchControl)
	s.mux.HandleFunc("/portal/batch/resume", s.handlePortalBatchControl)
	s.mux.HandleFunc("/portal/batch/cancel", s.handlePortalBatchControl)
	s.mux.HandleFunc("/portal/batch/disable-night-mode", s.handlePortalBatchControl)
	s.mux.HandleFunc("/portal/batch/retry-failed", s.handlePortalBatchControl)
	s.mux.HandleFunc("/portal/telemetry/tokens/daily", s.handlePortalDailyTokens)
	s.mux.HandleFunc("/portal/telemetry/tokens/export", s.handlePortalTokensExport)

	// User & Business Domain RBAC Management APIs
	s.mux.HandleFunc("/portal/users", s.handleUsers)
	s.mux.HandleFunc("/portal/users/role", s.handleSetUserRole)
	s.mux.HandleFunc("/portal/users/grant", s.handleGrantDomain)
	s.mux.HandleFunc("/portal/users/revoke", s.handleRevokeDomain)
	s.mux.HandleFunc("/portal/domains", s.handleDomains)

	// Internal Nginx auth_request endpoint for /wiki/projects/<id>/...
	s.mux.HandleFunc("/portal/internal/project-auth", s.handlePortalProjectAuth)

	// Health check
	s.mux.HandleFunc("/portal/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","service":"unit2-portal"}`))
	})

	s.mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(version.Get())
	})

	// Static web portal assets
	if s.publicFS != nil {
		staticHandler := http.StripPrefix("/portal/", s.publicFS)
		s.mux.HandleFunc("/portal/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") || strings.HasSuffix(r.URL.Path, ".html") {
				w.Header().Set("Cache-Control", "no-cache, must-revalidate")
			}
			staticHandler.ServeHTTP(w, r)
		})
	}

	// Serve static Wiki pages under /wiki/ in standalone dev execution
	if s.config.StaticOutputDir != "" {
		wikiFS := http.StripPrefix("/wiki/", http.FileServer(http.Dir(s.config.StaticOutputDir)))
		s.mux.HandleFunc("/wiki/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
			w.Header().Set("Pragma", "no-cache")
			w.Header().Set("Expires", "0")
			wikiFS.ServeHTTP(w, r)
		})
	}

	// Intercept /api/graph to serve static graph JSON based on Referer or query parameter
	s.mux.HandleFunc("/api/graph", s.handleApiGraph)

	// Reverse proxy /api/ to Orchestrator URL for standalone dev execution
	var apiProxy *httputil.ReverseProxy
	if orchURL, err := url.Parse(s.config.OrchestratorURL); err == nil && orchURL.Scheme != "" {
		proxy := httputil.NewSingleHostReverseProxy(orchURL)
		origDirector := proxy.Director
		proxy.Director = func(outReq *http.Request) {
			origDirector(outReq)
			user := s.getSessionUser(outReq)
			if user != nil {
				secret := s.config.HMACSecret
				if secret == "" {
					secret = "openwiki-hmac-shared-secret"
				}
				SignRequest(outReq, secret, user.UserID, user.Role, user.AuthorizedDomains)
			}
		}
		proxy.FlushInterval = -1 // Immediate flush for SSE streaming
		apiProxy = proxy
	}

	gitCredsGuard := func(w http.ResponseWriter, r *http.Request) {
		user := s.getSessionUser(r)
		if user == nil {
			http.Error(w, `{"error":"Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if !isSuperAdmin(user.Role) {
			http.Error(w, `{"error":"Forbidden: 仅超级管理员可访问全局 Git 认证配置"}`, http.StatusForbidden)
			return
		}
		if r.URL.Path == "/api/settings/git-credentials" && (r.Method == http.MethodPut || r.Method == http.MethodPost) {
			s.RecordAudit(r, "settings.git_credentials.update", "git_credentials", nil)
		}
		if apiProxy == nil {
			http.Error(w, `{"error":"Orchestrator upstream not configured"}`, http.StatusServiceUnavailable)
			return
		}
		apiProxy.ServeHTTP(w, r)
	}
	s.mux.HandleFunc("/api/settings/git-credentials", gitCredsGuard)
	s.mux.HandleFunc("/api/settings/git-credentials/test", gitCredsGuard)

	knowledgeGuard := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/knowledge/static/webhook" {
			user := s.getSessionUser(r)
			if user == nil {
				http.Error(w, `{"error":"Unauthorized"}`, http.StatusUnauthorized)
				return
			}
			if (r.URL.Path == "/api/knowledge/repos-config" && r.Method == http.MethodPut) ||
				(r.URL.Path == "/api/knowledge/static/migrate-legacy" && r.Method == http.MethodPost) {
				if !isSuperAdmin(user.Role) {
					http.Error(w, `{"error":"Forbidden: 仅超级管理员可执行该操作"}`, http.StatusForbidden)
					return
				}
			}
		}
		if apiProxy == nil {
			http.Error(w, `{"error":"Orchestrator upstream not configured"}`, http.StatusServiceUnavailable)
			return
		}
		apiProxy.ServeHTTP(w, r)
	}
	s.mux.HandleFunc("/api/knowledge/", knowledgeGuard)

	if apiProxy != nil {
		s.mux.Handle("/api/", apiProxy)
		s.mux.Handle("/qa/", apiProxy)
	}
}

func (s *Server) handlePortalProjectAuth(w http.ResponseWriter, r *http.Request) {
	origURI := strings.TrimSpace(r.Header.Get("X-Original-URI"))
	if origURI == "" {
		origURI = strings.TrimSpace(r.URL.Query().Get("uri"))
	}
	if !strings.HasPrefix(origURI, "/wiki/projects/") {
		w.WriteHeader(http.StatusOK)
		return
	}
	rest := strings.TrimPrefix(origURI, "/wiki/projects/")
	projectID := strings.SplitN(rest, "/", 2)[0]
	if projectID == "" {
		w.WriteHeader(http.StatusOK)
		return
	}

	user := s.getSessionUser(r)
	if user != nil && (isSuperAdmin(user.Role) || user.Role == "admin") {
		w.WriteHeader(http.StatusOK)
		return
	}

	// Query project metadata from Orchestrator as system super_admin to check visibility & domain
	if s.config.OrchestratorURL == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, strings.TrimRight(s.config.OrchestratorURL, "/")+"/api/projects", nil)
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	secret := s.config.HMACSecret
	if secret == "" {
		secret = "openwiki-hmac-shared-secret"
	}
	SignRequest(req, secret, "portal-auth", "super_admin", nil)
	resp, err := s.httpClient.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			resp.Body.Close()
		}
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	defer resp.Body.Close()

	var projs []struct {
		ID             string `json:"id"`
		Visibility     string `json:"visibility"`
		BusinessDomain string `json:"business_domain"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&projs); err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	for _, p := range projs {
		if p.ID != projectID {
			continue
		}
		vis := strings.ToLower(strings.TrimSpace(p.Visibility))
		if vis == "" || vis == "public" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if user == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if vis == "private" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		for _, d := range user.AuthorizedDomains {
			if strings.EqualFold(strings.TrimSpace(d), strings.TrimSpace(p.BusinessDomain)) && strings.TrimSpace(p.BusinessDomain) != "" {
				w.WriteHeader(http.StatusOK)
				return
			}
		}
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleApiGraph(w http.ResponseWriter, r *http.Request) {
	if s.config.StaticOutputDir == "" {
		http.Error(w, "Static output directory not configured", http.StatusNotFound)
		return
	}

	repoID := r.URL.Query().Get("repo")
	if repoID == "" {
		if ref := r.Referer(); ref != "" {
			if u, err := url.Parse(ref); err == nil {
				parts := strings.Split(strings.Trim(u.Path, "/"), "/")
				if len(parts) >= 2 && parts[0] == "wiki" {
					subParts := parts[1:]
					if len(subParts) > 1 && strings.HasSuffix(subParts[len(subParts)-1], ".html") {
						subParts = subParts[:len(subParts)-1]
					}
					repoID = strings.Join(subParts, "/")
				}
			}
		}
	}

	if repoID == "" {
		entries, err := os.ReadDir(s.config.StaticOutputDir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					graphPath := filepath.Join(s.config.StaticOutputDir, entry.Name(), "api", "graph")
					if _, err := os.Stat(graphPath); err == nil {
						repoID = entry.Name()
						break
					}
				}
			}
		}
	}

	if repoID == "" {
		http.Error(w, "Graph not found", http.StatusNotFound)
		return
	}

	graphFile := filepath.Join(s.config.StaticOutputDir, repoID, "api", "graph")
	data, err := os.ReadFile(graphFile)
	if err != nil {
		http.Error(w, "Failed to read graph file", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	w.Write(data)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	s.mux.ServeHTTP(w, r)
}
