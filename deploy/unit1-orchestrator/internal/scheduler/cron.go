package scheduler

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/openwiki/orchestrator/internal/db"
	"github.com/robfig/cron/v3"
)

// Scheduler manages cron-based wiki build jobs for all registered repos.
type Scheduler struct {
	cron          *cron.Cron
	db            *db.DB
	builder       *Builder
	pipeline      *BuildPipeline
	limiter       *DynamicRateLimiter
	batchSched    *BatchScheduler
	mu            sync.Mutex
	entries       map[string]cron.EntryID // repo_id -> cron entry ID
	runningBuilds map[string]int64        // repo_id -> active buildID
}

// NewScheduler creates a new Scheduler using the global database.
func NewScheduler(builder *Builder) *Scheduler {
	database := db.GetDB()
	limiter := NewDynamicRateLimiter(2)
	pipeline := NewBuildPipeline(database, builder, limiter)
	batchSched := NewBatchScheduler(database, pipeline, limiter)

	return &Scheduler{
		cron:          cron.New(),
		db:            database,
		builder:       builder,
		pipeline:      pipeline,
		limiter:       limiter,
		batchSched:    batchSched,
		entries:       make(map[string]cron.EntryID),
		runningBuilds: make(map[string]int64),
	}
}

// GetBuilder returns the Scheduler's builder instance.
func (s *Scheduler) GetBuilder() *Builder {
	return s.builder
}

// GetDB returns the underlying DB instance.
func (s *Scheduler) GetDB() *db.DB {
	return s.db
}

// GetBatchScheduler returns the BatchScheduler instance.
func (s *Scheduler) GetBatchScheduler() *BatchScheduler {
	return s.batchSched
}

// GetRateLimiter returns the DynamicRateLimiter instance.
func (s *Scheduler) GetRateLimiter() *DynamicRateLimiter {
	return s.limiter
}

// GetPipeline returns the BuildPipeline instance.
func (s *Scheduler) GetPipeline() *BuildPipeline {
	return s.pipeline
}

// New creates a new Scheduler with explicit database and builder.
func New(database *db.DB, builder *Builder) *Scheduler {
	limiter := NewDynamicRateLimiter(2)
	pipeline := NewBuildPipeline(database, builder, limiter)
	batchSched := NewBatchScheduler(database, pipeline, limiter)

	return &Scheduler{
		cron:          cron.New(),
		db:            database,
		builder:       builder,
		pipeline:      pipeline,
		limiter:       limiter,
		batchSched:    batchSched,
		entries:       make(map[string]cron.EntryID),
		runningBuilds: make(map[string]int64),
	}
}

// AddRepoJob registers a cron job for a newly registered repo.
func (s *Scheduler) AddRepoJob(repo *db.Repo) error {
	if repo == nil {
		return fmt.Errorf("repo is nil")
	}
	return s.addJob(*repo)
}

// Start loads all active repos from the database, registers their cron jobs, and starts the scheduler.
func (s *Scheduler) Start() error {
	// Clean up stale 'running' build records from previous daemon crashes/restarts
	_ = db.CleanStaleBuilds()

	repos, err := s.db.ListRepos()
	if err != nil {
		return fmt.Errorf("list repos: %w", err)
	}

	for _, repo := range repos {
		if repo.Status != "active" {
			continue
		}
		if err := s.addJob(repo); err != nil {
			log.Printf("[scheduler] skip repo %s: %v", repo.ID, err)
		}
	}

	s.cron.Start()
	log.Printf("[scheduler] started with %d active repo jobs", len(s.entries))

	if s.batchSched != nil {
		s.batchSched.AutoResumeLatestBatch()
	}
	return nil
}

// Stop gracefully stops the scheduler.
func (s *Scheduler) Stop() {
	s.cron.Stop()
}

// TriggerBuild manually triggers a build for a specific repo using the default BuildModeFull.
func (s *Scheduler) TriggerBuild(repoID string) error {
	return s.TriggerBuildWithMode(repoID, BuildModeFull)
}

// TriggerBuildWithMode manually triggers a build for a specific repo with the given BuildMode.
func (s *Scheduler) TriggerBuildWithMode(repoID string, mode BuildMode) error {
	repo, err := s.db.GetRepo(repoID)
	if err != nil || repo == nil {
		return fmt.Errorf("repo not found: %s", repoID)
	}
	go s.runBuildWithMode(*repo, true, mode)
	return nil
}

