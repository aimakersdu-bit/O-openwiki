package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/openwiki/orchestrator/internal/api"
	"github.com/openwiki/orchestrator/internal/config"
	"github.com/openwiki/orchestrator/internal/db"
	"github.com/openwiki/orchestrator/internal/knowledge"
	"github.com/openwiki/orchestrator/internal/mcp"
	"github.com/openwiki/orchestrator/internal/qa"
	"github.com/openwiki/orchestrator/internal/scheduler"
)

func main() {
	syscall.Umask(0022)

	configPath := flag.String("config", "config.yaml", "Path to configuration file")
	flag.Parse()

	log.Println("Starting openwiki-orchestrator (Unit 1)...")

	// Load configuration
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Printf("Warning: failed to load config file: %v. Using default settings.", err)
		cfg = config.DefaultConfig()
	}

	// Initialize MySQL Database
	dbDSN := cfg.DBDSN
	if dbDSN == "" {
		log.Fatalf("DB_DSN is required (MySQL DSN, e.g. openwiki:pass@tcp(127.0.0.1:3306)/openwiki?parseTime=true)")
	}
	if err := db.InitDBWithOptions(dbDSN, cfg.DBAutoMigrate); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer db.CloseDB()
	log.Printf("Database initialized (MySQL, auto_migrate=%v)", cfg.DBAutoMigrate)

	// Initialize Dual-State Knowledge Governance managers
	knowledgeBaseDir := filepath.Join(filepath.Dir(cfg.StaticOutputDir), "knowledge-repos")
	if strings.TrimSpace(cfg.OpenwikiHomeDir) != "" && strings.TrimSpace(cfg.StaticOutputDir) == "" {
		knowledgeBaseDir = filepath.Join(cfg.OpenwikiHomeDir, "knowledge-repos")
	}
	staticGitOps := knowledge.NewStaticGitOpsManager(knowledgeBaseDir)
	dynPub := knowledge.NewDynamicGitPublisher(knowledgeBaseDir, 0)
	if kCfg, err := db.GetDB().GetKnowledgeReposConfig(); err == nil && kCfg != nil {
		dynPub.Configure(kCfg.DynamicEnabled, kCfg.DynamicGitURL, kCfg.DynamicBranch)
	}
	dynPub.Start()
	defer dynPub.Stop()
	driftEngine := knowledge.NewDriftTriggerEngine(db.GetDB())

	// Create builder, runner, pool, scheduler
	builder := scheduler.NewBuilder(cfg.OpenwikiCLI, cfg.VendorAssetsDir, cfg.OpenwikiDistDir, cfg.StaticOutputDir, cfg.DefaultLanguage)
	builder.OpenwikiModel = cfg.OpenwikiModel
	builder.SetHumanStaticMaterializer(func(repoID, wikiDir string) (int, error) {
		database := db.GetDB()
		if database == nil {
			return 0, nil
		}
		pages, err := database.ListRepoCustomPages(repoID)
		if err != nil {
			return 0, err
		}
		count := 0
		knowledgeRoot := filepath.Join(wikiDir, "knowledge")
		for _, p := range pages {
			if p.Kind != db.CustomPageKindHumanStatic {
				continue
			}
			rel, err := db.NormalizeCustomDocPath(db.CustomPageKindHumanStatic, p.DocPath)
			if err != nil {
				continue
			}
			dst := filepath.Join(knowledgeRoot, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return count, err
			}
			content := p.StaticContent
			if strings.TrimSpace(content) == "" {
				content = fmt.Sprintf("# %s\n", p.Title)
			}
			normalized := scheduler.NormalizeMarkdown(content, filepath.Base(dst))
			if err := os.WriteFile(dst, []byte(normalized), 0o644); err != nil {
				return count, err
			}
			count++
		}
		if staticGitOps != nil {
			if mirrored, mErr := staticGitOps.MirrorScopeToKnowledgeDir("repo", repoID, knowledgeRoot); mErr != nil {
				log.Printf("[knowledge] MirrorScopeToKnowledgeDir(%s) failed: %v", repoID, mErr)
			} else {
				count += mirrored
			}
		}
		return count, nil
	})
	builder.RepairStaticOutputDir()
	sched := scheduler.NewScheduler(builder)

	qaRunner := qa.NewRunner(cfg.OpenwikiCLI, time.Duration(cfg.QATimeoutSec)*time.Second)
	qaPool := qa.NewPool(qaRunner, cfg.MaxConcurrentQA)
	qaManager := qa.NewManager(cfg.QADaemonScript, cfg.QASocketDir, cfg.QAIdleTimeoutSec, cfg.OpenwikiDistDir)
	qaManager.SetMaxActiveWorkers(cfg.QAMaxActiveWorkers)
	qaManager.SetNodeMaxOldSpaceMB(cfg.QANodeMaxOldSpaceMB)
	defer qaManager.Close()

	// Start cron scheduler
	if err := sched.Start(); err != nil {
		log.Fatalf("Failed to start scheduler: %v", err)
	}
	defer sched.Stop()
	log.Println("Cron scheduler started successfully")

	// Create MCP server
	mcpServer := mcp.NewServer(cfg, db.GetDB(), qaManager)

	// Create API router
	server := api.NewServer(cfg, sched, qaPool, qaManager, mcpServer)
	server.SetKnowledgeGovernance(staticGitOps, dynPub, driftEngine)

	// Wire single-repo incremental update -> mark dependent projects dirty & sync registry
	if sched.GetPipeline() != nil {
		sched.GetPipeline().SetOnRepoWikiChanged(func(repoID string) {
			if err := db.GetDB().MarkProjectsDigestDirtyByRepo(repoID); err != nil {
				log.Printf("[project-linkage] MarkProjectsDigestDirtyByRepo(%s) failed: %v", repoID, err)
			}
			if err := server.SyncAllProjectWorkspacesRegistry(); err != nil {
				log.Printf("[project-linkage] SyncAllProjectWorkspacesRegistry failed: %v", err)
			}
		})
		sched.GetPipeline().SetOnRepoWikiDetailedChanged(func(ev scheduler.RepoWikiChangeEvent) {
			if dynPub != nil {
				dynPub.Enqueue(knowledge.DynamicPublishEvent{
					ScopeType:    "repo",
					ScopeID:      ev.RepoID,
					WikiDir:      ev.WikiDir,
					CommitSHA:    ev.CommitSHA,
					ChangedFiles: ev.ChangedFiles,
					PagesUpdated: ev.PagesUpdated,
				})
			}
			if driftEngine != nil {
				projectIDs, _ := db.GetDB().GetProjectIDsByRepoIDs([]string{ev.RepoID})
				if _, err := driftEngine.EvaluateDynamicUpdate(knowledge.DynamicUpdateSignal{
					RepoID:       ev.RepoID,
					ProjectIDs:   projectIDs,
					CommitSHA:    ev.CommitSHA,
					ChangedFiles: ev.ChangedFiles,
					PagesUpdated: ev.PagesUpdated,
				}); err != nil {
					log.Printf("[knowledge] EvaluateDynamicUpdate(%s) failed: %v", ev.RepoID, err)
				}
			}
		})
	}

	// Periodic static knowledge Git sync (every 10 minutes)
	if err := sched.AddCustomCron("*/10 * * * *", func() {
		kCfg, err := db.GetDB().GetKnowledgeReposConfig()
		if err != nil || kCfg == nil || strings.TrimSpace(kCfg.StaticGitURL) == "" {
			return
		}
		syncRes, err := staticGitOps.SyncFromRemote(kCfg.StaticGitURL, kCfg.StaticBranch, "")
		if err != nil {
			log.Printf("[knowledge-cron] static sync failed: %v", err)
			return
		}
		if _, err := server.ReconcileStaticKnowledgeIndex(syncRes.AfterSHA); err != nil {
			log.Printf("[knowledge-cron] reconcile index failed: %v", err)
		}
	}); err != nil {
		log.Printf("Warning: failed to register static knowledge sync cron: %v", err)
	}

	// Daily 06:00 review-cycle freshness sweep
	if err := sched.AddCustomCron("0 6 * * *", func() {
		if count, err := driftEngine.RunCycleFreshnessSweep(time.Now().UTC()); err != nil {
			log.Printf("[knowledge-cron] freshness sweep failed: %v", err)
		} else if count > 0 {
			log.Printf("[knowledge-cron] freshness sweep marked %d doc(s) stale", count)
		}
	}); err != nil {
		log.Printf("Warning: failed to register freshness sweep cron: %v", err)
	}

	// Daily 05:30 dirty-project digest aggregation (after 01:00~05:00 single-repo window)
	if err := sched.AddCustomCron("30 5 * * *", func() {
		server.EnqueueDirtyProjects()
	}); err != nil {
		log.Printf("Warning: failed to register 05:30 project digest cron: %v", err)
	}

	// Sync wiki-workspaces.json on startup for immediate federated retrieval
	if err := server.SyncAllProjectWorkspacesRegistry(); err != nil {
		log.Printf("Warning: initial SyncAllProjectWorkspacesRegistry failed: %v", err)
	}

	// Recover interrupted migrations on startup
	if server.GetMigrator() != nil {
		if err := server.GetMigrator().ResumeOnRestart(); err != nil {
			log.Printf("Warning: ResumeOnRestart failed: %v", err)
		}
	}

	addr := cfg.ListenAddr
	if addr == "" {
		addr = ":3000"
	}
	httpServer := &http.Server{
		Addr:    addr,
		Handler: server,
	}

	// Listen in goroutine
	go func() {
		log.Printf("Orchestrator HTTP API listening on %s", addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// Graceful shutdown handling
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	log.Println("Shutting down orchestrator server gracefully...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("HTTP shutdown error: %v", err)
	}
	log.Println("Orchestrator stopped.")
}
