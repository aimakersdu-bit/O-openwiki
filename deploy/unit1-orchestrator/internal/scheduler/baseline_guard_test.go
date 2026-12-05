package scheduler

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNeedsHeavyBaselineMigrationMatchesV090AutoSeeding(t *testing.T) {
	repoDir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v %s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	run("init")
	_ = os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main"), 0o644)
	run("add", ".")
	run("commit", "-m", "init")
	head := run("rev-parse", "HEAD")

	// Case 1: Legacy v0.5 repo WITHOUT .page-manifest.json, WITH valid complete .last-update.json & readable gitHead
	// -> v0.9.0 auto-seeds manifest without fullReview, so NeedsHeavyBaselineMigration MUST be false!
	wikiSeedable := filepath.Join(repoDir, "openwiki")
	_ = os.MkdirAll(wikiSeedable, 0o755)
	_ = os.WriteFile(filepath.Join(wikiSeedable, ".last-update.json"), []byte(`{"status":"complete","gitHead":"`+head+`"}`), 0o644)
	if NeedsHeavyBaselineMigration(repoDir, wikiSeedable) {
		t.Fatalf("legacy repo with complete .last-update.json and readable gitHead is auto-seeded by v0.9.0; must NOT consume heavy quota")
	}

	// Case 2: Legacy repo missing gitHead or with interrupted status -> triggers heavy fullReview/init -> MUST be true!
	_ = os.WriteFile(filepath.Join(wikiSeedable, ".last-update.json"), []byte(`{"status":"complete","gitHead":""}`), 0o644)
	if !NeedsHeavyBaselineMigration(repoDir, wikiSeedable) {
		t.Fatalf("legacy repo without gitHead must be flagged as heavy baseline migration")
	}

	// Case 3: Quota enforcement & day reset
	q := NewBaselineMigrationQuota(2, nil)
	day1 := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	if !q.TryConsume(day1) || !q.TryConsume(day1) {
		t.Fatalf("first 2 heavy migrations should pass")
	}
	if q.TryConsume(day1) {
		t.Fatalf("3rd heavy migration on same day should be deferred")
	}
	if !q.TryConsume(day1.AddDate(0, 0, 1)) {
		t.Fatalf("quota should reset on next calendar day")
	}
}

