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

func TestShouldTriggerDrift_WatchReposAndDynamicDocs(t *testing.T) {
	projectDoc := db.StaticKnowledgeDoc{
		ID:                   "proj-doc-1",
		ScopeType:            "project",
		ScopeID:              "proj-pay",
		WatchMode:            "strict",
		WatchReposJSON:       `["repo-a","repo-b"]`,
		WatchDynamicDocsJSON: `["architecture.md","api/**"]`,
	}

	// Matching repo and matching dynamic doc glob -> triggers.
	if !ShouldTriggerDrift(projectDoc, DynamicUpdateSignal{
		RepoID:             "repo-a",
		UpdatedDynamicDocs: []string{"api/auth.md"},
		PagesUpdated:       1,
	}) {
		t.Fatalf("expected watch_repos + watch_dynamic_docs glob match to trigger")
	}

	// Non-matching repo -> does not trigger even if dynamic doc matches.
	if ShouldTriggerDrift(projectDoc, DynamicUpdateSignal{
		RepoID:             "repo-c",
		UpdatedDynamicDocs: []string{"architecture.md"},
		PagesUpdated:       1,
	}) {
		t.Fatalf("expected non-matching watch_repos NOT to trigger")
	}

	// Matching repo, non-matching dynamic doc -> does not trigger.
	if ShouldTriggerDrift(projectDoc, DynamicUpdateSignal{
		RepoID:             "repo-b",
		UpdatedDynamicDocs: []string{"changelog.md"},
		PagesUpdated:       1,
	}) {
		t.Fatalf("expected non-matching watch_dynamic_docs NOT to trigger")
	}

	// Boolean watch_dynamic_docs ("true") in strict mode -> triggers when dynamic docs updated.
	boolDoc := db.StaticKnowledgeDoc{
		ID:                   "doc-bool-dyn",
		WatchMode:            "strict",
		WatchDynamicDocsJSON: "true",
	}
	if !ShouldTriggerDrift(boolDoc, DynamicUpdateSignal{
		RepoID:             "repo-a",
		UpdatedDynamicDocs: []string{"overview.md"},
		PagesUpdated:       1,
	}) {
		t.Fatalf("expected watch_dynamic_docs=true to trigger on dynamic update")
	}
	if ShouldTriggerDrift(boolDoc, DynamicUpdateSignal{
		RepoID:       "repo-a",
		PagesUpdated: 0,
	}) {
		t.Fatalf("expected watch_dynamic_docs=true NOT to trigger when PagesUpdated == 0 and no UpdatedDynamicDocs")
	}
}
