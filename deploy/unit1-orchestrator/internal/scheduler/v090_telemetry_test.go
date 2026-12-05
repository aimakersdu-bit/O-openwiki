package scheduler

import "testing"

func TestParseV090BuildTelemetryHandlesSummaryAndFallbackFormats(t *testing.T) {
	// 1. Primary: structured OPENWIKI_RUN_SUMMARY JSON
	structured := `Planning repository wiki
Documenting 2 of 4 · 2 in flight: /openwiki/a.md, /openwiki/b.md
OPENWIKI_RUN_SUMMARY {"status":"partial","mode":"update","pages_updated":2,"pages_deferred":2,"pages_deleted":0}`
	tel := ParseV090BuildTelemetry(structured)
	if tel.PagesUpdated != 2 || tel.PagesDeferred != 2 || tel.IsNoop || tel.Mode != "update" {
		t.Fatalf("unexpected structured telemetry: %+v", tel)
	}

	// 2. Structured noop
	structuredNoop := "Planning repository wiki\nRepository wiki is already current\nOPENWIKI_RUN_SUMMARY {\"status\":\"noop\",\"mode\":\"update\",\"pages_updated\":0,\"pages_deferred\":0,\"pages_deleted\":0}\n"
	telSNoop := ParseV090BuildTelemetry(structuredNoop)
	if !telSNoop.IsNoop || telSNoop.PagesUpdated != 0 {
		t.Fatalf("expected structured noop, got %+v", telSNoop)
	}

	// 3. Fallback: real v0.9.0 noop print text from src/cli/run-log/progress.ts
	noopReal := "Planning repository wiki\nRepository wiki is already current\n"
	telNoop := ParseV090BuildTelemetry(noopReal)
	if !telNoop.IsNoop || telNoop.PagesUpdated != 0 {
		t.Fatalf("expected noop for real v0.9.0 text, got %+v", telNoop)
	}

	// 4. Fallback: concurrent progress format MUST NOT be misclassified as 0 pages / noop
	concurrent := "Planning repository wiki\nDocumenting 1 of 3 · 2 in flight: /openwiki/architecture/core.md, /openwiki/workflows/pay.md\nFinalizing repository wiki\n"
	telConc := ParseV090BuildTelemetry(concurrent)
	if telConc.IsNoop || telConc.PagesUpdated < 2 {
		t.Fatalf("concurrent progress must not be miscounted as noop: %+v", telConc)
	}
}

