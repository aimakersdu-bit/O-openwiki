package db

import (
	"strings"
	"testing"
)

func TestNormalizeProjectDocPathAndMCPTokenHashing(t *testing.T) {
	got, err := NormalizeProjectDocPath("/ops/runbook.md")
	if err != nil || got != "ops/runbook.md" {
		t.Fatalf("expected ops/runbook.md, got %q err=%v", got, err)
	}
	for _, bad := range []string{"", "../secret.md", ".hidden/a.md", "notes.txt"} {
		if _, err := NormalizeProjectDocPath(bad); err == nil {
			t.Fatalf("expected %q rejected", bad)
		}
	}

	raw, hash, prefix, err := GenerateMCPToken()
	if err != nil {
		t.Fatalf("GenerateMCPToken failed: %v", err)
	}
	if !strings.HasPrefix(raw, "owm_") || len(hash) != 64 || !strings.HasPrefix(raw, strings.TrimSuffix(prefix, "...")) {
		t.Fatalf("unexpected token format: raw=%q hash=%q prefix=%q", raw, hash, prefix)
	}
	if HashMCPToken(raw) != hash {
		t.Fatalf("HashMCPToken mismatch")
	}
}