// addJob registers a cron entry for the given repo.
func (s *Scheduler) addJob(repo db.Repo) error {
	schedule := repo.Schedule
	if schedule == "" || schedule == "manual" {
		log.Printf("[scheduler] repo %s has manual/empty schedule, skipping cron registration", repo.ID)
		return nil
	}

	// Auto-stagger optimization: if schedule is "staggered" or the legacy uniform "0 2 * * *",
	// automatically compute a deterministic staggered night schedule across 01:00 ~ 05:00
	if schedule == "staggered" || schedule == "0 2 * * *" {
		staggered := ComputeStaggeredSchedule(repo.ID, DefaultNightWindowStart, DefaultNightWindowEnd)
		log.Printf("[scheduler] auto-staggered night schedule for repo %s: %s (replaced: %s)", repo.ID, staggered, schedule)
		schedule = staggered
	}

	r := repo // capture for closure
	entryID, err := s.cron.AddFunc(schedule, func() {
		s.runBuild(r, false)
	})
	if err != nil {
		return fmt.Errorf("invalid cron %q: %w", schedule, err)
	}

	s.mu.Lock()
	s.entries[repo.ID] = entryID
	s.mu.Unlock()

	log.Printf("[scheduler] registered repo %s with schedule %q", repo.ID, schedule)
	return nil
}

// AddCustomCron registers an arbitrary cron job (e.g. daily dirty-project digest aggregation).
func (s *Scheduler) AddCustomCron(spec string, fn func()) error {
	_, err := s.cron.AddFunc(spec, fn)
	return err
}

// RemoveRepoJob removes a registered cron entry for a repo.
func (s *Scheduler) RemoveRepoJob(repoID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entryID, exists := s.entries[repoID]; exists {
		s.cron.Remove(entryID)
		delete(s.entries, repoID)
		log.Printf("[scheduler] removed cron job for repo %s", repoID)
	}
}

// UpdateRepoJob updates the cron schedule for an existing repo.
func (s *Scheduler) UpdateRepoJob(repo *db.Repo) error {
	if repo == nil {
		return fmt.Errorf("repo is nil")
	}
	s.RemoveRepoJob(repo.ID)
	return s.addJob(*repo)
}

// runBuild executes the full build pipeline for a single repo using default BuildModeFull.
func (s *Scheduler) runBuild(repo db.Repo, force bool) {
	s.runBuildWithMode(repo, force, BuildModeFull)
}

