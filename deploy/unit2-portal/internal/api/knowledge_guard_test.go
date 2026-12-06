package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openwiki/portal/internal/config"
)

func TestKnowledgePortalGuard(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.HMACSecret = "portal-test-secret"
	cfg.OrchestratorURL = ""
	// No OrchestratorURL configured -> apiProxy is nil -> 503 if guard passes through.
	server := NewServer(cfg, nil)

	t.Run("unauthenticated GET /api/knowledge/repos-config returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/knowledge/repos-config", nil)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized, got %d (body: %s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("unauthenticated POST /api/knowledge/static/publish returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/publish", nil)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized, got %d (body: %s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("unauthenticated POST /api/knowledge/static/webhook bypasses Portal session auth", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/static/webhook", nil)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
			t.Fatalf("expected webhook to bypass portal session auth, got %d", rec.Code)
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 Service Unavailable (no upstream), got %d", rec.Code)
		}
	})
}
