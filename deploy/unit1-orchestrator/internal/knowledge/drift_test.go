package knowledge

import (
	"testing"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

func TestMatchDriftRules(t *testing.T) {
	strictDoc := db.StaticKnowledgeDoc{
		ID:             "doc-strict",
		ScopeType:      "repo",
		ScopeID:        "repo-a",
		WatchMode:      "strict",
		WatchPathsJSON: `["src/auth/**","config/*.yaml"]`,
	}

	if !ShouldTriggerDrift(strictDoc, DynamicUpdateSignal{
		RepoID:       "repo-a",
		ChangedFiles: []string{"src/auth/jwt/verify.go"},
		PagesUpdated: 1,
	}) {
		t.Fatalf("expected strict mode to trigger on matching glob src/auth/**")
	}

	if ShouldTriggerDrift(strictDoc, DynamicUpdateSignal{
		RepoID:       "repo-a",
		ChangedFiles: []string{"README.md"},
		PagesUpdated: 2,
	}) {
		t.Fatalf("expected strict mode NOT to trigger on non-matching path")
	}

	offDoc := db.StaticKnowledgeDoc{
		ID:             "doc-off",
		ScopeType:      "repo",
		ScopeID:        "repo-a",
		WatchMode:      "off",
		WatchPathsJSON: `["**"]`,
	}
	if ShouldTriggerDrift(offDoc, DynamicUpdateSignal{
		RepoID:       "repo-a",
		ChangedFiles: []string{"src/main.go"},
		PagesUpdated: 3,
	}) {
		t.Fatalf("expected off mode never to trigger")
	}

	autoDoc := db.StaticKnowledgeDoc{
		ID:        "doc-auto",
		ScopeType: "repo",
		ScopeID:   "repo-a",
		WatchMode: "auto",
	}
	if !ShouldTriggerDrift(autoDoc, DynamicUpdateSignal{
		RepoID:       "repo-a",
		PagesUpdated: 1,
	}) {
		t.Fatalf("expected auto mode without watch_paths to trigger when PagesUpdated > 0")
	}
	if ShouldTriggerDrift(autoDoc, DynamicUpdateSignal{
		RepoID:       "repo-a",
		PagesUpdated: 0,
	}) {
		t.Fatalf("expected auto mode NOT to trigger when PagesUpdated == 0")
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	expiredDoc := db.StaticKnowledgeDoc{
		ID:              "doc-expired",
		ReviewCycleDays: 90,
		LastReviewedAt:  "2026-08-01",
	}
	if !IsDocCycleExpired(expiredDoc, now) {
		t.Fatalf("expected doc last reviewed 2026-08-01 with 90d cycle to be expired at 2026-12-06")
	}

	freshDoc := db.StaticKnowledgeDoc{
		ID:              "doc-fresh",
		ReviewCycleDays: 90,
		LastReviewedAt:  "2026-11-15",
	}
	if IsDocCycleExpired(freshDoc, now) {
		t.Fatalf("expected doc last reviewed 2026-11-15 with 90d cycle NOT to be expired at 2026-12-06")
	}
}
