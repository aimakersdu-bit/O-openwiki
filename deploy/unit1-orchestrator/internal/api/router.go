package api

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openwiki/orchestrator/internal/config"
	"github.com/openwiki/orchestrator/internal/db"
	"github.com/openwiki/orchestrator/internal/knowledge"
	"github.com/openwiki/orchestrator/internal/llmproxy"
	"github.com/openwiki/orchestrator/internal/mcp"
	"github.com/openwiki/orchestrator/internal/qa"
	"github.com/openwiki/orchestrator/internal/version"
	"github.com/openwiki/orchestrator/internal/scheduler"
	"github.com/openwiki/orchestrator/internal/storage"
)

func logPrintf(format string, v ...interface{}) {
	log.Printf("[API] "+format, v...)
}

// Server holds API handlers and dependencies.
type Server struct {
	config        *config.Config
	scheduler     *scheduler.Scheduler
	qaPool        *qa.Pool
	qaManager     *qa.Manager
	mcpServer     *mcp.Server
	llmProxy      *llmproxy.LLMProxy
	volumeManager    *storage.VolumeManager
	migrator         *storage.Migrator
	staticGitOps     *knowledge.StaticGitOpsManager
	dynamicPublisher *knowledge.DynamicGitPublisher
	driftEngine      *knowledge.DriftTriggerEngine
	mux              *http.ServeMux

	sseMu    sync.RWMutex
	sseChans map[chan string]bool

	projQueueMu       sync.Mutex
	projQueue         []string
	projQueuedSet     map[string]bool
	projWorkerRunning bool
}

