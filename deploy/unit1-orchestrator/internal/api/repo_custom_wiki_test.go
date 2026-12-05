package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRepoCustomWikiRequiresRepoIDQueryParam(t *testing.T) {
	srv := &Server{}
	for _, tc := range []struct {
		method string
		path   string
		fn     func(http.ResponseWriter, *http.Request)
	}{
		{http.MethodGet, "/api/repos/instructions", srv.handleRepoInstructions},
		{http.MethodGet, "/api/repos/custom-pages", srv.handleRepoCustomPages},
		{http.MethodPost, "/api/repos/custom-pages/generate", srv.handleRepoCustomPageGenerate},
		{http.MethodPost, "/api/repos/custom-pages/review", srv.handleRepoCustomPageReview},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		tc.fn(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s %s without repo_id: expected 400, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

