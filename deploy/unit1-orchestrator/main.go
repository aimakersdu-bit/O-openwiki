package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/openwiki/orchestrator/internal/api"
	"github.com/openwiki/orchestrator/internal/config"
	"github.com/openwiki/orchestrator/internal/db"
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

	// Create builder, runner, pool, scheduler
	builder := scheduler.NewBuilder(cfg.OpenwikiCLI, cfg.VendorAssetsDir, cfg.OpenwikiDistDir, cfg.StaticOutputDir, cfg.DefaultLanguage)
	builder.OpenwikiModel = cfg.OpenwikiModel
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
