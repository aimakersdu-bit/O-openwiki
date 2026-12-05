package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openwiki/orchestrator/internal/config"
	"github.com/openwiki/orchestrator/internal/qa"
)

func TestQAWorkersAndHealthStatsEndpoint(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := qa.NewManager("scripts/qa-daemon.js", t.TempDir(), 1800, "")
	defer mgr.Close()
	mgr.SetMaxActiveWorkers(4)
	mgr.SetNodeMaxOldSpaceMB(1024)

	srv := NewServer(cfg, nil, nil, mgr, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/qa/workers", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/qa/workers, got %d", rec.Code)
	}

	var stats qa.ManagerStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode /api/qa/workers: %v", err)
	}
	if stats.MaxWorkers != 4 || stats.NodeMaxOldSpace != 1024 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	recH := httptest.NewRecorder()
	srv.ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recH.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/health, got %d", recH.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(recH.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /api/health: %v", err)
	}
	if _, ok := health["qa_workers"]; !ok {
		t.Fatalf("expected /api/health to include qa_workers summary, got %+v", health)
	}
}

