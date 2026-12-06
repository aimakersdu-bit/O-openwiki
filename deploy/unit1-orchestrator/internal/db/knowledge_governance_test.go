package db

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeKnowledgeReposConfig(t *testing.T) {
	// Empty map should apply sensible defaults.
	def := NormalizeKnowledgeReposConfig(nil)
	if def.StaticBranch != "main" {
		t.Fatalf("expected default StaticBranch 'main', got %q", def.StaticBranch)
	}
	if def.SyncIntervalMin != 10 {
		t.Fatalf("expected default SyncIntervalMin 10, got %d", def.SyncIntervalMin)
	}
	if def.DynamicEnabled {
		t.Fatalf("expected default DynamicEnabled false")
	}
	if def.DynamicBranch != "main" {
		t.Fatalf("expected default DynamicBranch 'main', got %q", def.DynamicBranch)
	}

	// Valid populated map should trim whitespace and parse values.
	cfg := NormalizeKnowledgeReposConfig(map[string]string{
		"static_knowledge_git_url":           "  https://git.example.com/static.git  ",
		"static_knowledge_git_branch":        "  release/v1 ",
		"static_knowledge_sync_interval_min": "25",
		"static_knowledge_webhook_secret":    "  s3cr3t  ",
		"dynamic_knowledge_git_enabled":      "true",
		"dynamic_knowledge_git_url":          " https://git.example.com/dynamic.git ",
		"dynamic_knowledge_git_branch":       " develop ",
		"static_knowledge_last_sync_at":      "2026-12-06 08:00:00",
		"static_knowledge_last_head_sha":     "abc123def456",
	})
	if cfg.StaticGitURL != "https://git.example.com/static.git" {
		t.Fatalf("unexpected StaticGitURL: %q", cfg.StaticGitURL)
	}
	if cfg.StaticBranch != "release/v1" {
		t.Fatalf("unexpected StaticBranch: %q", cfg.StaticBranch)
	}
	if cfg.SyncIntervalMin != 25 {
		t.Fatalf("unexpected SyncIntervalMin: %d", cfg.SyncIntervalMin)
	}
	if cfg.WebhookSecret != "s3cr3t" {
		t.Fatalf("unexpected WebhookSecret: %q", cfg.WebhookSecret)
	}
	if !cfg.DynamicEnabled {
		t.Fatalf("expected DynamicEnabled true")
	}
	if cfg.DynamicGitURL != "https://git.example.com/dynamic.git" {
		t.Fatalf("unexpected DynamicGitURL: %q", cfg.DynamicGitURL)
	}
	if cfg.DynamicBranch != "develop" {
		t.Fatalf("unexpected DynamicBranch: %q", cfg.DynamicBranch)
	}
	if cfg.LastStaticSyncAt != "2026-12-06 08:00:00" || cfg.LastStaticHeadSHA != "abc123def456" {
		t.Fatalf("unexpected sync status: %+v", cfg)
	}

	// Invalid or non-positive interval should fall back to 10.
	bad := NormalizeKnowledgeReposConfig(map[string]string{
		"static_knowledge_sync_interval_min": "-5",
		"dynamic_knowledge_git_enabled":      "1",
	})
	if bad.SyncIntervalMin != 10 {
		t.Fatalf("expected fallback SyncIntervalMin 10, got %d", bad.SyncIntervalMin)
	}
	if !bad.DynamicEnabled {
		t.Fatalf("expected '1' to parse as DynamicEnabled true")
	}
}

func TestTruncateDiffExcerpt(t *testing.T) {
	short := "short diff\n+line"
	if got := TruncateDiffExcerpt(short, 100); got != short {
		t.Fatalf("expected short diff unchanged, got %q", got)
	}

	// Multi-byte UTF-8 characters must not be split mid-rune.
	long := strings.Repeat("中文diff内容", 20)
	got := TruncateDiffExcerpt(long, 32)
	if len(got) > 32 {
		t.Fatalf("expected truncated len <= 32, got %d", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("expected valid UTF-8 after truncation")
	}
	if got == "" {
		t.Fatalf("expected non-empty truncated string")
	}

	// Default maxBytes when <= 0 should use MaxDiffExcerptBytes.
	huge := strings.Repeat("a", MaxDiffExcerptBytes+500)
	gotDefault := TruncateDiffExcerpt(huge, 0)
	if len(gotDefault) > MaxDiffExcerptBytes {
		t.Fatalf("expected len <= %d, got %d", MaxDiffExcerptBytes, len(gotDefault))
	}
}
