package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
	"github.com/openwiki/orchestrator/internal/llmproxy"
)

var usageRegex = regexp.MustCompile(`OPENWIKI_USAGE\s*(\{.*?\})`)

type usageData struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

// ParseTokenUsage extracts prompt, completion, and total tokens from OpenWiki process log.
// If multiple markers exist, the last emitted marker is used as it represents the cumulative total.
func ParseTokenUsage(logContent string) (prompt, completion, total int64) {
	matches := usageRegex.FindAllStringSubmatch(logContent, -1)
	if len(matches) == 0 {
		return 0, 0, 0
	}
	lastMatch := matches[len(matches)-1]
	if len(lastMatch) >= 2 {
		var u usageData
		if err := json.Unmarshal([]byte(lastMatch[1]), &u); err == nil {
			return u.PromptTokens, u.CompletionTokens, u.TotalTokens
		}
	}
	return 0, 0, 0
}

// FormatETA converts duration in seconds into a friendly localized string like "1小时15分钟20秒" or "45秒".
func FormatETA(seconds int) string {
	if seconds <= 0 {
		return "0秒"
	}
	h := seconds / 3600
	m := (seconds % 3600) / 60
	s := seconds % 60

	if h > 0 {
		return fmt.Sprintf("%d小时%d分钟%d秒", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%d分钟%d秒", m, s)
	}
	return fmt.Sprintf("%d秒", s)
}

// PipelineResult represents the outcome of executing a build pipeline.
type PipelineResult struct {
	Success            bool   `json:"success"`
	Status             string `json:"status"` // "completed", "skipped", "failed"
	Log                string `json:"log"`
	Error              string `json:"error"`
	PromptTokens       int64  `json:"prompt_tokens"`
	CompletionTokens   int64  `json:"completion_tokens"`
	TotalTokens        int64  `json:"total_tokens"`
	SavedTokens        int64  `json:"saved_tokens"`
	RateLimitedRetries int    `json:"rate_limited_retries"`
	DurationSec        int    `json:"duration_sec"`
	GitHead            string `json:"git_head"`
}

// PipelineProgressCallback is notified of pipeline status progression.
type PipelineProgressCallback func(stage string, progress float64, currentLog string)

// RepoWikiChangeEvent carries detailed metadata about a completed repo wiki build.
type RepoWikiChangeEvent struct {
	RepoID       string
	CommitSHA    string
	WikiDir      string
	ChangedFiles []string
	PagesUpdated int
}

// BuildPipeline encapsulates the entire build lifecycle for a single repository,
// unifying Git checkout/diff, CLI execution, token metric extraction, and DB persistence.
type BuildPipeline struct {
	db            *db.DB
	builder       *Builder
	rateLimiter   *DynamicRateLimiter
	llmProxy      *llmproxy.LLMProxy
	logBaseDir    string
	mu            sync.Mutex
	runningBuilds map[string]int64 // repo_id -> build_id

	preflightSem  chan struct{}
	preflightMu   sync.Mutex
	preflightBusy map[string]bool

	baselineQuota             *BaselineMigrationQuota
	onRepoWikiChanged         func(repoID string)
	onRepoWikiDetailedChanged func(RepoWikiChangeEvent)
}

// SetOnRepoWikiChanged registers a callback invoked when a repo's wiki content changes
// (e.g. to notify Plan 3 multi-repo workspace sync / digest_dirty marking).
func (p *BuildPipeline) SetOnRepoWikiChanged(fn func(repoID string)) {
	p.mu.Lock()
	p.onRepoWikiChanged = fn
	p.mu.Unlock()
}

// SetOnRepoWikiDetailedChanged registers a callback invoked with detailed build metadata
// after a successful build when PagesUpdated > 0 or CommitSHA != "".
func (p *BuildPipeline) SetOnRepoWikiDetailedChanged(fn func(RepoWikiChangeEvent)) {
	p.mu.Lock()
	p.onRepoWikiDetailedChanged = fn
	p.mu.Unlock()
}

// NewBuildPipeline creates a new shared BuildPipeline instance.
func NewBuildPipeline(database *db.DB, builder *Builder, rateLimiter *DynamicRateLimiter) *BuildPipeline {
	return &BuildPipeline{
		db:            database,
		builder:       builder,
		rateLimiter:   rateLimiter,
		runningBuilds: make(map[string]int64),
		preflightSem:  make(chan struct{}, 8),
		preflightBusy: make(map[string]bool),
		baselineQuota: NewBaselineMigrationQuota(20, database),
	}
}

// SetBaselineMigrationCap hot-updates the daily cap on heavy legacy baseline migrations (0 = unlimited).
func (p *BuildPipeline) SetBaselineMigrationCap(cap int) {
	p.mu.Lock()
	if p.baselineQuota == nil {
		p.baselineQuota = NewBaselineMigrationQuota(cap, p.db)
	} else {
		p.baselineQuota.SetCap(cap)
	}
	p.mu.Unlock()
}

// GetBaselineMigrationCap returns the active daily heavy migration cap.
func (p *BuildPipeline) GetBaselineMigrationCap() int {
	p.mu.Lock()
	q := p.baselineQuota
	p.mu.Unlock()
	if q == nil {
		return 20
	}
	return q.GetCap()
}

// SetLLMProxy sets the proxy instance for intercepting build token usage.
func (p *BuildPipeline) SetLLMProxy(proxy *llmproxy.LLMProxy) {
	p.llmProxy = proxy
}

// SetLogBaseDir sets the base directory for disk_log persistence.
func (p *BuildPipeline) SetLogBaseDir(dir string) {
	p.logBaseDir = dir
}

var (
	ErrRepoNotInitializedForScopedUpdate = errors.New("repository wiki is not initialized or has an interrupted init run; run full init first")
	ErrBuildAlreadyInProgress            = errors.New("build already in progress for repository")
)

// ExecuteScopedPage runs a targeted v0.9.0 Scoped Update Mandate for a single custom AI page,
// protected by the per-repo runningBuilds mutex and rate limiter slot.
func (p *BuildPipeline) ExecuteScopedPage(ctx context.Context, repo *db.Repo, page *db.RepoCustomPage) (*PipelineResult, error) {
	if repo == nil || page == nil {
		return nil, fmt.Errorf("repo and page are required")
	}
	wikiDir := repo.WikiDir
	if wikiDir == "" {
		wikiDir = filepath.Join(repo.LocalPath, "openwiki")
	}
	if !p.builder.IsWikiComplete(wikiDir) || HasInterruptedInitRun(wikiDir) {
		return nil, ErrRepoNotInitializedForScopedUpdate
	}

	p.mu.Lock()
	if activeID, running := p.runningBuilds[repo.ID]; running {
		p.mu.Unlock()
		return nil, fmt.Errorf("%w (build_id=%d)", ErrBuildAlreadyInProgress, activeID)
	}
	buildID, err := p.db.CreateBuild(repo.ID, "", "running")
	if err != nil {
		p.mu.Unlock()
		return nil, fmt.Errorf("create build record: %w", err)
	}
	p.runningBuilds[repo.ID] = buildID
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		delete(p.runningBuilds, repo.ID)
		p.mu.Unlock()
	}()

	var slot int
	if p.rateLimiter != nil {
		var sErr error
		slot, sErr = p.rateLimiter.AcquireSlot(ctx)
		if sErr != nil {
			p.finishBuild(buildID, "failed", "", sErr.Error())
			return nil, sErr
		}
		defer p.rateLimiter.ReleaseSlot(slot)
	}

	startTime := time.Now()
	_ = SyncRepoInstructionsBeforeBuild(repo.LocalPath, wikiDir, repo.CustomInstructions)
	scopedPrompt := BuildScopedUpdatePrompt(page.DocPath, page.Title, page.SeedPaths, page.Prompt)

	buildRes := p.builder.BuildRepoScoped(ctx, buildID, repo.ID, repo.LocalPath, wikiDir, scopedPrompt, func(currentLog string) {
		_ = p.db.UpdateBuildLog(buildID, currentLog, "")
	})

	durationSec := int(time.Since(startTime).Seconds())
	if durationSec <= 0 {
		durationSec = 1
	}

	finalStatus := "completed"
	if !buildRes.Success {
		finalStatus = "failed"
	}
	var promptTokens, completionTokens, totalTokens int64
	var retries int
	if p.llmProxy != nil {
		if usage, ok := p.llmProxy.PopBuildUsage(fmt.Sprintf("%d", buildID)); ok && usage.TotalTokens > 0 {
			promptTokens = int64(usage.PromptTokens)
			completionTokens = int64(usage.CompletionTokens)
			totalTokens = int64(usage.TotalTokens)
			retries = usage.RateLimitedRetries
		}
	}
	if totalTokens == 0 {
		promptTokens, completionTokens, totalTokens = ParseTokenUsage(buildRes.Log)
	}

	_ = p.db.FinishBuildWithTokens(buildID, finalStatus, buildRes.Log, buildRes.Error, promptTokens, completionTokens, totalTokens, 0, retries)
	_ = p.db.UpdateBuildTelemetry(buildID, "scoped_custom", buildRes.PagesUpdated, buildRes.PagesDeferred)
	if buildRes.Success {
		_ = p.db.MarkRepoCustomPageGenerated(repo.ID, page.ID)
	}

	return &PipelineResult{
		Success:            buildRes.Success,
		Status:             finalStatus,
		Log:                buildRes.Log,
		Error:              buildRes.Error,
		PromptTokens:       promptTokens,
		CompletionTokens:   completionTokens,
		TotalTokens:        totalTokens,
		RateLimitedRetries: retries,
		DurationSec:        durationSec,
		GitHead:            buildRes.GitHead,
	}, nil
}
// Execute runs the build pipeline for a repository using the default BuildModeFull.
func (p *BuildPipeline) Execute(ctx context.Context, repo *db.Repo, force bool, slot int, onProgress PipelineProgressCallback) (*PipelineResult, error) {
	return p.ExecuteWithMode(ctx, repo, force, slot, BuildModeFull, onProgress)
}