// NewServer creates a new Orchestrator API server.
func NewServer(cfg *config.Config, sched *scheduler.Scheduler, pool *qa.Pool, manager *qa.Manager, mcpServer *mcp.Server, proxy ...*llmproxy.LLMProxy) *Server {
	s := &Server{
		config:    cfg,
		scheduler: sched,
		qaPool:    pool,
		qaManager: manager,
		mcpServer: mcpServer,
		mux:       http.NewServeMux(),
		sseChans:  make(map[chan string]bool),
	}
	if len(proxy) > 0 && proxy[0] != nil {
		s.llmProxy = proxy[0]
	} else if cfg != nil {
		var throttleCallback func(int)
		if sched != nil && sched.GetRateLimiter() != nil {
			throttleCallback = func(delta int) {
				if sched.GetBatchScheduler() != nil {
					sched.GetBatchScheduler().RecordAutoThrottle()
					return
				}
				lim := sched.GetRateLimiter()
				cur := lim.GetConcurrency()
				if cur > 1 {
					lim.SetConcurrency(cur - 1)
				}
			}
		}
		s.llmProxy = llmproxy.NewLLMProxy(cfg.OpenAIUpstreamURL, cfg.OpenwikiAPIKey, nil, throttleCallback)
		if cfg.LLMTimeoutSec > 0 {
			s.llmProxy.SetTimeout(time.Duration(cfg.LLMTimeoutSec) * time.Second)
		}
		if cfg.LLMProxyMaxRetries >= 0 && (cfg.LLMProxyMaxRetries > 0 || os.Getenv("LLM_PROXY_MAX_RETRIES") != "") {
			s.llmProxy.SetMaxRetries(cfg.LLMProxyMaxRetries)
		}
	}

	effectiveTimeoutSec := 600
	if cfg != nil && cfg.LLMTimeoutSec > 0 {
		effectiveTimeoutSec = cfg.LLMTimeoutSec
	}

	if database := s.getDB(); database != nil {
		if s.llmProxy != nil {
			maxTPMStr, _ := database.GetSetting("max_tpm", "0")
			maxRPMStr, _ := database.GetSetting("max_rpm", "0")
			tpm, _ := strconv.Atoi(maxTPMStr)
			rpm, _ := strconv.Atoi(maxRPMStr)
			s.llmProxy.GetLimiter().SetQuota(tpm, rpm)

			// Honor explicit env/config overrides if provided, otherwise apply DB setting.
			envTimeoutSet := os.Getenv("LLM_TIMEOUT_SEC") != "" || os.Getenv("OPENWIKI_LLM_TIMEOUT_SEC") != ""
			if !envTimeoutSet && (cfg == nil || cfg.LLMTimeoutSec == 600 || cfg.LLMTimeoutSec <= 0) {
				timeoutStr, _ := database.GetSetting("llm_timeout_sec", "600")
				if sec, err := strconv.Atoi(timeoutStr); err == nil && sec > 0 {
					effectiveTimeoutSec = sec
				}
			}
			s.llmProxy.SetTimeout(time.Duration(effectiveTimeoutSec) * time.Second)

			if os.Getenv("LLM_PROXY_MAX_RETRIES") == "" {
				retriesStr, _ := database.GetSetting("llm_proxy_max_retries", "6")
				if retries, err := strconv.Atoi(retriesStr); err == nil && retries >= 0 {
					s.llmProxy.SetMaxRetries(retries)
				}
			}

			idleTimeoutStr, _ := database.GetSetting("stream_idle_timeout_sec", "300")
			if sec, err := strconv.Atoi(idleTimeoutStr); err == nil && sec > 0 {
				s.llmProxy.SetStreamIdleTimeout(time.Duration(sec) * time.Second)
			}
		}
		if sched != nil && sched.GetBatchScheduler() != nil {
			autoThrottleStr, _ := database.GetSetting("auto_throttle_enabled", "true")
			sched.GetBatchScheduler().SetAutoThrottleEnabled(autoThrottleStr != "false" && autoThrottleStr != "0")
			sched.GetBatchScheduler().ApplyDayNightConcurrency(time.Now())
		}
	}

	if sched != nil && sched.GetBuilder() != nil {
		sched.GetBuilder().SetLLMTimeoutSec(effectiveTimeoutSec)
		if database := s.getDB(); database != nil {
			buildTimeoutStr, _ := database.GetSetting("build_timeout_sec", "10800")
			if sec, err := strconv.Atoi(buildTimeoutStr); err == nil && sec >= 0 {
				sched.GetBuilder().SetBuildTimeoutSec(sec)
			}
			skStr, _ := database.GetSetting("skeleton_first", "")
			ptStr, _ := database.GetSetting("page_timeout_sec", "")
			sbStr, _ := database.GetSetting("run_soft_budget_sec", "")
			mpStr, _ := database.GetSetting("max_pages_per_run", "")
			if skStr != "" || ptStr != "" || sbStr != "" || mpStr != "" {
				sk := skStr != "false" && skStr != "0"
				pt, _ := strconv.Atoi(ptStr)
				if ptStr == "" {
					pt = 600
				}
				sb, _ := strconv.Atoi(sbStr)
				mp, _ := strconv.Atoi(mpStr)
				sched.GetBuilder().SetProgressiveGuardrails(sk, pt, sb, mp)
			}
		}
	}

	if s.qaManager != nil {
		if database := s.getDB(); database != nil {
			if v, _ := database.GetSetting("qa_max_active_workers", ""); v != "" {
				if n, err := strconv.Atoi(v); err == nil && n >= 0 {
					s.qaManager.SetMaxActiveWorkers(n)
				}
			}
			if v, _ := database.GetSetting("qa_node_max_old_space_mb", ""); v != "" {
				if mb, err := strconv.Atoi(v); err == nil && mb >= 0 {
					s.qaManager.SetNodeMaxOldSpaceMB(mb)
				}
			}
			if v, _ := database.GetSetting("qa_idle_timeout_sec", ""); v != "" {
				if sec, err := strconv.Atoi(v); err == nil && sec >= 60 {
					s.qaManager.SetIdleTimeoutSec(sec)
				}
			}
		}
		if sched != nil && sched.GetPipeline() != nil {
			if dbConn := s.getDB(); dbConn != nil {
				if v, _ := dbConn.GetSetting("daily_baseline_migration_cap", ""); v != "" {
					if n, err := strconv.Atoi(v); err == nil && n >= 0 {
						sched.GetPipeline().SetBaselineMigrationCap(n)
					}
				}
			}
		}
	}

	if sched != nil && sched.GetBatchScheduler() != nil {
		sched.GetBatchScheduler().SetOnBatchCompleted(s.handleBatchCompletedProjects)
	}

	scheduler.SetGitCredentialsProvider(s.resolveGitCredentials)

	linksDir := "/data/disk0/links/repos"
	if cfg != nil && cfg.ReposBaseDir != "" {
		// repos_base_dir points at the logical access layer (links root) per the
		// multi-repo design doc. Use it directly as the linksBaseDir so physical->logical
		// symlinks resolve without a nested disk0/links/repos path.
		linksDir = cfg.ReposBaseDir
	}
	s.volumeManager = storage.NewVolumeManager(s.getDB(), linksDir)
	s.migrator = storage.NewMigrator(s.getDB(), s.volumeManager, manager, linksDir)

	if s.llmProxy != nil {
		port := "3000"
		if cfg != nil && cfg.ListenAddr != "" {
			if _, p, err := net.SplitHostPort(cfg.ListenAddr); err == nil && p != "" {
				port = p
			} else {
				port = strings.TrimPrefix(cfg.ListenAddr, ":")
			}
		}
		localLLMURL := fmt.Sprintf("http://127.0.0.1:%s/internal/llm/v1", port)
		if sched != nil && sched.GetBuilder() != nil {
			sched.GetBuilder().SetLLMBaseURL(localLLMURL)
		}
		if s.qaManager != nil {
			model := ""
			if cfg != nil {
				model = cfg.OpenwikiModel
			}
			s.qaManager.SetLLMConfig(localLLMURL, model)
		}
		if sched != nil && sched.GetPipeline() != nil {
			sched.GetPipeline().SetLLMProxy(s.llmProxy)
			if cfg != nil && cfg.LogBaseDir != "" {
				sched.GetPipeline().SetLogBaseDir(cfg.LogBaseDir)
			}
		}
	}

	s.routes()
	return s
}

// GetLLMProxy returns the configured LLMProxy instance.
func (s *Server) GetLLMProxy() *llmproxy.LLMProxy {
	return s.llmProxy
}

// GetVolumeManager returns the VolumeManager instance.
func (s *Server) GetVolumeManager() *storage.VolumeManager {
	return s.volumeManager
}

// SetVolumeManager overrides the VolumeManager (useful for testing).
func (s *Server) SetVolumeManager(vm *storage.VolumeManager) {
	s.volumeManager = vm
}

// GetMigrator returns the configured Migrator instance.
func (s *Server) GetMigrator() *storage.Migrator {
	return s.migrator
}

// SetMigrator overrides the Migrator (useful for testing).
func (s *Server) SetMigrator(m *storage.Migrator) {
	s.migrator = m
}