// runBuildWithMode executes the build pipeline for a single repo with the specified BuildMode.
func (s *Scheduler) runBuildWithMode(repo db.Repo, force bool, mode BuildMode) {
	if s.pipeline != nil && s.limiter != nil {
		ctx := context.Background()
		var prefetched *GitStatus
		if !force && mode == BuildModeFull {
			skipRes := s.pipeline.TryFastSkip(ctx, &repo)
			if skipRes.Skipped || skipRes.AlreadyRunning {
				return
			}
			prefetched = skipRes.GitStatus
		}
		slot, err := s.limiter.AcquireSlot(ctx)
		if err != nil {
			log.Printf("[scheduler][%s] Failed to acquire rate limiter slot: %v", repo.ID, err)
			return
		}
		defer s.limiter.ReleaseSlot(slot)

		_, _ = s.pipeline.ExecuteWithOptions(ctx, &repo, ExecuteOptions{
			Force:               force,
			Slot:                slot,
			Mode:                mode,
			PrefetchedGitStatus: prefetched,
		}, nil)
		return
	}
	s.mu.Lock()
	if activeID, running := s.runningBuilds[repo.ID]; running {
		s.mu.Unlock()
		log.Printf("[build][%s] build already in progress (build_id=%d), skipping duplicate trigger", repo.ID, activeID)
		return
	}
	buildID, _ := s.db.CreateBuild(repo.ID, "", "running")
	s.runningBuilds[repo.ID] = buildID
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.runningBuilds, repo.ID)
		s.mu.Unlock()
	}()

	log.Printf("[build] starting build for repo %s (force=%v, build_id=%d)", repo.ID, force, buildID)

	// Step 1: Git Clone if local directory does not exist
	var logBuf strings.Builder
	logBuf.WriteString(fmt.Sprintf("=== Step 1: Git Checkout (%s) ===\n", repo.Branch))
	_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")

	gitDir := filepath.Join(repo.LocalPath, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		msg := fmt.Sprintf("Local path %s does not exist. Cloning from %s...", repo.LocalPath, repo.GitURL)
		log.Printf("[build][%s] %s", repo.ID, msg)
		logBuf.WriteString(msg + "\n")
		_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")

		if err := os.MkdirAll(filepath.Dir(repo.LocalPath), 0755); err != nil {
			errStr := fmt.Sprintf("failed to create directory %s: %v", repo.LocalPath, err)
			log.Printf("[build][%s] %s", repo.ID, errStr)
			s.finishBuild(buildID, "failed", logBuf.String(), errStr)
			return
		}
		if err := GitClone(repo.GitURL, repo.LocalPath, repo.Branch); err != nil {
			errStr := fmt.Sprintf("git clone failed: %v", err)
			log.Printf("[build][%s] %s", repo.ID, errStr)
			s.finishBuild(buildID, "failed", logBuf.String(), errStr)
			return
		}
		logBuf.WriteString("Git clone completed successfully.\n")
		_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")
		log.Printf("[build][%s] git clone succeeded", repo.ID)
	} else if !force {
		// Check for updates if not forced by manual trigger
		status, err := GitFetchAndDiff(repo.LocalPath, repo.Branch)
		if err != nil {
			errStr := fmt.Sprintf("git fetch failed: %v", err)
			log.Printf("[build][%s] %s", repo.ID, errStr)
			s.finishBuild(buildID, "failed", logBuf.String(), errStr)
			return
		}
		if !status.HasUpdates {
			var prevBuildSuccess bool
			if s.db != nil {
				if latest, err := s.db.GetLatestFinishedBuild(repo.ID); err == nil && latest != nil {
					prevBuildSuccess = (latest.Status == "completed" || latest.Status == "success" || latest.Status == "skipped")
				}
			}
			wikiComplete := s.builder.IsWikiComplete(repo.WikiDir)
			staticComplete := s.builder.IsStaticOutputComplete(repo.ID)
			enrichmentPending := s.builder.IsWikiEnrichmentPending(repo.WikiDir)
			if CanSkipUnchangedBuild(prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending) {
				logBuf.WriteString(fmt.Sprintf("No updates detected (HEAD=%s) and build output is complete.\n", status.LocalHead))
				log.Printf("[build][%s] no updates (HEAD=%s), skipping", repo.ID, status.LocalHead)
				s.finishBuild(buildID, "skipped", logBuf.String(), "")
				return
			}
			regenMsg := fmt.Sprintf("No git updates (HEAD=%s), but prior build/output is incomplete or pending enrichment (prev_ok=%v, wiki_ok=%v, static_ok=%v, enrich_pending=%v); skipping git pull and regenerating.\n",
				status.LocalHead, prevBuildSuccess, wikiComplete, staticComplete, enrichmentPending)
			logBuf.WriteString(regenMsg)
			log.Printf("[build][%s] %s", repo.ID, strings.TrimSpace(regenMsg))
			_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")
		} else {
			if err := GitPull(repo.LocalPath, repo.Branch); err != nil {
				errStr := fmt.Sprintf("git pull failed: %v", err)
				log.Printf("[build][%s] %s", repo.ID, errStr)
				s.finishBuild(buildID, "failed", logBuf.String(), errStr)
				return
			}
			logBuf.WriteString("Git pull completed successfully.\n")
			_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")
		}
	} else {
		// Manual trigger: attempt pull if repo exists
		logBuf.WriteString("Manual trigger forced build. Pulling latest code...\n")
		_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")
		if err := GitPull(repo.LocalPath, repo.Branch); err != nil {
			msg := fmt.Sprintf("Git pull warning: %v (continuing build with local code)\n", err)
			log.Printf("[build][%s] %s", repo.ID, msg)
			logBuf.WriteString(msg)
			_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")
		} else {
			logBuf.WriteString("Git pull completed successfully.\n")
			_ = s.db.UpdateBuildLog(buildID, logBuf.String(), "")
		}
	}

	// Step 2, 3 & 4: OpenWiki Init + Update + Static Export
	result := s.builder.BuildRepo(repo.ID, repo.LocalPath, repo.WikiDir, func(currentLog string) {
		fullLog := logBuf.String() + "\n" + currentLog
		_ = s.db.UpdateBuildLog(buildID, fullLog, "")
	})

	finalStatus := "success"
	if !result.Success {
		finalStatus = "failed"
	}

	fullLog := logBuf.String() + "\n" + result.Log
	s.finishBuild(buildID, finalStatus, fullLog, result.Error)
	_ = s.db.UpdateRepoStatus(repo.ID, "active")
	log.Printf("[build][%s] build completed with status %s", repo.ID, finalStatus)
}

func (s *Scheduler) finishBuild(buildID int64, status, buildLog, buildErr string) {
	if buildID > 0 {
		_ = s.db.FinishBuild(buildID, status, buildLog, buildErr)
	}
}

// recordBuild is a helper for recording a build without the full pipeline.
func (s *Scheduler) recordBuild(repoID, gitHead, status, buildLog, buildErr string) {
	id, _ := s.db.CreateBuild(repoID, gitHead, status)
	if id > 0 && status != "pending" {
		_ = s.db.FinishBuild(id, status, buildLog, buildErr)
	}
}
