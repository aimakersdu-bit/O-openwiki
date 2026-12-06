package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectRepoScopeAndTruncateGuard(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "node_modules", "pkg"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "src", "clearing"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".openwikiignore"), []byte("node_modules/\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "node_modules", "pkg", "index.js"), []byte("module.exports={}"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "src", "clearing", "settle.go"), []byte("package clearing\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "src", "clearing", "reconcile.go"), []byte("package clearing\n"), 0o644)
	_ = os.Symlink(filepath.Join(dir, "src"), filepath.Join(dir, "src-link"))

	report := InspectRepoScope(context.Background(), dir, 50000)
	if report.IncludedFiles != 2 {
		t.Fatalf("expected 2 included files, got %+v", report)
	}
	if report.ExcludedDirs == 0 {
		t.Fatalf("expected node_modules to be counted in excluded dirs, got %+v", report)
	}
	if report.Truncated {
		t.Fatalf("unexpected truncation")
	}

	// Verify maxWalk guard truncates safely
	truncReport := InspectRepoScope(context.Background(), dir, 1)
	if !truncReport.Truncated {
		t.Fatalf("expected truncated=true when maxWalk=1")
	}
}

func TestRecommendCustomPages(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "internal", "api"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "deploy"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "deploy", "schema.sql"), []byte("CREATE TABLE t(id INT);"), 0o644)

	recs := RecommendCustomPages(dir)
	if len(recs) < 2 {
		t.Fatalf("expected >= 2 recommendations, got %+v", recs)
	}
}