// FastSkipResult is returned by TryFastSkip before acquiring a heavy build slot.
type FastSkipResult struct {
	Skipped        bool
	AlreadyRunning bool
	GitStatus      *GitStatus
	Reason         string
}

// ExecuteOptions configures a single ExecuteWithOptions invocation.
type ExecuteOptions struct {
	Force               bool
	Slot                int
	Mode                BuildMode
	PrefetchedGitStatus *GitStatus
}

// TryFastSkip checks whether a repository has zero upstream changes and complete artifacts
// BEFORE acquiring a heavy build slot. It is protected by a per-repo preflight lock and
// bounded to 8 concurrent git fetches to avoid .git/index.lock races and network saturation.
func (p *BuildPipeline) TryFastSkip(ctx context.Context, repo *db.Repo) FastSkipResult {
	if p == nil || repo == nil || p.builder == nil {
		return FastSkipResult{}
	}
	p.mu.Lock()
	_, running := p.runningBuilds[repo.ID]
	p.mu.Unlock()
	if running {
		return FastSkipResult{AlreadyRunning: true, Reason: "build already in progress"}
	}

	p.preflightMu.Lock()
	if p.preflightBusy == nil {
		p.preflightBusy = make(map[string]bool)
	}
	if p.preflightBusy[repo.ID] {
		p.preflightMu.Unlock()
		return FastSkipResult{AlreadyRunning: true, Reason: "preflight already in progress"}
	}
	p.preflightBusy[repo.ID] = true
	if p.preflightSem == nil {
		p.preflightSem = make(chan struct{}, 8)
	}
	sem := p.preflightSem
	p.preflightMu.Unlock()

	defer func() {
		p.preflightMu.Lock()
		delete(p.preflightBusy, repo.ID)
		p.preflightMu.Unlock()
	}()

	gitDir := filepath.Join(repo.LocalPath, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		return FastSkipResult{}
	}

	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return FastSkipResult{}
	}

	status, err := GitFetchAndDiff(repo.LocalPath, repo.Branch)
	if err != nil {
		return FastSkipResult{}
	}
	if status.HasUpdates {
		return FastSkipResult{GitStatus: status}
	}

	var prevBuildSuccess bool
	var latestFinishedID int64
	if p.db != nil {
		if latest, lErr := p.db.GetLatestFinishedBuild(repo.ID); lErr == nil && latest != nil {
			latestFinishedID = latest.ID
			prevBuildSuccess = (latest.Status == "completed" || latest.Status == "success" || latest.Status == "skipped")
		}
	}
	wikiDir := repo.WikiDir
	if wikiDir == "" {
		wikiDir = filepath.Join(repo.LocalPath, "openwiki")
	}
	wikiComplete := p.builder.IsWikiComplete(wikiDir)
	staticComplete := p.builder.IsStaticOutputComplete(repo.ID)
	enrichmentPending := p.builder.IsWikiEnrichmentPending(wikiDir)

	if CanSkipUnchangedBuild(prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending) {
		reason := fmt.Sprintf("Pre-slot skip: no git updates (HEAD=%s), prior build (%d) succeeded, outputs complete (0 slots, 0 tokens).", status.LocalHead, latestFinishedID)
		log.Printf("[pipeline][%s] %s", repo.ID, reason)
		if p.db != nil {
			if bid, bErr := p.db.CreateBuild(repo.ID, status.LocalHead, "running"); bErr == nil && bid > 0 {
				p.finishBuild(bid, "skipped", reason+"\n", "")
				_ = p.db.UpdateBuildTelemetry(bid, "noop", 0, 0)
			}
			_ = p.db.RecordDailyTokenUsage(&db.DailyTokenUsage{
				Date:         time.Now().Format("2006-01-02"),
				SavedTokens:  150000,
				SkippedCount: 1,
			})
		}
		return FastSkipResult{Skipped: true, GitStatus: status, Reason: reason}
	}

	return FastSkipResult{GitStatus: status}
}