func (s *Server) routes() {
	s.mux.HandleFunc("/api/repos", s.handleRepos)
	s.mux.HandleFunc("/api/repos/instructions", s.handleRepoInstructions)
	s.mux.HandleFunc("/api/repos/custom-pages", s.handleRepoCustomPages)
	s.mux.HandleFunc("/api/repos/custom-pages/generate", s.handleRepoCustomPageGenerate)
	s.mux.HandleFunc("/api/repos/custom-pages/review", s.handleRepoCustomPageReview)
	s.mux.HandleFunc("/api/repos/custom-pages/recommend", s.handleRepoCustomPagesRecommend)
	s.mux.HandleFunc("/api/repos/custom-pages/batch", s.handleRepoCustomPagesBatch)
	s.mux.HandleFunc("/api/repos/knowledge-git", s.handleRepoKnowledgeGit)
	s.mux.HandleFunc("/api/repos/scope", s.handleRepoScope)
	s.mux.HandleFunc("/api/repos/export-wiki", s.handleRepoExportWiki)
	s.mux.HandleFunc("/api/search", s.handleGlobalSearch)
	s.mux.HandleFunc("/api/projects", s.handleProjects)
	s.mux.HandleFunc("/api/projects/", s.handleProjectSubroutes)
	s.mux.HandleFunc("/api/projects/build", s.handleProjectBuild)
	s.mux.HandleFunc("/api/chat", s.handleChat)
	s.mux.HandleFunc("/api/qa/history", s.handleQAHistory)
	s.mux.HandleFunc("/api/qa/sessions", s.handleUserQASessions)
	s.mux.HandleFunc("/api/qa/messages", s.handleQAMessages)
	s.mux.HandleFunc("/api/build/status", s.handleBuildStatus)
	s.mux.HandleFunc("/api/build/trigger", s.handleBuildTrigger)

	// Batch Scheduler & Rate Limiter Endpoints
	s.mux.HandleFunc("/api/repos/batch-import", s.handleBatchImport)
	s.mux.HandleFunc("/api/batch/concurrency", s.handleBatchConcurrency)
	s.mux.HandleFunc("/api/batch/status", s.handleBatchStatus)
	s.mux.HandleFunc("/api/batch/start", s.handleBatchControl)
	s.mux.HandleFunc("/api/batch/pause", s.handleBatchControl)
	s.mux.HandleFunc("/api/batch/resume", s.handleBatchControl)
	s.mux.HandleFunc("/api/batch/cancel", s.handleBatchControl)
	s.mux.HandleFunc("/api/batch/disable-night-mode", s.handleBatchControl)
	s.mux.HandleFunc("/api/batch/retry-failed", s.handleBatchControl)

	// Daily Token Telemetry & Feishu/Lark Multi-dimensional Table Export
	s.mux.HandleFunc("/api/telemetry/tokens/daily", s.handleDailyTokens)
	s.mux.HandleFunc("/api/telemetry/tokens/export", s.handleTokensExport)

	// OpenAI-Compatible Internal LLM Gateway
	if s.llmProxy != nil {
		s.mux.Handle("/internal/llm/v1/", s.llmProxy)
		s.mux.Handle("/internal/llm/v1", s.llmProxy)
	}

	// LLM Quota & Project Defaults Settings API
	s.mux.HandleFunc("/api/settings/llm-quota", s.handleLLMQuota)
	s.mux.HandleFunc("/api/settings/project-defaults", s.handleProjectDefaults)
	s.mux.HandleFunc("/api/mcp/tokens", s.handleMCPTokens)

	// Unified Git Credentials Settings API (Super Admin Only)
	s.mux.HandleFunc("/api/settings/git-credentials", s.handleGitCredentials)
	s.mux.HandleFunc("/api/settings/git-credentials/test", s.handleTestGitCredentials)

	// Dual-State Knowledge Governance APIs
	s.mux.HandleFunc("/api/knowledge/repos-config", s.handleKnowledgeReposConfig)
	s.mux.HandleFunc("/api/knowledge/repos-config/test", s.handleKnowledgeReposConfigTest)
	s.mux.HandleFunc("/api/knowledge/static/sync", s.handleKnowledgeStaticSync)
	s.mux.HandleFunc("/api/knowledge/static/webhook", s.handleKnowledgeStaticWebhook)
	s.mux.HandleFunc("/api/knowledge/static/docs", s.handleKnowledgeStaticDocs)
	s.mux.HandleFunc("/api/knowledge/static/doc", s.handleKnowledgeStaticDoc)
	s.mux.HandleFunc("/api/knowledge/static/publish", s.handleKnowledgeStaticPublish)
	s.mux.HandleFunc("/api/knowledge/static/changes", s.handleKnowledgeStaticChanges)
	s.mux.HandleFunc("/api/knowledge/static/changes/", s.handleKnowledgeStaticChangeAction)
	s.mux.HandleFunc("/api/knowledge/static/reviews", s.handleKnowledgeStaticReviews)
	s.mux.HandleFunc("/api/knowledge/static/reviews/", s.handleKnowledgeStaticReviewAction)
	s.mux.HandleFunc("/api/knowledge/static/migrate-legacy", s.handleKnowledgeStaticMigrateLegacy)

	// Storage Pool & Volumes Management API
	s.mux.HandleFunc("/api/storage/volumes", s.handleStorageVolumes)
	s.mux.HandleFunc("/api/storage/rebalance/plan", s.handleRebalancePlan)
	s.mux.HandleFunc("/api/storage/migrations", s.handleMigrations)
	s.mux.HandleFunc("/api/storage/migrations/", s.handleMigrationAction)

	// Dedicated Log Disk Management Endpoints
	s.mux.HandleFunc("/api/logs/stats", s.handleLogStats)
	s.mux.HandleFunc("/api/logs/cleanup", s.handleLogCleanup)

	// MCP Protocol Endpoints (MCP 2025 Streamable HTTP & Legacy Remote SSE fallback)
	if s.mcpServer != nil {
		s.mux.HandleFunc("/mcp", s.mcpServer.HandleStreamableHTTP)
		s.mux.HandleFunc("/mcp/", s.mcpServer.HandleStreamableHTTP)
		s.mux.HandleFunc("/mcp/sse", s.mcpServer.HandleLegacySSE)
		s.mux.HandleFunc("/mcp/messages", s.mcpServer.HandleLegacyMessages)
	}

	// SSE events endpoint for visualizer hot reload (OpenWiki EventSource /events protocol)
	s.mux.HandleFunc("/api/events", s.handleEvents)
	s.mux.HandleFunc("/events", s.handleEvents)

	// QA resident daemon stats endpoint
	s.mux.HandleFunc("/api/qa/workers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if s.qaManager == nil {
			w.Write([]byte(`{"active_count":0,"max_workers":0,"workers":[]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(s.qaManager.Stats())
	})

	// Health check endpoint
	s.mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"status":  "ok",
			"service": "unit1-orchestrator",
		}
		if s.qaManager != nil {
			resp["qa_workers"] = s.qaManager.Stats()
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	s.mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(version.Get())
	})
}

// handleEvents handles SSE client subscriptions for live reload notifications.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	msgChan := make(chan string, 10)
	s.sseMu.Lock()
	if s.sseChans == nil {
		s.sseChans = make(map[chan string]bool)
	}
	s.sseChans[msgChan] = true
	s.sseMu.Unlock()

	defer func() {
		s.sseMu.Lock()
		delete(s.sseChans, msgChan)
		s.sseMu.Unlock()
	}()

	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}

	flusher.Flush()

	for {
		select {
		case msg := <-msgChan:
			w.Write([]byte(msg))
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// BroadcastReload sends a reload event to all connected SSE clients.
func (s *Server) BroadcastReload() {
	s.sseMu.RLock()
	defer s.sseMu.RUnlock()
	for ch := range s.sseChans {
		select {
		case ch <- "event: reload\ndata: 1\n\n":
		default:
		}
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Enable CORS for Portal requests
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Session-Id, X-OpenWiki-User, X-OpenWiki-Role, X-OpenWiki-Domains, X-OpenWiki-Sig")
	w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	s.authMiddleware(s.mux).ServeHTTP(w, r)
}

func (s *Server) handleLLMQuota(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	database := s.getDB()

	switch r.Method {
	case http.MethodGet:
		maxTPMStr, _ := database.GetSetting("max_tpm", "0")
		maxRPMStr, _ := database.GetSetting("max_rpm", "0")
		dayConcStr, _ := database.GetSetting("day_max_concurrency", "2")
		nightConcStr, _ := database.GetSetting("night_max_concurrency", "4")
		timeoutStr, _ := database.GetSetting("llm_timeout_sec", "600")
		maxRetriesStr, _ := database.GetSetting("llm_proxy_max_retries", "6")

		maxTPM, _ := strconv.Atoi(maxTPMStr)
		maxRPM, _ := strconv.Atoi(maxRPMStr)
		dayConc, _ := strconv.Atoi(dayConcStr)
		nightConc, _ := strconv.Atoi(nightConcStr)
		llmTimeoutSec, _ := strconv.Atoi(timeoutStr)
		if llmTimeoutSec <= 0 {
			llmTimeoutSec = 600
		}
		llmProxyMaxRetries, err := strconv.Atoi(maxRetriesStr)
		if err != nil || llmProxyMaxRetries < 0 {
			llmProxyMaxRetries = 6
		}

		streamIdleTimeoutSec := 300
		idleTimeoutStr, _ := database.GetSetting("stream_idle_timeout_sec", "300")
		if sec, err := strconv.Atoi(idleTimeoutStr); err == nil && sec > 0 {
			streamIdleTimeoutSec = sec
		}
		buildTimeoutSec := 10800
		buildTimeoutStr, _ := database.GetSetting("build_timeout_sec", "10800")
		if sec, err := strconv.Atoi(buildTimeoutStr); err == nil && sec >= 0 {
			buildTimeoutSec = sec
		}
		autoThrottleEnabled := true
		autoThrottleStr, _ := database.GetSetting("auto_throttle_enabled", "true")
		if autoThrottleStr == "false" || autoThrottleStr == "0" {
			autoThrottleEnabled = false
		}

		qaMaxActiveWorkers := 4
		qaNodeMaxOldSpaceMB := 1024
		qaIdleTimeoutSec := 1800
		qaActiveWorkers := 0
		if s.qaManager != nil {
			qaStats := s.qaManager.Stats()
			qaMaxActiveWorkers = qaStats.MaxWorkers
			qaNodeMaxOldSpaceMB = qaStats.NodeMaxOldSpace
			qaIdleTimeoutSec = qaStats.IdleTimeoutSec
			qaActiveWorkers = qaStats.ActiveCount
		}
		if v, _ := database.GetSetting("qa_max_active_workers", ""); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				qaMaxActiveWorkers = n
			}
		}
		if v, _ := database.GetSetting("qa_node_max_old_space_mb", ""); v != "" {
			if mb, err := strconv.Atoi(v); err == nil && mb >= 0 {
				qaNodeMaxOldSpaceMB = mb
			}
		}
		if v, _ := database.GetSetting("qa_idle_timeout_sec", ""); v != "" {
			if sec, err := strconv.Atoi(v); err == nil && sec >= 60 {
				qaIdleTimeoutSec = sec
			}
		}

		skeletonFirst := true
		pageTimeoutSec := 600
		runSoftBudgetSec := 0
		maxPagesPerRun := 0
		if s.scheduler != nil && s.scheduler.GetBuilder() != nil {
			skeletonFirst, pageTimeoutSec, runSoftBudgetSec, maxPagesPerRun = s.scheduler.GetBuilder().GetProgressiveGuardrails()
		}
		if v, _ := database.GetSetting("skeleton_first", ""); v != "" {
			skeletonFirst = (v != "false" && v != "0")
		}
		if v, _ := database.GetSetting("page_timeout_sec", ""); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				pageTimeoutSec = n
			}
		}
		if v, _ := database.GetSetting("run_soft_budget_sec", ""); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				runSoftBudgetSec = n
			}
		}
		if v, _ := database.GetSetting("max_pages_per_run", ""); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				maxPagesPerRun = n
			}
		}
		dailyBaselineMigrationCap := 20
		if s.scheduler != nil && s.scheduler.GetPipeline() != nil {
			dailyBaselineMigrationCap = s.scheduler.GetPipeline().GetBaselineMigrationCap()
		}
		if v, _ := database.GetSetting("daily_baseline_migration_cap", ""); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				dailyBaselineMigrationCap = n
			}
		}

		var curTPM, curRPM, peakTPM, peakRPM, count429, count502 int
		if s.llmProxy != nil {
			curTPM, curRPM, peakTPM, peakRPM = s.llmProxy.GetLimiter().GetStats()
			count429 = s.llmProxy.Get429Count()
			count502 = s.llmProxy.Get502Count()
			if s.llmProxy.GetTimeout() > 0 {
				llmTimeoutSec = int(s.llmProxy.GetTimeout().Seconds())
			}
			if s.llmProxy.GetStreamIdleTimeout() > 0 {
				streamIdleTimeoutSec = int(s.llmProxy.GetStreamIdleTimeout().Seconds())
			}
			llmProxyMaxRetries = s.llmProxy.GetMaxRetries()
		}
		if s.scheduler != nil {
			if b := s.scheduler.GetBuilder(); b != nil {
				buildTimeoutSec = b.GetBuildTimeoutSec()
			}
			if bs := s.scheduler.GetBatchScheduler(); bs != nil {
				autoThrottleEnabled = bs.IsAutoThrottleEnabled()
			}
		}

		resp := map[string]interface{}{
			"max_tpm":                 maxTPM,
			"max_rpm":                 maxRPM,
			"current_tpm":             curTPM,
			"current_rpm":             curRPM,
			"peak_tpm":                peakTPM,
			"peak_rpm":                peakRPM,
			"rate_limit_429_count":    count429,
			"throttled_retries":       count429,
			"upstream_502_count":      count502,
			"day_max_concurrency":     dayConc,
			"day_concurrency":         dayConc,
			"night_max_concurrency":   nightConc,
			"night_concurrency":       nightConc,
			"llm_timeout_sec":         llmTimeoutSec,
			"llm_proxy_max_retries":   llmProxyMaxRetries,
			"stream_idle_timeout_sec": streamIdleTimeoutSec,
			"build_timeout_sec":         buildTimeoutSec,
			"auto_throttle_enabled":     autoThrottleEnabled,
			"qa_active_workers":         qaActiveWorkers,
			"qa_max_active_workers":     qaMaxActiveWorkers,
			"qa_node_max_old_space_mb":  qaNodeMaxOldSpaceMB,
			"qa_idle_timeout_sec":       qaIdleTimeoutSec,
			"skeleton_first":            skeletonFirst,
			"page_timeout_sec":          pageTimeoutSec,
			"run_soft_budget_sec":          runSoftBudgetSec,
			"max_pages_per_run":            maxPagesPerRun,
			"daily_baseline_migration_cap": dailyBaselineMigrationCap,
		}
		json.NewEncoder(w).Encode(resp)

	case http.MethodPut, http.MethodPost:
		var req struct {
			MaxTPM                *int  `json:"max_tpm"`
			MaxRPM                *int  `json:"max_rpm"`
			DayMaxConcurrency     *int  `json:"day_max_concurrency"`
			NightMaxConcurrency   *int  `json:"night_max_concurrency"`
			DayConcurrency        *int  `json:"day_concurrency"`
			NightConcurrency      *int  `json:"night_concurrency"`
			LLMTimeoutSec         *int  `json:"llm_timeout_sec"`
			LLMProxyMaxRetries    *int  `json:"llm_proxy_max_retries"`
			StreamIdleTimeoutSec  *int  `json:"stream_idle_timeout_sec"`
			BuildTimeoutSec       *int  `json:"build_timeout_sec"`
			AutoThrottleEnabled   *bool `json:"auto_throttle_enabled"`
			QAMaxActiveWorkers    *int  `json:"qa_max_active_workers"`
			QANodeMaxOldSpaceMB   *int  `json:"qa_node_max_old_space_mb"`
			QAIdleTimeoutSec      *int  `json:"qa_idle_timeout_sec"`
			SkeletonFirst         *bool `json:"skeleton_first"`
			PageTimeoutSec        *int  `json:"page_timeout_sec"`
			RunSoftBudgetSec          *int  `json:"run_soft_budget_sec"`
			MaxPagesPerRun            *int  `json:"max_pages_per_run"`
			DailyBaselineMigrationCap *int  `json:"daily_baseline_migration_cap"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"invalid json: %v"}`, err), http.StatusBadRequest)
			return
		}

		if req.LLMTimeoutSec != nil && (*req.LLMTimeoutSec < 10 || *req.LLMTimeoutSec > 3600) {
			http.Error(w, `{"error":"llm_timeout_sec must be between 10 and 3600 seconds"}`, http.StatusBadRequest)
			return
		}
		if req.StreamIdleTimeoutSec != nil && (*req.StreamIdleTimeoutSec < 10 || *req.StreamIdleTimeoutSec > 3600) {
			http.Error(w, `{"error":"stream_idle_timeout_sec must be between 10 and 3600 seconds"}`, http.StatusBadRequest)
			return
		}
		if req.BuildTimeoutSec != nil && *req.BuildTimeoutSec < 0 {
			http.Error(w, `{"error":"build_timeout_sec cannot be negative"}`, http.StatusBadRequest)
			return
		}
		if req.LLMProxyMaxRetries != nil && (*req.LLMProxyMaxRetries < 0 || *req.LLMProxyMaxRetries > 20) {
			http.Error(w, `{"error":"llm_proxy_max_retries must be between 0 and 20"}`, http.StatusBadRequest)
			return
		}
		if req.QAMaxActiveWorkers != nil && *req.QAMaxActiveWorkers < 0 {
			http.Error(w, `{"error":"qa_max_active_workers cannot be negative"}`, http.StatusBadRequest)
			return
		}
		if req.QANodeMaxOldSpaceMB != nil && *req.QANodeMaxOldSpaceMB < 0 {
			http.Error(w, `{"error":"qa_node_max_old_space_mb cannot be negative"}`, http.StatusBadRequest)
			return
		}
		if req.QAIdleTimeoutSec != nil && *req.QAIdleTimeoutSec < 60 {
			http.Error(w, `{"error":"qa_idle_timeout_sec must be at least 60 seconds"}`, http.StatusBadRequest)
			return
		}
		if req.PageTimeoutSec != nil && *req.PageTimeoutSec < 0 {
			http.Error(w, `{"error":"page_timeout_sec cannot be negative"}`, http.StatusBadRequest)
			return
		}
		if req.RunSoftBudgetSec != nil && *req.RunSoftBudgetSec < 0 {
			http.Error(w, `{"error":"run_soft_budget_sec cannot be negative"}`, http.StatusBadRequest)
			return
		}
		if req.MaxPagesPerRun != nil && *req.MaxPagesPerRun < 0 {
			http.Error(w, `{"error":"max_pages_per_run cannot be negative"}`, http.StatusBadRequest)
			return
		}
		if req.DailyBaselineMigrationCap != nil && *req.DailyBaselineMigrationCap < 0 {
			http.Error(w, `{"error":"daily_baseline_migration_cap cannot be negative"}`, http.StatusBadRequest)
			return
		}

		if req.MaxTPM != nil {
			_ = database.SetSetting("max_tpm", strconv.Itoa(*req.MaxTPM))
		}
		if req.MaxRPM != nil {
			_ = database.SetSetting("max_rpm", strconv.Itoa(*req.MaxRPM))
		}
		dayConc := req.DayMaxConcurrency
		if dayConc == nil {
			dayConc = req.DayConcurrency
		}
		if dayConc != nil {
			val := *dayConc
			if val < 1 {
				val = 1
			}
			if val > 100 {
				val = 100
			}
			_ = database.SetSetting("day_max_concurrency", strconv.Itoa(val))
		}
		nightConc := req.NightMaxConcurrency
		if nightConc == nil {
			nightConc = req.NightConcurrency
		}
		if nightConc != nil {
			val := *nightConc
			if val < 1 {
				val = 1
			}
			if val > 100 {
				val = 100
			}
			_ = database.SetSetting("night_max_concurrency", strconv.Itoa(val))
		}
		if req.LLMTimeoutSec != nil {
			_ = database.SetSetting("llm_timeout_sec", strconv.Itoa(*req.LLMTimeoutSec))
		}
		if req.StreamIdleTimeoutSec != nil {
			_ = database.SetSetting("stream_idle_timeout_sec", strconv.Itoa(*req.StreamIdleTimeoutSec))
		}
		if req.BuildTimeoutSec != nil {
			_ = database.SetSetting("build_timeout_sec", strconv.Itoa(*req.BuildTimeoutSec))
		}
		if req.AutoThrottleEnabled != nil {
			valStr := "true"
			if !*req.AutoThrottleEnabled {
				valStr = "false"
			}
			_ = database.SetSetting("auto_throttle_enabled", valStr)
		}
		if req.LLMProxyMaxRetries != nil {
			_ = database.SetSetting("llm_proxy_max_retries", strconv.Itoa(*req.LLMProxyMaxRetries))
		}
		if req.QAMaxActiveWorkers != nil {
			_ = database.SetSetting("qa_max_active_workers", strconv.Itoa(*req.QAMaxActiveWorkers))
		}
		if req.QANodeMaxOldSpaceMB != nil {
			_ = database.SetSetting("qa_node_max_old_space_mb", strconv.Itoa(*req.QANodeMaxOldSpaceMB))
		}
		if req.QAIdleTimeoutSec != nil {
			_ = database.SetSetting("qa_idle_timeout_sec", strconv.Itoa(*req.QAIdleTimeoutSec))
		}
		if req.SkeletonFirst != nil {
			valStr := "true"
			if !*req.SkeletonFirst {
				valStr = "false"
			}
			_ = database.SetSetting("skeleton_first", valStr)
		}
		if req.PageTimeoutSec != nil {
			_ = database.SetSetting("page_timeout_sec", strconv.Itoa(*req.PageTimeoutSec))
		}
		if req.RunSoftBudgetSec != nil {
			_ = database.SetSetting("run_soft_budget_sec", strconv.Itoa(*req.RunSoftBudgetSec))
		}
		if req.MaxPagesPerRun != nil {
			_ = database.SetSetting("max_pages_per_run", strconv.Itoa(*req.MaxPagesPerRun))
		}
		if req.DailyBaselineMigrationCap != nil {
			_ = database.SetSetting("daily_baseline_migration_cap", strconv.Itoa(*req.DailyBaselineMigrationCap))
			if s.scheduler != nil && s.scheduler.GetPipeline() != nil {
				s.scheduler.GetPipeline().SetBaselineMigrationCap(*req.DailyBaselineMigrationCap)
			}
		}

		// Apply immediately to running rate limiter, LLM proxy, builder, and batch concurrency scheduler
		if s.llmProxy != nil {
			maxTPMStr, _ := database.GetSetting("max_tpm", "0")
			maxRPMStr, _ := database.GetSetting("max_rpm", "0")
			tpm, _ := strconv.Atoi(maxTPMStr)
			rpm, _ := strconv.Atoi(maxRPMStr)
			s.llmProxy.GetLimiter().SetQuota(tpm, rpm)
			if req.LLMTimeoutSec != nil {
				s.llmProxy.SetTimeout(time.Duration(*req.LLMTimeoutSec) * time.Second)
			}
			if req.StreamIdleTimeoutSec != nil {
				s.llmProxy.SetStreamIdleTimeout(time.Duration(*req.StreamIdleTimeoutSec) * time.Second)
			}
			if req.LLMProxyMaxRetries != nil {
				s.llmProxy.SetMaxRetries(*req.LLMProxyMaxRetries)
			}
		}
		if s.scheduler != nil && s.scheduler.GetBuilder() != nil {
			if req.LLMTimeoutSec != nil {
				s.scheduler.GetBuilder().SetLLMTimeoutSec(*req.LLMTimeoutSec)
			}
			if req.BuildTimeoutSec != nil {
				s.scheduler.GetBuilder().SetBuildTimeoutSec(*req.BuildTimeoutSec)
			}
			if req.SkeletonFirst != nil || req.PageTimeoutSec != nil || req.RunSoftBudgetSec != nil || req.MaxPagesPerRun != nil {
				sk, pt, sb, mp := s.scheduler.GetBuilder().GetProgressiveGuardrails()
				if req.SkeletonFirst != nil {
					sk = *req.SkeletonFirst
				}
				if req.PageTimeoutSec != nil {
					pt = *req.PageTimeoutSec
				}
				if req.RunSoftBudgetSec != nil {
					sb = *req.RunSoftBudgetSec
				}
				if req.MaxPagesPerRun != nil {
					mp = *req.MaxPagesPerRun
				}
				s.scheduler.GetBuilder().SetProgressiveGuardrails(sk, pt, sb, mp)
			}
		}
		if s.qaManager != nil {
			if req.QAMaxActiveWorkers != nil {
				s.qaManager.SetMaxActiveWorkers(*req.QAMaxActiveWorkers)
			}
			if req.QANodeMaxOldSpaceMB != nil {
				s.qaManager.SetNodeMaxOldSpaceMB(*req.QANodeMaxOldSpaceMB)
			}
			if req.QAIdleTimeoutSec != nil {
				s.qaManager.SetIdleTimeoutSec(*req.QAIdleTimeoutSec)
			}
		}
		if s.scheduler != nil && s.scheduler.GetBatchScheduler() != nil {
			if req.AutoThrottleEnabled != nil {
				s.scheduler.GetBatchScheduler().SetAutoThrottleEnabled(*req.AutoThrottleEnabled)
			}
			if dayConc != nil || nightConc != nil {
				s.scheduler.GetBatchScheduler().ClearAutoThrottle()
			}
			s.scheduler.GetBatchScheduler().ApplyDayNightConcurrency(time.Now())
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok","message":"llm quota settings updated successfully"}`))

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleProjectDefaults(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	database := s.getDB()
	switch r.Method {
	case http.MethodGet:
		mode, _ := database.GetSetting("project_workspace_mode", s.config.ProjectWorkspaceMode)
		if mode == "" {
			mode = "digest"
		}
		autoAgg, _ := database.GetSetting("project_auto_aggregate", "true")
		json.NewEncoder(w).Encode(map[string]any{
			"project_workspace_mode": mode,
			"project_auto_aggregate": !strings.EqualFold(strings.TrimSpace(autoAgg), "false"),
		})
	case http.MethodPost, http.MethodPut:
		authCtx := GetAuthContext(r)
		if authCtx.Role != "super_admin" && authCtx.Role != "admin" {
			http.Error(w, `{"error":"forbidden: super_admin/admin required"}`, http.StatusForbidden)
			return
		}
		var req struct {
			ProjectWorkspaceMode *string `json:"project_workspace_mode"`
			ProjectAutoAggregate *bool   `json:"project_auto_aggregate"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"invalid json: %v"}`, err), http.StatusBadRequest)
			return
		}
		if req.ProjectWorkspaceMode != nil {
			m := strings.ToLower(strings.TrimSpace(*req.ProjectWorkspaceMode))
			if m != "digest" && m != "symlink" {
				http.Error(w, `{"error":"project_workspace_mode must be 'digest' or 'symlink'"}`, http.StatusBadRequest)
				return
			}
			_ = database.SetSetting("project_workspace_mode", m)
			s.config.ProjectWorkspaceMode = m
		}
		if req.ProjectAutoAggregate != nil {
			val := "false"
			if *req.ProjectAutoAggregate {
				val = "true"
			}
			_ = database.SetSetting("project_auto_aggregate", val)
		}
		w.Write([]byte(`{"status":"ok"}`))
	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleStorageVolumes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	database := s.getDB()

	switch r.Method {
	case http.MethodGet:
		volumes, err := database.ListVolumes()
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"list volumes: %v"}`, err), http.StatusInternalServerError)
			return
		}
		// Probe real-time statfs disk usage for each volume
		if s.volumeManager != nil {
			for i := range volumes {
				total, used, err := s.volumeManager.Statfs(volumes[i].MountPoint)
				if err == nil && total > 0 {
					volumes[i].TotalBytes = total
					volumes[i].UsedBytes = used
					_ = database.UpdateVolumeUsage(volumes[i].ID, used, total)
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"volumes": volumes,
		})

	case http.MethodPost:
		var req struct {
			ID         string `json:"id"`
			MountPoint string `json:"mount_point"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"invalid json: %v"}`, err), http.StatusBadRequest)
			return
		}
		if req.ID == "" || req.MountPoint == "" {
			http.Error(w, `{"error":"id and mount_point are required"}`, http.StatusBadRequest)
			return
		}

		if s.volumeManager != nil {
			vol, err := s.volumeManager.RegisterVolume(req.ID, req.MountPoint)
			if err != nil {
				http.Error(w, fmt.Sprintf(`{"error":"register volume: %v"}`, err), http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(vol)
			return
		}

		v := &db.Volume{
			ID:         req.ID,
			MountPoint: req.MountPoint,
			Status:     "active",
		}
		if err := database.CreateVolume(v); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"create volume: %v"}`, err), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(v)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, `{"error":"id parameter is required"}`, http.StatusBadRequest)
			return
		}
		if err := database.DeleteVolume(id); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"delete volume: %v"}`, err), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":    true,
			"deleted_id": id,
		})

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleMCPTokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	authCtx := GetAuthContext(r)
	if authCtx.Role != "super_admin" && authCtx.Role != "admin" && authCtx.Role != "group_leader" {
		http.Error(w, `{"error":"forbidden: admin or group_leader required"}`, http.StatusForbidden)
		return
	}
	database := s.getDB()
	switch r.Method {
	case http.MethodGet:
		userFilter := ""
		if authCtx.Role == "group_leader" {
			userFilter = authCtx.User
		}
		tokens, err := database.ListMCPTokens(userFilter)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"list tokens: %v"}`, err), http.StatusInternalServerError)
			return
		}
		if tokens == nil {
			tokens = []db.MCPToken{}
		}
		json.NewEncoder(w).Encode(map[string]any{"tokens": tokens})

	case http.MethodPost:
		var req struct {
			Name              string `json:"name"`
			Role              string `json:"role"`
			AuthorizedDomains string `json:"authorized_domains"`
			ExpiresAt         string `json:"expires_at"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"invalid json: %v"}`, err), http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			http.Error(w, `{"error":"name is required"}`, http.StatusBadRequest)
			return
		}
		role := strings.TrimSpace(req.Role)
		if role == "" {
			role = "viewer"
		}
		domains := strings.TrimSpace(req.AuthorizedDomains)
		if authCtx.Role == "group_leader" {
			role = "viewer"
			// Restrict group_leader to their own authorized domains
			var allowed []string
			for _, d := range strings.Split(domains, ",") {
				trimmed := strings.TrimSpace(d)
				if trimmed != "" && authCtx.IsDomainAuthorized(trimmed) {
					allowed = append(allowed, trimmed)
				}
			}
			if len(allowed) == 0 {
				allowed = authCtx.AuthorizedDomains
			}
			domains = strings.Join(allowed, ",")
		}
		rawToken, hash, prefix, err := db.GenerateMCPToken()
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"generate token: %v"}`, err), http.StatusInternalServerError)
			return
		}
		tok := &db.MCPToken{
			TokenHash:         hash,
			TokenPrefix:       prefix,
			Name:              strings.TrimSpace(req.Name),
			UserID:            authCtx.User,
			Role:              role,
			AuthorizedDomains: domains,
			ExpiresAt:         strings.TrimSpace(req.ExpiresAt),
		}
		if err := database.CreateMCPToken(tok); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"create token: %v"}`, err), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"token":     tok,
			"raw_token": rawToken,
		})

	case http.MethodDelete:
		idStr := strings.TrimSpace(r.URL.Query().Get("id"))
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, `{"error":"valid id query param required"}`, http.StatusBadRequest)
			return
		}
		if err := database.RevokeMCPToken(id); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"revoke token: %v"}`, err), http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"status":"revoked"}`))

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleRebalancePlan(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	if s.migrator == nil {
		http.Error(w, `{"error":"migrator not initialized"}`, http.StatusInternalServerError)
		return
	}
	plan, err := s.migrator.GenerateRebalancePlan()
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"generate rebalance plan: %v"}`, err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"plan": plan,
	})
}

func (s *Server) handleMigrations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	database := s.getDB()

	switch r.Method {
	case http.MethodGet:
		migrations, err := database.ListVolumeMigrations()
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"list migrations: %v"}`, err), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"migrations": migrations,
		})

	case http.MethodPost:
		var req struct {
			RepoID       string `json:"repo_id"`
			ToVolumeID   string `json:"to_volume_id"`
			TargetVolume string `json:"target_volume"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"invalid json: %v"}`, err), http.StatusBadRequest)
			return
		}
		if req.ToVolumeID == "" {
			req.ToVolumeID = req.TargetVolume
		}
		if req.RepoID == "" || req.ToVolumeID == "" {
			http.Error(w, `{"error":"repo_id and to_volume_id are required"}`, http.StatusBadRequest)
			return
		}
		if s.migrator == nil {
			http.Error(w, `{"error":"migrator not initialized"}`, http.StatusInternalServerError)
			return
		}

		mig, err := s.migrator.Migrate(r.Context(), req.RepoID, req.ToVolumeID)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"migrate error: %v"}`, err), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(mig)

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleMigrationAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	if s.migrator == nil {
		http.Error(w, `{"error":"migrator not initialized"}`, http.StatusInternalServerError)
		return
	}

	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/storage/migrations/"), "/")
	if len(parts) < 2 {
		http.Error(w, `{"error":"invalid migration action url"}`, http.StatusBadRequest)
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"invalid migration id"}`, http.StatusBadRequest)
		return
	}
	action := parts[1]

	switch action {
	case "rollback":
		if err := s.migrator.Rollback(r.Context(), id); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"rollback failed: %v"}`, err), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "message": "migration rolled back"})

	case "cleanup":
		if err := s.migrator.CleanupRetained(id); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"cleanup failed: %v"}`, err), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "message": "old replica cleaned up"})

	default:
		http.Error(w, fmt.Sprintf(`{"error":"unknown action %s"}`, action), http.StatusBadRequest)
	}
}
