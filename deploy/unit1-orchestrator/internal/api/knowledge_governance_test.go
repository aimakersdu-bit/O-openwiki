package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCanDirectlyPublishStatic(t *testing.T) {
	superAdmin := &AuthContext{User: "root", Role: "super_admin"}
	groupLeader := &AuthContext{User: "alice", Role: "group_leader", AuthorizedDomains: []string{"finance"}}
	viewer := &AuthContext{User: "bob", Role: "viewer", AuthorizedDomains: []string{"finance"}}

	cases := []struct {
		name         string
		auth         *AuthContext
		scopeType    string
		targetDomain string
		want         bool
	}{
		{"super_admin global", superAdmin, "global", "", true},
		{"super_admin repo", superAdmin, "repo", "finance", true},
		{"super_admin project", superAdmin, "project", "hr", true},
		{"group_leader global", groupLeader, "global", "", false},
		{"group_leader finance", groupLeader, "repo", "finance", true},
		{"group_leader hr", groupLeader, "repo", "hr", false},
		{"group_leader project finance", groupLeader, "project", "finance", true},
		{"group_leader project hr", groupLeader, "project", "hr", false},
		{"viewer global", viewer, "global", "", false},
		{"viewer finance", viewer, "repo", "finance", false},
		{"viewer project", viewer, "project", "finance", false},
		{"nil auth", nil, "repo", "finance", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := canDirectlyPublishStatic(tc.auth, tc.scopeType, tc.targetDomain)
			if got != tc.want {
				t.Fatalf("canDirectlyPublishStatic(%v, %q, %q) = %v, want %v", tc.auth, tc.scopeType, tc.targetDomain, got, tc.want)
			}
		})
	}
}

func TestVerifyWebhookSignature(t *testing.T) {
	secret := "my-webhook-secret"
	body := []byte(`{"after":"abc1234567890"}`)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	validHubSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	t.Run("valid X-Gitlab-Token", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/webhook", nil)
		req.Header.Set("X-Gitlab-Token", secret)
		if !verifyWebhookSignature(req, body, secret) {
			t.Fatal("expected valid X-Gitlab-Token to pass")
		}
	})

	t.Run("invalid X-Gitlab-Token", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/webhook", nil)
		req.Header.Set("X-Gitlab-Token", "wrong-secret")
		if verifyWebhookSignature(req, body, secret) {
			t.Fatal("expected invalid X-Gitlab-Token to fail")
		}
	})

	t.Run("valid X-Hub-Signature-256", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/webhook", nil)
		req.Header.Set("X-Hub-Signature-256", validHubSig)
		if !verifyWebhookSignature(req, body, secret) {
			t.Fatal("expected valid X-Hub-Signature-256 to pass")
		}
	})

	t.Run("invalid X-Hub-Signature-256", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/webhook", nil)
		req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
		if verifyWebhookSignature(req, body, secret) {
			t.Fatal("expected invalid X-Hub-Signature-256 to fail")
		}
	})

	t.Run("missing signature headers when secret set", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/webhook", nil)
		if verifyWebhookSignature(req, body, secret) {
			t.Fatal("expected missing headers to fail when secret is set")
		}
	})

	t.Run("empty secret allows request", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/webhook", nil)
		if !verifyWebhookSignature(req, body, "") {
			t.Fatal("expected empty secret to allow request")
		}
	})
}
