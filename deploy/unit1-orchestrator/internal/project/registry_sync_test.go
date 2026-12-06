package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/openwiki/orchestrator/internal/db"
)

func makeValidWikiRepo(t *testing.T, dir string) string {
	t.Helper()
	_ = os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "openwiki"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "openwiki", ".last-update.json"), []byte(`{"status":"complete"}`), 0o644)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestSyncWikiWorkspacesRegistryEnforcesStrictV090Invariants(t *testing.T) {
	homeDir := t.TempDir()
	realA := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "payment-core"))
	realB := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "risk-engine"))
	realIgnored := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "common-util"))
	realHub := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "proj-f2d67620"))

	// Symlinked logical mount path (simulating multi-disk /data/openwiki/repos -> /mnt/vol2)
	symlinkParent := t.TempDir()
	symlinkA := filepath.Join(symlinkParent, "payment-core-link")
	if err := os.Symlink(realA, symlinkA); err != nil {
		t.Fatal(err)
	}

	// Repo without .last-update.json must be excluded
	incompleteDir := filepath.Join(t.TempDir(), "no-metadata")
	_ = os.MkdirAll(filepath.Join(incompleteDir, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(incompleteDir, "openwiki"), 0o755)

	// Single-repo project without hub must NOT emit invalid 1-wiki workspace
	singleOnlyDir := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "solo-repo"))

	inputs := []WorkspaceProjectInput{
		{
			Project: db.Project{ID: "proj-f2d67620", Name: strings.Repeat("消金核心", 25), LocalPath: realHub}, // >80 chars
			Repos: []db.RepoWithAlias{
				{Repo: db.Repo{ID: "bxbank/payment-core", Name: "payment-core", LocalPath: symlinkA}, Role: "core"},
				{Repo: db.Repo{ID: "bxbank/risk-engine", Name: "risk-engine", LocalPath: realB}, Role: "service"},
				{Repo: db.Repo{ID: "bxbank/common-util", Name: "common-util", LocalPath: realIgnored}, Role: "ignore"},
				{Repo: db.Repo{ID: "bxbank/incomplete", Name: "incomplete", LocalPath: incompleteDir}, Role: "service"},
			},
		},
		{
			Project: db.Project{ID: "proj-solo", Name: "Solo Project", LocalPath: filepath.Join(t.TempDir(), "unbuilt-hub")},
			Repos: []db.RepoWithAlias{
				{Repo: db.Repo{ID: "bxbank/solo", Name: "solo", LocalPath: singleOnlyDir}, Role: "core"},
			},
		},
	}

	outPath, err := SyncWikiWorkspacesRegistry(homeDir, inputs)
	if err != nil {
		t.Fatalf("SyncWikiWorkspacesRegistry failed: %v", err)
	}

	raw, _ := os.ReadFile(outPath)
	var reg WikiWorkspaceRegistry
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatalf("unmarshal registry: %v", err)
	}

	if reg.Version != 1 {
		t.Fatalf("expected version=1, got %d", reg.Version)
	}
	// Only proj-f2d67620 qualifies (>=2 wikis: realA + realB + realHub; ignored & incomplete skipped; proj-solo skipped)
	if len(reg.Workspaces) != 1 {
		t.Fatalf("expected 1 valid workspace, got %+v", reg.Workspaces)
	}
	ws := reg.Workspaces[0]
	if len(ws.Wikis) != 3 {
		t.Fatalf("expected 3 wikis (2 ready members + project hub), got %v", ws.Wikis)
	}
	if len([]rune(ws.Name)) > 80 {
		t.Fatalf("workspace display name exceeds 80 chars: %q", ws.Name)
	}
	idPattern := regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)
	for _, w := range reg.Wikis {
		if !idPattern.MatchString(w.ID) {
			t.Fatalf("invalid wiki id: %q", w.ID)
		}
		if w.Root == symlinkA {
			t.Fatalf("expected canonical realpath %q, got symlink %q", realA, w.Root)
		}
	}
}

