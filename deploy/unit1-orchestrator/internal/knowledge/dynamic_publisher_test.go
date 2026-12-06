package knowledge

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func initBareRepo(t *testing.T) string {
	t.Helper()
	bareDir := filepath.Join(t.TempDir(), "bare.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", bareDir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v\n%s", err, string(out))
	}
	return bareDir
}

func writeTestWikiDir(t *testing.T, root, name, overviewContent string) string {
	t.Helper()
	wikiDir := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(wikiDir, "knowledge", "org-static"), 0o755); err != nil {
		t.Fatalf("mkdir wikiDir failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wikiDir, "overview.md"), []byte(overviewContent), 0o644); err != nil {
		t.Fatalf("write overview.md failed: %v", err)
	}
	// Must be strictly skipped by DynamicGitPublisher.
	if err := os.WriteFile(filepath.Join(wikiDir, "knowledge", "org-static", "secret.md"), []byte("# Static\n"), 0o644); err != nil {
		t.Fatalf("write knowledge/secret.md failed: %v", err)
	}
	return wikiDir
}

func TestDynamicGitPublisher_ConcurrentCoalesceNoConflict(t *testing.T) {
	bare := initBareRepo(t)
	tmp := t.TempDir()
	hubBase := filepath.Join(tmp, "hub")

	pub := NewDynamicGitPublisher(hubBase, 80*time.Millisecond)
	pub.Configure(true, bare, "main")
	pub.Start()
	defer pub.Stop()

	repos := []string{"repo-a", "bxbank/DEO/repo-b", "repo-c"}
	var wg sync.WaitGroup
	for _, repoID := range repos {
		repoID := repoID
		wg.Add(1)
		go func() {
			defer wg.Done()
			safeName := EncodeRepoScopeKey(repoID)
			wikiDir := writeTestWikiDir(t, tmp, safeName, "# "+repoID+"\n\nDynamic overview.\n")
			pub.Enqueue(DynamicPublishEvent{
				ScopeType:    "repo",
				ScopeID:      repoID,
				WikiDir:      wikiDir,
				CommitSHA:    "abc123",
				ChangedFiles: []string{"overview.md"},
				PagesUpdated: 1,
			})
		}()
	}
	wg.Wait()

	if err := pub.FlushNow(); err != nil {
		t.Fatalf("FlushNow failed: %v", err)
	}

	for _, repoID := range repos {
		encoded := EncodeRepoScopeKey(repoID)
		target := filepath.Join(hubBase, "dynamic-hub", "repos", encoded, "overview.md")
		data, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("expected %s to exist: %v", target, err)
		}
		if len(data) == 0 {
			t.Fatalf("expected non-empty %s", target)
		}
		skipped := filepath.Join(hubBase, "dynamic-hub", "repos", encoded, "knowledge", "org-static", "secret.md")
		if _, err := os.Stat(skipped); !os.IsNotExist(err) {
			t.Fatalf("expected knowledge/ subdir to be skipped, but found %s", skipped)
		}
	}
}
