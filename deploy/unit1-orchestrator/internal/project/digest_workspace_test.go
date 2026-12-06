package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openwiki/orchestrator/internal/db"
)

func TestPrepareDigestWorkspaceAndHealthCheck(t *testing.T) {
	wsRoot := t.TempDir()
	wsDir := filepath.Join(wsRoot, "proj-digest")
	_ = os.MkdirAll(wsDir, 0o755)

	// Legacy root-level symlink should be removed
	oldTarget := t.TempDir()
	oldLink := filepath.Join(wsDir, "legacy-repo")
	if err := os.Symlink(oldTarget, oldLink); err != nil {
		t.Fatal(err)
	}

	// Legacy _project_hub/openwiki/knowledge should be lazily migrated
	legacyHubKnowledge := filepath.Join(wsDir, "_project_hub", "openwiki", "knowledge")
	_ = os.MkdirAll(legacyHubKnowledge, 0o755)
	_ = os.WriteFile(filepath.Join(legacyHubKnowledge, "legacy-rule.md"), []byte("# Legacy Rule\n"), 0o644)

	// Member repos
	coreDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(coreDir, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(coreDir, "src", "main.go"), []byte("package main\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(coreDir, "openwiki", "architecture"), 0o755)
	_ = os.WriteFile(filepath.Join(coreDir, "openwiki", "architecture", "overview.md"), []byte("# Core Overview\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(coreDir, "openwiki", ".claims"), 0o755)
	_ = os.WriteFile(filepath.Join(coreDir, "openwiki", ".claims", "secret.json"), []byte("{}"), 0o644)
	_ = os.MkdirAll(filepath.Join(coreDir, "openwiki", "knowledge"), 0o755)
	_ = os.WriteFile(filepath.Join(coreDir, "openwiki", "knowledge", "flow.png"), []byte("pngdata"), 0o644)

	ignoredDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ignoredDir, "openwiki"), 0o755)
	_ = os.WriteFile(filepath.Join(ignoredDir, "openwiki", "index.md"), []byte("# Ignored\n"), 0o644)

	proj := &db.Project{
		ID:            "proj-digest",
		Name:          "Digest Project",
		Description:   "Core financial workspace",
		LocalPath:     wsDir,
		WorkspaceMode: "digest",
		CustomPrompt:  "Focus on settlement reconciliation invariants.",
	}
	repos := []db.RepoWithAlias{
		{Repo: db.Repo{ID: "org/core", Name: "core", LocalPath: coreDir}, AliasName: "core", Role: "core"},
		{Repo: db.Repo{ID: "org/util", Name: "util", LocalPath: ignoredDir}, AliasName: "util", Role: "ignore"},
	}

	mgr := NewWorkspaceManager(wsRoot)
	stats, err := mgr.PrepareDigestWorkspace(proj, repos, nil)
	if err != nil {
		t.Fatalf("PrepareDigestWorkspace failed: %v", err)
	}
	if stats.MemberCount != 1 || stats.ReadyMembers != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.DigestHash == "" {
		t.Fatalf("expected non-empty DigestHash")
	}

	// 1. Old symlink removed & .git initialized
	if _, err := os.Lstat(oldLink); !os.IsNotExist(err) {
		t.Fatalf("expected old symlink removed, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, ".git")); err != nil {
		t.Fatalf("expected .git initialized: %v", err)
	}

	// 2. Member markdown & image copied, source & .claims & ignored excluded
	if _, err := os.Stat(filepath.Join(wsDir, "members", "core", "openwiki", "architecture", "overview.md")); err != nil {
		t.Fatalf("expected overview.md copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "members", "core", "openwiki", "knowledge", "flow.png")); err != nil {
		t.Fatalf("expected flow.png copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "members", "core", "src", "main.go")); !os.IsNotExist(err) {
		t.Fatalf("source code must NOT be copied into digest workspace")
	}
	if _, err := os.Stat(filepath.Join(wsDir, "members", "core", "openwiki", ".claims", "secret.json")); !os.IsNotExist(err) {
		t.Fatalf(".claims must NOT be copied into digest workspace")
	}
	if _, err := os.Stat(filepath.Join(wsDir, "members", "util")); !os.IsNotExist(err) {
		t.Fatalf("ignored repo must NOT be copied")
	}

	// 3. Lazy migration preserved old file and copied into wsDir/openwiki/knowledge
	if _, err := os.Stat(filepath.Join(wsDir, "openwiki", "knowledge", "legacy-rule.md")); err != nil {
		t.Fatalf("expected lazy-migrated legacy-rule.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(legacyHubKnowledge, "legacy-rule.md")); err != nil {
		t.Fatalf("expected original _project_hub file preserved: %v", err)
	}

	// 4. INSTRUCTIONS.md & .openwikiignore
	instrBytes, err := os.ReadFile(filepath.Join(wsDir, "openwiki", "INSTRUCTIONS.md"))
	if err != nil {
		t.Fatalf("read INSTRUCTIONS.md: %v", err)
	}
	if !strings.Contains(string(instrBytes), "settlement reconciliation invariants") {
		t.Fatalf("INSTRUCTIONS.md missing CustomPrompt: %s", string(instrBytes))
	}
	ignoreBytes, err := os.ReadFile(filepath.Join(wsDir, ".openwikiignore"))
	if err != nil {
		t.Fatalf("read .openwikiignore: %v", err)
	}
	if strings.Contains(string(ignoreBytes), "openwiki/knowledge") {
		t.Fatalf(".openwikiignore must NOT ignore openwiki/knowledge: %s", string(ignoreBytes))
	}

	// 5. members-manifest.json
	manifestBytes, err := os.ReadFile(filepath.Join(wsDir, "members-manifest.json"))
	if err != nil {
		t.Fatalf("read members-manifest.json: %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if manifest["mode"] != "digest" {
		t.Fatalf("expected mode=digest, got %v", manifest["mode"])
	}

	// 6. CheckWorkspaceHealth in digest mode checks members/<alias>/openwiki/
	health, err := mgr.CheckWorkspaceHealth(proj, repos)
	if err != nil {
		t.Fatalf("CheckWorkspaceHealth failed: %v", err)
	}
	if health.HealthyCount != 1 || health.BrokenCount != 0 {
		t.Fatalf("expected 1 healthy, 0 broken in digest mode, got %+v", health)
	}
}

func TestComputeDigestHashChangesOnlyOnDigestInputs(t *testing.T) {
	dirA := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dirA, "openwiki"), 0o755)
	_ = os.WriteFile(filepath.Join(dirA, "openwiki", "a.md"), []byte("# A v1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dirA, "main.go"), []byte("package main // v1\n"), 0o644)

	wsDir := t.TempDir()
	proj := &db.Project{ID: "p1", Name: "P1", LocalPath: wsDir, WorkspaceMode: "digest"}
	repos := []db.RepoWithAlias{{Repo: db.Repo{ID: "r1", Name: "r1", LocalPath: dirA}, AliasName: "r1", Role: "core"}}

	h1, err := ComputeWorkspaceDigestHash(wsDir, proj, repos, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Change source code only -> hash MUST NOT change
	_ = os.WriteFile(filepath.Join(dirA, "main.go"), []byte("package main // v2\n"), 0o644)
	h2, err := ComputeWorkspaceDigestHash(wsDir, proj, repos, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("digest hash should not change on source code edit: %s vs %s", h1, h2)
	}

	// Change openwiki/*.md -> hash MUST change
	_ = os.WriteFile(filepath.Join(dirA, "openwiki", "a.md"), []byte("# A v2\n"), 0o644)
	h3, err := ComputeWorkspaceDigestHash(wsDir, proj, repos, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h3 {
		t.Fatalf("digest hash should change when member openwiki/*.md changes")
	}
}

