package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeCustomDocPathRejectsUnsafeAndReservedPaths(t *testing.T) {
	got, err := NormalizeCustomDocPath("ai_dynamic", "workflows/clearing.md")
	if err != nil || got != "/openwiki/workflows/clearing.md" {
		t.Fatalf("expected /openwiki/workflows/clearing.md, got %q err=%v", got, err)
	}
	got2, err := NormalizeCustomDocPath("ai_dynamic", "/openwiki/concepts/ledger.md")
	if err != nil || got2 != "/openwiki/concepts/ledger.md" {
		t.Fatalf("expected /openwiki/concepts/ledger.md, got %q err=%v", got2, err)
	}
	// AI dynamic page must not target human-owned knowledge/ or reserved files
	for _, bad := range []string{
		"../../etc/passwd",
		"quickstart.md",
		"INSTRUCTIONS.md",
		"index.md",
		"log.md",
		"knowledge/manual.md",
		"/openwiki/knowledge/manual.md",
		".claims/x.md",
		"workflows/noext.txt",
	} {
		if _, err := NormalizeCustomDocPath("ai_dynamic", bad); err == nil {
			t.Fatalf("expected ai_dynamic path %q rejected", bad)
		}
	}

	// Human static page normalizes cleanly to relative path under knowledge/
	hgot, err := NormalizeCustomDocPath("human_static", "ops/runbook.md")
	if err != nil || hgot != "ops/runbook.md" {
		t.Fatalf("expected ops/runbook.md, got %q err=%v", hgot, err)
	}
	hgot2, err := NormalizeCustomDocPath("human_static", "/openwiki/knowledge/billing-rules.md")
	if err != nil || hgot2 != "billing-rules.md" {
		t.Fatalf("expected billing-rules.md, got %q err=%v", hgot2, err)
	}
	for _, bad := range []string{"../escape.md", ".hidden.md", "file.txt", ""} {
		if _, err := NormalizeCustomDocPath("human_static", bad); err == nil {
			t.Fatalf("expected human_static path %q rejected", bad)
		}
	}
}

func TestSyncRepoInstructionsFileWritesAndClears(t *testing.T) {
	wikiDir := t.TempDir()
	if err := SyncRepoInstructionsFile(wikiDir, "重点梳理清结算资金流与差错冲正机制。"); err != nil {
		t.Fatalf("SyncRepoInstructionsFile failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(wikiDir, "INSTRUCTIONS.md"))
	if err != nil || string(raw) != "重点梳理清结算资金流与差错冲正机制。\n" {
		t.Fatalf("unexpected INSTRUCTIONS.md content: %q err=%v", string(raw), err)
	}

	// Clearing instructions removes INSTRUCTIONS.md cleanly
	if err := SyncRepoInstructionsFile(wikiDir, "   "); err != nil {
		t.Fatalf("clear instructions failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wikiDir, "INSTRUCTIONS.md")); !os.IsNotExist(err) {
		t.Fatalf("expected INSTRUCTIONS.md removed when instructions cleared")
	}
}

