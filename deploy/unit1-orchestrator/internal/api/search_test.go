package api

import (
	"testing"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

func TestSearchFilterAuthorizedProjectsAndDeepLink(t *testing.T) {
	projects := []db.Project{
		{ID: "p-pub", Name: "Public", Visibility: "public", BusinessDomain: "hr"},
		{ID: "p-fin", Name: "Fin", Visibility: "domain", BusinessDomain: "finance"},
		{ID: "p-priv", Name: "Priv", Visibility: "private", BusinessDomain: "finance"},
	}

	finLeader := &AuthContext{User: "u1", Role: "group_leader", AuthorizedDomains: []string{"finance"}}
	visible := filterAuthorizedProjects(finLeader, projects)
	if len(visible) != 2 || visible[0].ID != "p-pub" || visible[1].ID != "p-fin" {
		t.Fatalf("expected p-pub and p-fin, got %+v", visible)
	}

	link := buildWikiDeepLink("repo", "bxbank/pay", "openwiki/architecture/settle.md#异常")
	if link != "/wiki/bxbank/pay/?ui=v2#page=architecture%2Fsettle" {
		t.Fatalf("unexpected deep link: %q", link)
	}
	projLink := buildWikiDeepLink("project", "proj-1", "openwiki/knowledge/sop.md#规则")
	if projLink != "/wiki/projects/proj-1/?ui=v2#page=knowledge%2Fsop" {
		t.Fatalf("unexpected project deep link: %q", projLink)
	}
}

func TestSearchCacheTTL(t *testing.T) {
	cache := newSearchCache(50 * time.Millisecond)
	hits := []GlobalSearchHit{{TargetID: "r1", TargetName: "T1"}}
	cache.set("k1", hits)

	if got, ok := cache.get("k1"); !ok || len(got) != 1 {
		t.Fatalf("expected cache hit")
	}
	time.Sleep(60 * time.Millisecond)
	if _, ok := cache.get("k1"); ok {
		t.Fatalf("expected cache miss after TTL")
	}
}
