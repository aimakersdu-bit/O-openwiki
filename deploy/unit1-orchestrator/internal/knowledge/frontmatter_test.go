package knowledge

import (
	"strings"
	"testing"
)

func TestEncodeDecodeRepoScopeKey(t *testing.T) {
	raw := "bxbank/DEO/xone-auth"
	encoded := EncodeRepoScopeKey(raw)
	if encoded != "bxbank__DEO__xone-auth" {
		t.Fatalf("EncodeRepoScopeKey(%q) = %q, want %q", raw, encoded, "bxbank__DEO__xone-auth")
	}

	decoded := DecodeRepoScopeKey(encoded)
	if decoded != raw {
		t.Fatalf("DecodeRepoScopeKey(%q) = %q, want %q", encoded, decoded, raw)
	}

	// Trimming whitespace and leading/trailing slashes
	if got := EncodeRepoScopeKey("  /bxbank/DEO/xone-auth/  "); got != "bxbank__DEO__xone-auth" {
		t.Fatalf("EncodeRepoScopeKey trimmed = %q, want %q", got, "bxbank__DEO__xone-auth")
	}
}

func TestSanitizeRelPath(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		"../secret.md",
		"/etc/passwd",
		"rules/../../secret.md",
		`rules\clearing.md`,
		"rules/\x00bad.md",
		".",
		"./",
	}
	for _, p := range invalid {
		if got, err := SanitizeRelPath(p); err == nil {
			t.Fatalf("SanitizeRelPath(%q) = %q, nil; want error", p, got)
		}
	}

	valid := []struct {
		in   string
		want string
	}{
		{"rules/clearing.md", "rules/clearing.md"},
		{"./rules/clearing.md", "rules/clearing.md"},
		{"overview.md", "overview.md"},
	}
	for _, tc := range valid {
		got, err := SanitizeRelPath(tc.in)
		if err != nil {
			t.Fatalf("SanitizeRelPath(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("SanitizeRelPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestComputeDocID(t *testing.T) {
	id1 := ComputeDocID("repo", "bxbank/DEO/xone-auth", "rules/clearing.md")
	id2 := ComputeDocID("repo", "bxbank/DEO/xone-auth", "rules/clearing.md")
	id3 := ComputeDocID("global", "default", "rules/clearing.md")

	if len(id1) != 24 {
		t.Fatalf("ComputeDocID length = %d, want 24", len(id1))
	}
	if id1 != id2 {
		t.Fatalf("ComputeDocID not deterministic: %q != %q", id1, id2)
	}
	if id1 == id3 {
		t.Fatalf("ComputeDocID collision between different scopes: %q", id1)
	}
}

func TestParseAndStampFrontmatter(t *testing.T) {
	raw := `---
title: Clearing Rules
owner: alice
status: pending_review
review_cycle_days: 30
last_reviewed_at: 2026-01-01
watch_mode: manual
watch_repos:
  - bxbank/DEO/xone-auth
  - bxbank/DEO/xone-core
watch_paths:
  - internal/clearing/
  - pkg/auth/
watch_dynamic_docs: true
---
# Clearing Rules

Body content here.
`

	fm, body := ParseFrontmatter(raw, "rules/clearing.md")
	if fm.Title != "Clearing Rules" {
		t.Fatalf("Title = %q, want %q", fm.Title, "Clearing Rules")
	}
	if fm.Owner != "alice" {
		t.Fatalf("Owner = %q, want %q", fm.Owner, "alice")
	}
	if fm.Status != "pending_review" {
		t.Fatalf("Status = %q, want %q", fm.Status, "pending_review")
	}
	if fm.ReviewCycleDays != 30 {
		t.Fatalf("ReviewCycleDays = %d, want 30", fm.ReviewCycleDays)
	}
	if fm.LastReviewedAt != "2026-01-01" {
		t.Fatalf("LastReviewedAt = %q, want %q", fm.LastReviewedAt, "2026-01-01")
	}
	if fm.WatchMode != "manual" {
		t.Fatalf("WatchMode = %q, want %q", fm.WatchMode, "manual")
	}
	if len(fm.WatchRepos) != 2 || fm.WatchRepos[0] != "bxbank/DEO/xone-auth" || fm.WatchRepos[1] != "bxbank/DEO/xone-core" {
		t.Fatalf("WatchRepos = %#v, want 2 items", fm.WatchRepos)
	}
	if len(fm.WatchPaths) != 2 || fm.WatchPaths[0] != "internal/clearing/" || fm.WatchPaths[1] != "pkg/auth/" {
		t.Fatalf("WatchPaths = %#v, want 2 items", fm.WatchPaths)
	}
	if !fm.WatchDynamicDocs {
		t.Fatalf("WatchDynamicDocs = false, want true")
	}
	if !strings.Contains(body, "Body content here.") {
		t.Fatalf("body missing expected content: %q", body)
	}
	if strings.Contains(body, "review_cycle_days:") {
		t.Fatalf("body should not contain frontmatter YAML: %q", body)
	}

	stamped := StampReviewedAt(raw, "rules/clearing.md", "2026-12-06", "bob")
	fm2, body2 := ParseFrontmatter(stamped, "rules/clearing.md")
	if fm2.LastReviewedAt != "2026-12-06" {
		t.Fatalf("stamped LastReviewedAt = %q, want %q", fm2.LastReviewedAt, "2026-12-06")
	}
	if fm2.Status != "approved" {
		t.Fatalf("stamped Status = %q, want %q", fm2.Status, "approved")
	}
	if fm2.Owner != "bob" {
		t.Fatalf("stamped Owner = %q, want %q", fm2.Owner, "bob")
	}
	if !strings.Contains(body2, "Body content here.") {
		t.Fatalf("stamped body missing expected content: %q", body2)
	}
}

func TestParseFrontmatterFallbacksAndDefaults(t *testing.T) {
	rawWithHeading := "# My Heading Title\n\nSome text."
	fm, body := ParseFrontmatter(rawWithHeading, "docs/fallback-name.md")
	if fm.Title != "My Heading Title" {
		t.Fatalf("Title = %q, want %q", fm.Title, "My Heading Title")
	}
	if fm.Status != "approved" {
		t.Fatalf("Status = %q, want %q", fm.Status, "approved")
	}
	if fm.ReviewCycleDays != 90 {
		t.Fatalf("ReviewCycleDays = %d, want 90", fm.ReviewCycleDays)
	}
	if fm.WatchMode != "auto" {
		t.Fatalf("WatchMode = %q, want %q", fm.WatchMode, "auto")
	}
	if body != rawWithHeading {
		t.Fatalf("body = %q, want %q", body, rawWithHeading)
	}

	rawNoHeading := "Just plain text."
	fm2, _ := ParseFrontmatter(rawNoHeading, "docs/fallback-name.md")
	if fm2.Title != "fallback-name" {
		t.Fatalf("Title = %q, want %q", fm2.Title, "fallback-name")
	}

	ensured := EnsureFrontmatter(rawNoHeading, "docs/fallback-name.md", "team-core")
	fm3, body3 := ParseFrontmatter(ensured, "docs/fallback-name.md")
	if fm3.Owner != "team-core" {
		t.Fatalf("ensured Owner = %q, want %q", fm3.Owner, "team-core")
	}
	if fm3.Title != "fallback-name" {
		t.Fatalf("ensured Title = %q, want %q", fm3.Title, "fallback-name")
	}
	if strings.TrimSpace(body3) != rawNoHeading {
		t.Fatalf("ensured body = %q, want %q", body3, rawNoHeading)
	}
}