// ExecuteWithMode runs the build pipeline for a repository according to the specified BuildMode.
func (p *BuildPipeline) ExecuteWithMode(ctx context.Context, repo *db.Repo, force bool, slot int, mode BuildMode, onProgress PipelineProgressCallback) (*PipelineResult, error) {
	return p.ExecuteWithOptions(ctx, repo, ExecuteOptions{Force: force, Slot: slot, Mode: mode}, onProgress)
}

// ExecuteWithOptions runs the build pipeline with optional prefetched git status.
func (p *BuildPipeline) ExecuteWithOptions(ctx context.Context, repo *db.Repo, opts ExecuteOptions, onProgress PipelineProgressCallback) (*PipelineResult, error) {
	force := opts.Force
	slot := opts.Slot
	mode := opts.Mode
	if repo == nil {
		return nil, fmt.Errorf("repo is nil")
	}

	p.mu.Lock()
	if activeID, running := p.runningBuilds[repo.ID]; running {
		p.mu.Unlock()
		return &PipelineResult{
			Success: false,
			Status:  "failed",
			Error:   fmt.Sprintf("build already in progress (build_id=%d)", activeID),
		}, fmt.Errorf("build already in progress for repo %s (build_id=%d)", repo.ID, activeID)
	}

	buildID, err := p.db.CreateBuild(repo.ID, "", "running")
	if err != nil {
		p.mu.Unlock()
		return nil, fmt.Errorf("create build record: %w", err)
	}
	p.runningBuilds[repo.ID] = buildID
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		delete(p.runningBuilds, repo.ID)
		p.mu.Unlock()
	}()

	startTime := time.Now()
	log.Printf("[pipeline][%s] Starting build %d on slot %d (branch: %s, mode: %s)", repo.ID, buildID, slot, repo.Branch, mode)
	var logBuf strings.Builder
	logBuf.WriteString(fmt.Sprintf("=== Step 1: Git Checkout (%s) [Slot %d] ===\n", repo.Branch, slot))
	_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")

	if onProgress != nil {
		onProgress("git_checkout", 0.1, logBuf.String())
	}

	var gitChangedFiles []string
	gitDir := filepath.Join(repo.LocalPath, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		msg := fmt.Sprintf("Local path %s does not exist. Cloning from %s...", repo.LocalPath, repo.GitURL)
		log.Printf("[pipeline][%s] %s", repo.ID, msg)
		logBuf.WriteString(msg + "\n")
		_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")

		if err := os.MkdirAll(filepath.Dir(repo.LocalPath), 0755); err != nil {
			errStr := fmt.Sprintf("failed to create directory %s: %v", repo.LocalPath, err)
			logBuf.WriteString(errStr + "\n")
			p.finishBuild(buildID, "failed", logBuf.String(), errStr)
			return &PipelineResult{
				Success:     false,
				Status:      "failed",
				Log:         logBuf.String(),
				Error:       errStr,
				DurationSec: int(time.Since(startTime).Seconds()),
			}, nil
		}

		if err := GitClone(repo.GitURL, repo.LocalPath, repo.Branch); err != nil {
			errStr := fmt.Sprintf("git clone failed: %v", err)
			logBuf.WriteString(errStr + "\n")
			p.finishBuild(buildID, "failed", logBuf.String(), errStr)
			return &PipelineResult{
				Success:     false,
				Status:      "failed",
				Log:         logBuf.String(),
				Error:       errStr,
				DurationSec: int(time.Since(startTime).Seconds()),
			}, nil
		}
		logBuf.WriteString("Git clone completed successfully.\n")
		_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")
	} else if !force {
		status := opts.PrefetchedGitStatus
		var err error
		if status == nil {
			status, err = GitFetchAndDiff(repo.LocalPath, repo.Branch)
		}
		if err != nil {
			errStr := fmt.Sprintf("git fetch failed: %v", err)
			logBuf.WriteString(errStr + "\n")
			p.finishBuild(buildID, "failed", logBuf.String(), errStr)
			return &PipelineResult{
				Success:     false,
				Status:      "failed",
				Log:         logBuf.String(),
				Error:       errStr,
				DurationSec: int(time.Since(startTime).Seconds()),
			}, nil
		}

		if !status.HasUpdates {
			// 核查该仓库在数据库中的上一次终态构建
			var prevBuildSuccess bool
			var latestFinishedID int64
			var latestStatus string
			if p.db != nil {
				if latest, err := p.db.GetLatestFinishedBuild(repo.ID); err == nil && latest != nil {
					latestFinishedID = latest.ID
					latestStatus = latest.Status
					prevBuildSuccess = (latest.Status == "completed" || latest.Status == "success" || latest.Status == "skipped")
				}
			}

			wikiComplete := p.builder.IsWikiComplete(repo.WikiDir)
			staticComplete := p.builder.IsStaticOutputComplete(repo.ID)
			enrichmentPending := p.builder.IsWikiEnrichmentPending(repo.WikiDir)

			// 只有在非强制构建、上一次构建完全成功、Wiki与静态资源齐全、且不存在待细化子页时，才安全跳过
			if CanSkipUnchangedBuild(prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending) {
				msg := fmt.Sprintf("No updates detected (HEAD=%s), previous build (%d) succeeded, and build output is complete. Skipping wiki generation (0 tokens).\n", status.LocalHead, latestFinishedID)
				logBuf.WriteString(msg)
				log.Printf("[pipeline][%s] %s", repo.ID, strings.TrimSpace(msg))
				p.finishBuild(buildID, "skipped", logBuf.String(), "")

				today := time.Now().Format("2006-01-02")
				_ = p.db.RecordDailyTokenUsage(&db.DailyTokenUsage{
					Date:         today,
					SavedTokens:  150000,
					SkippedCount: 1,
				})

				if onProgress != nil {
					onProgress("skipped", 1.0, logBuf.String())
				}

				return &PipelineResult{
					Success:     true,
					Status:      "skipped",
					Log:         logBuf.String(),
					GitHead:     status.LocalHead,
					SavedTokens: 150000,
					DurationSec: int(time.Since(startTime).Seconds()),
				}, nil
			}

			// 产物不全或上一次构建失败：跳过冗余的 git pull（代码已在 HEAD，保持拉取幂等），直接贯通进入构建流水线
			reason := "prior build failed or missing"
			if !prevBuildSuccess {
				if latestFinishedID > 0 {
					reason = fmt.Sprintf("prior build %d ended with status %q", latestFinishedID, latestStatus)
				} else {
					reason = "no prior finished build found"
				}
			} else if !wikiComplete {
				reason = "wiki documentation is incomplete"
			} else if !staticComplete {
				reason = "static output assets are missing or incomplete"
			} else if enrichmentPending {
				reason = "wiki has deferred/interrupted detail pages awaiting incremental enrichment"
			}

			regenMsg := fmt.Sprintf("No git updates (HEAD=%s), but %s (wiki_complete=%v, static_complete=%v); skipping redundant git pull (idempotent) and proceeding to build phase.\n",
				status.LocalHead, reason, wikiComplete, staticComplete)
			logBuf.WriteString(regenMsg)
			log.Printf("[pipeline][%s] %s", repo.ID, strings.TrimSpace(regenMsg))
			_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")
		} else {
			RestoreTrackedInstructionsBeforePull(repo.LocalPath)
			if err := GitPull(repo.LocalPath, repo.Branch); err != nil {
				errStr := fmt.Sprintf("git pull failed: %v", err)
				logBuf.WriteString(errStr + "\n")
				p.finishBuild(buildID, "failed", logBuf.String(), errStr)
				return &PipelineResult{
					Success:     false,
					Status:      "failed",
					Log:         logBuf.String(),
					Error:       errStr,
					DurationSec: int(time.Since(startTime).Seconds()),
				}, nil
			}
			logBuf.WriteString("Git pull completed successfully.\n")
			_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")

			if status.LocalHead != "" && status.RemoteHead != "" {
				changedFiles, diffErr := ListGitChangedFiles(repo.LocalPath, status.LocalHead, status.RemoteHead)
				if diffErr == nil && len(changedFiles) > 0 {
					gitChangedFiles = changedFiles
				}
				if mode == BuildModeFull && diffErr == nil && len(changedFiles) > 0 {
					enrichmentPending := p.builder.IsWikiEnrichmentPending(repo.WikiDir)
					switch ClassifyGitDiff(changedFiles, ResolveKnowledgeRelDir(repo.LocalPath)) {
					case DiffKnowledgeOnly:
						if !enrichmentPending {
							mode = BuildModeKnowledgeOnly
							msg := fmt.Sprintf("Git diff (%d files) touched only knowledge docs; downgrading to BuildModeKnowledgeOnly (0 LLM tokens).\n", len(changedFiles))
							logBuf.WriteString(msg)
							log.Printf("[pipeline][%s] %s", repo.ID, strings.TrimSpace(msg))
						}
					case DiffNonCodeOnly:
						if !enrichmentPending && p.builder.IsWikiComplete(repo.WikiDir) && p.builder.IsStaticOutputComplete(repo.ID) {
							wDir := repo.WikiDir
							if wDir == "" {
								wDir = filepath.Join(repo.LocalPath, "openwiki")
							}
							_ = AdvanceLastUpdateGitHead(wDir, status.RemoteHead)
							msg := fmt.Sprintf("Git diff (%d files) touched only non-code/ignored files; advanced gitHead to %s and skipped LLM build (0 tokens).\n", len(changedFiles), status.RemoteHead)
							logBuf.WriteString(msg)
							log.Printf("[pipeline][%s] %s", repo.ID, strings.TrimSpace(msg))
							p.finishBuild(buildID, "skipped", logBuf.String(), "")
							_ = p.db.UpdateBuildTelemetry(buildID, "noop", 0, 0)
							_ = p.db.RecordDailyTokenUsage(&db.DailyTokenUsage{
								Date:         time.Now().Format("2006-01-02"),
								SavedTokens:  150000,
								SkippedCount: 1,
							})
							return &PipelineResult{
								Success:     true,
								Status:      "skipped",
								Log:         logBuf.String(),
								GitHead:     status.RemoteHead,
								SavedTokens: 150000,
								DurationSec: int(time.Since(startTime).Seconds()),
							}, nil
						}
					}
				}
			}
		}
	} else {
		logBuf.WriteString("Forced build triggered. Pulling latest code...\n")
		_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")
		RestoreTrackedInstructionsBeforePull(repo.LocalPath)
		if err := GitPull(repo.LocalPath, repo.Branch); err != nil {
			msg := fmt.Sprintf("Git pull warning: %v (continuing with local code)\n", err)
			logBuf.WriteString(msg)
			_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")
		} else {
			logBuf.WriteString("Git pull completed successfully.\n")
			_ = p.db.UpdateBuildLog(buildID, logBuf.String(), "")
		}
	}

	wikiDir := repo.WikiDir
	if wikiDir == "" {
		wikiDir = filepath.Join(repo.LocalPath, "openwiki")
	}
	if err := SyncRepoInstructionsBeforeBuild(repo.LocalPath, wikiDir, repo.CustomInstructions); err != nil {
		log.Printf("[pipeline][%s] warning: failed to sync INSTRUCTIONS.md: %v", repo.ID, err)
	}

	isHeavyMigration := false
	if !force && mode == BuildModeFull && NeedsHeavyBaselineMigration(repo.LocalPath, wikiDir) {
		p.mu.Lock()
		q := p.baselineQuota
		p.mu.Unlock()
		if q != nil && !q.TryConsume(time.Now()) {
			msg := fmt.Sprintf("Deferring heavy baseline migration for %s to next night (daily_baseline_migration_cap=%d reached).\n", repo.ID, q.GetCap())
			logBuf.WriteString(msg)
			log.Printf("[pipeline][%s] %s", repo.ID, strings.TrimSpace(msg))
			p.finishBuild(buildID, "skipped", logBuf.String(), "")
			_ = p.db.UpdateBuildTelemetry(buildID, "migration", 0, 0)
			return &PipelineResult{
				Success:     true,
				Status:      "skipped",
				Log:         logBuf.String(),
				DurationSec: int(time.Since(startTime).Seconds()),
			}, nil
		}
		isHeavyMigration = true
	}

	if onProgress != nil {
		onProgress("building", 0.5, logBuf.String())
	}

	var logFlushMu sync.Mutex
	lastLogFlush := time.Now()
	buildRes := p.builder.BuildRepoWithModeCtx(ctx, buildID, repo.ID, repo.LocalPath, repo.WikiDir, mode, func(currentLog string) {
		fullLog := logBuf.String() + "\n" + currentLog
		logFlushMu.Lock()
		shouldFlush := time.Since(lastLogFlush) >= 5*time.Second
		if shouldFlush {
			lastLogFlush = time.Now()
		}
		logFlushMu.Unlock()
		if shouldFlush {
			_ = p.db.UpdateBuildLog(buildID, fullLog, "")
		}
		if onProgress != nil {
			onProgress("building", 0.7, fullLog)
		}
	})

	durationSec := int(time.Since(startTime).Seconds())
	if durationSec <= 0 {
		durationSec = 1
	}

	finalStatus := "completed"
	if !buildRes.Success {
		finalStatus = "failed"
	} else if buildRes.IsNoop {
		finalStatus = "skipped"
	}

	fullLog := logBuf.String() + "\n" + buildRes.Log

	var promptTokens, completionTokens, totalTokens int64
	var retries int
	if p.llmProxy != nil {
		if usage, ok := p.llmProxy.PopBuildUsage(fmt.Sprintf("%d", buildID)); ok && usage.TotalTokens > 0 {
			promptTokens = int64(usage.PromptTokens)
			completionTokens = int64(usage.CompletionTokens)
			totalTokens = int64(usage.TotalTokens)
			retries = usage.RateLimitedRetries
		}
	}
	if totalTokens == 0 {
		promptTokens, completionTokens, totalTokens = ParseTokenUsage(fullLog)
	}

	_ = p.db.FinishBuildWithTokens(buildID, finalStatus, fullLog, buildRes.Error, promptTokens, completionTokens, totalTokens, 0, retries)
	buildKind := buildRes.BuildKind
	if buildRes.IsNoop {
		buildKind = "noop"
	} else if isHeavyMigration && (buildKind == "" || buildKind == "incremental") {
		buildKind = "migration"
	} else if buildKind == "" {
		buildKind = "incremental"
	}
	_ = p.db.UpdateBuildTelemetry(buildID, buildKind, buildRes.PagesUpdated, buildRes.PagesDeferred)

	if buildRes.Success && (buildRes.PagesUpdated > 0 || mode == BuildModeKnowledgeOnly) {
		p.mu.Lock()
		cb := p.onRepoWikiChanged
		p.mu.Unlock()
		if cb != nil {
			cb(repo.ID)
		}
	}
	if buildRes.Success && (buildRes.PagesUpdated > 0 || buildRes.GitHead != "") {
		p.mu.Lock()
		detailedCb := p.onRepoWikiDetailedChanged
		p.mu.Unlock()
		if detailedCb != nil {
			wDir := repo.WikiDir
			if wDir == "" && repo.LocalPath != "" {
				wDir = filepath.Join(repo.LocalPath, "openwiki")
			}
			detailedCb(RepoWikiChangeEvent{
				RepoID:       repo.ID,
				CommitSHA:    buildRes.GitHead,
				WikiDir:      wDir,
				ChangedFiles: gitChangedFiles,
				PagesUpdated: buildRes.PagesUpdated,
			})
		}
	}

	// Persist build log to disk_log file
	if p.logBaseDir != "" {
		_, _ = WriteBuildLogFile(p.logBaseDir, repo.ID, fullLog)
	}

	today := time.Now().Format("2006-01-02")
	_ = p.db.RecordDailyTokenUsage(&db.DailyTokenUsage{
		Date:             today,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      totalTokens,
		BuildCount:       1,
	})

	if buildRes.Success {
		_ = p.db.UpdateRepoStatus(repo.ID, "active")
	}

	if onProgress != nil {
		onProgress(finalStatus, 1.0, fullLog)
	}

	log.Printf("[pipeline][%s] Build %d finished: status=%s, partial=%v, duration=%ds, prompt_tokens=%d, completion_tokens=%d, total_tokens=%d, retries=%d",
		repo.ID, buildID, finalStatus, buildRes.Partial, durationSec, promptTokens, completionTokens, totalTokens, retries)

	return &PipelineResult{
		Success:            buildRes.Success,
		Status:             finalStatus,
		Log:                fullLog,
		Error:              buildRes.Error,
		PromptTokens:       promptTokens,
		CompletionTokens:   completionTokens,
		TotalTokens:        totalTokens,
		RateLimitedRetries: retries,
		DurationSec:        durationSec,
		GitHead:            buildRes.GitHead,
	}, nil
}

// CanSkipUnchangedBuild returns true only when no git updates exist, prior build succeeded,
// wiki & static outputs are complete, and no deferred subpages await enrichment.
func CanSkipUnchangedBuild(prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending bool) bool {
	return prevBuildSuccess && wikiComplete && staticComplete && !enrichmentPending
}

func (p *BuildPipeline) finishBuild(buildID int64, status, buildLog, buildErr string) {
	if buildID > 0 {
		_ = p.db.FinishBuild(buildID, status, buildLog, buildErr)
	}
}

// WriteBuildLogFile persists a repository build log to <logBaseDir>/builds/general/<repoID>.log,
// creating any intermediate subdirectories required when repoID contains slashes (e.g. "bxbank/DEO/xone-auth").
func WriteBuildLogFile(logBaseDir, repoID, fullLog string) (string, error) {
	buildDir := filepath.Join(logBaseDir, "builds", "general")
	logFilePath := filepath.Join(buildDir, fmt.Sprintf("%s.log", repoID))
	if err := os.MkdirAll(filepath.Dir(logFilePath), 0755); err != nil {
		return "", err
	}
	if err := os.WriteFile(logFilePath, []byte(fullLog), 0644); err != nil {
		return "", err
	}
	return logFilePath, nil
}
