package config

import (
	"path/filepath"
	"testing"
)

func TestDefaultQAMemoryGuardrails(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.QAIdleTimeoutSec != 1800 {
		t.Fatalf("expected default QAIdleTimeoutSec=1800, got %d", cfg.QAIdleTimeoutSec)
	}
	if cfg.QAMaxActiveWorkers != 4 {
		t.Fatalf("expected default QAMaxActiveWorkers=4, got %d", cfg.QAMaxActiveWorkers)
	}
	if cfg.QANodeMaxOldSpaceMB != 1024 {
		t.Fatalf("expected default QANodeMaxOldSpaceMB=1024, got %d", cfg.QANodeMaxOldSpaceMB)
	}
}

func TestLoadOverridesQAMemoryGuardrailsFromEnv(t *testing.T) {
	t.Setenv("QA_IDLE_TIMEOUT_SEC", "900")
	t.Setenv("QA_MAX_ACTIVE_WORKERS", "6")
	t.Setenv("QA_NODE_MAX_OLD_SPACE_MB", "1536")

	cfg, err := Load(filepath.Join(t.TempDir(), "nonexistent.json"))
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.QAIdleTimeoutSec != 900 {
		t.Fatalf("expected QAIdleTimeoutSec=900, got %d", cfg.QAIdleTimeoutSec)
	}
	if cfg.QAMaxActiveWorkers != 6 {
		t.Fatalf("expected QAMaxActiveWorkers=6, got %d", cfg.QAMaxActiveWorkers)
	}
	if cfg.QANodeMaxOldSpaceMB != 1536 {
		t.Fatalf("expected QANodeMaxOldSpaceMB=1536, got %d", cfg.QANodeMaxOldSpaceMB)
	}
}
