package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openwiki/orchestrator/internal/db"
)

func TestMCPAuthAuthorizeProjectAccess(t *testing.T) {
	pubProj := &db.Project{ID: "p-pub", Visibility: "public", BusinessDomain: "finance"}
	domProj := &db.Project{ID: "p-dom", Visibility: "domain", BusinessDomain: "finance"}
	privProj := &db.Project{ID: "p-priv", Visibility: "private", BusinessDomain: "finance"}

	superAdmin := &CallerIdentity{UserID: "admin1", Role: "super_admin"}
	finLeader := &CallerIdentity{UserID: "lead1", Role: "group_leader", AuthorizedDomains: []string{"finance"}}
	hrViewer := &CallerIdentity{UserID: "hr1", Role: "viewer", AuthorizedDomains: []string{"hr"}}
	finViewer := &CallerIdentity{UserID: "fin1", Role: "viewer", AuthorizedDomains: []string{"finance"}}

	if !AuthorizeProjectAccess(superAdmin, domProj) || !AuthorizeProjectAccess(superAdmin, privProj) {
		t.Fatalf("super_admin must access all projects")
	}
	if !AuthorizeProjectAccess(hrViewer, pubProj) {
		t.Fatalf("viewer must access public projects")
	}
	if AuthorizeProjectAccess(hrViewer, domProj) {
		t.Fatalf("hr viewer must NOT access finance domain project")
	}
	if !AuthorizeProjectAccess(finViewer, domProj) || !AuthorizeProjectAccess(finLeader, domProj) {
		t.Fatalf("matching domain user must access domain project")
	}
	if AuthorizeProjectAccess(finLeader, privProj) {
		t.Fatalf("non-admin must NOT access private project")
	}
}

func TestMCPAuthCallerContextPropagation(t *testing.T) {
	caller := &CallerIdentity{UserID: "u-fin", Role: "viewer", AuthorizedDomains: []string{"finance"}}
	ctx := WithCallerIdentity(context.Background(), caller)
	got := CallerFromContext(ctx)
	if got == nil || got.UserID != "u-fin" || len(got.AuthorizedDomains) != 1 || got.AuthorizedDomains[0] != "finance" {
		t.Fatalf("unexpected caller from context: %+v", got)
	}
}

func TestMCPAuthValidateMemberWikiID(t *testing.T) {
	repos := []db.RepoWithAlias{
		{Repo: db.Repo{ID: "org/pay", Name: "pay"}, AliasName: "pay", Role: "core"},
		{Repo: db.Repo{ID: "org/ign", Name: "ign"}, AliasName: "ign", Role: "ignore"},
	}
	if !IsProjectMemberWikiID("proj-1", repos, "") {
		t.Fatalf("empty wiki_id should be allowed")
	}
	if !IsProjectMemberWikiID("proj-1", repos, "pay") || !IsProjectMemberWikiID("proj-1", repos, "proj-hub-proj-1") {
		t.Fatalf("member alias or proj-hub should be allowed")
	}
	if IsProjectMemberWikiID("proj-1", repos, "other-secret-repo") {
		t.Fatalf("non-member wiki_id must be rejected")
	}
	if IsProjectMemberWikiID("proj-1", repos, "ign") {
		t.Fatalf("ignored repo wiki_id must be rejected")
	}
}

func TestMCPAuthRequiresCredentialWhenEnabled(t *testing.T) {
	srv := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	if _, ok := srv.authenticateHTTPRequest(req, true); ok {
		t.Fatalf("expected unauthenticated request to fail when authRequired=true")
	}
}

