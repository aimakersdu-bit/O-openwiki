package knowledge

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStaticGitOpsManager_EmptyInitPublishSyncAndDeleteMirror(t *testing.T) {
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "bare.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", bareDir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v\n%s", err, string(out))
	}

	hubBase := filepath.Join(tmp, "hub")
	mgr := NewStaticGitOpsManager(hubBase)

	scopeType := "repo"
	scopeID := "bxbank/DEO/pay"

	// 1) Publish 2 files into the empty bare repo.
	res, err := mgr.PublishFiles(
		bareDir,
		"main",
		scopeType,
		scopeID,
		[]FileChange{
			{
				RelPath: "rules/clearing.md",
				Content: "# Clearing Rules\n\nT+1 settlement.\n",
				Action:  "upsert",
			},
			{
				RelPath: "ops/runbook.md",
				Content: "# Ops Runbook\n\nRestart worker.\n",
				Action:  "upsert",
			},
		},
		"docs: initial static knowledge",
		"alice",
	)
	if err != nil {
		t.Fatalf("PublishFiles (initial) failed: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatalf("expected non-empty CommitSHA")
	}
	if res.FilesChanged != 2 {
		t.Fatalf("expected FilesChanged=2, got %d", res.FilesChanged)
	}

	// 2) Anti-loop self-push check via SyncFromRemote.
	syncRes, err := mgr.SyncFromRemote(bareDir, "main", res.CommitSHA)
	if err != nil {
		t.Fatalf("SyncFromRemote failed: %v", err)
	}
	if !syncRes.SkippedSelfPush {
		t.Fatalf("expected SkippedSelfPush=true for webhookAfterSHA=%s", res.CommitSHA)
	}

	// 3) Mirror scope to a temp openwiki/knowledge dir that already has in-repo/keep.md.
	targetKnowledgeDir := filepath.Join(tmp, "repo", "openwiki", "knowledge")
	inRepoKeep := filepath.Join(targetKnowledgeDir, "in-repo", "keep.md")
	if err := os.MkdirAll(filepath.Dir(inRepoKeep), 0o755); err != nil {
		t.Fatalf("mkdir in-repo failed: %v", err)
	}
	if err := os.WriteFile(inRepoKeep, []byte("# Keep Me\n"), 0o644); err != nil {
		t.Fatalf("write in-repo/keep.md failed: %v", err)
	}

	mirrored, err := mgr.MirrorScopeToKnowledgeDir(scopeType, scopeID, targetKnowledgeDir)
	if err != nil {
		t.Fatalf("MirrorScopeToKnowledgeDir failed: %v", err)
	}
	if mirrored != 2 {
		t.Fatalf("expected 2 mirrored files, got %d", mirrored)
	}

	if _, err := os.Stat(filepath.Join(targetKnowledgeDir, "org-static", "rules", "clearing.md")); err != nil {
		t.Fatalf("expected mirrored clearing.md to exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(targetKnowledgeDir, "org-static", "ops", "runbook.md")); err != nil {
		t.Fatalf("expected mirrored runbook.md to exist: %v", err)
	}
	if _, err := os.Stat(inRepoKeep); err != nil {
		t.Fatalf("expected in-repo/keep.md to be preserved: %v", err)
	}

	// 4) Delete ops/runbook.md via PublishFiles and re-mirror -> ghost file removed, in-repo/keep.md intact.
	delRes, err := mgr.PublishFiles(
		bareDir,
		"main",
		scopeType,
		scopeID,
		[]FileChange{
			{
				RelPath: "ops/runbook.md",
				Action:  "delete",
			},
		},
		"docs: remove runbook",
		"alice",
	)
	if err != nil {
		t.Fatalf("PublishFiles (delete) failed: %v", err)
	}
	if delRes.CommitSHA == "" || delRes.CommitSHA == res.CommitSHA {
		t.Fatalf("expected new CommitSHA after delete, got %q (prev %q)", delRes.CommitSHA, res.CommitSHA)
	}

	mirroredAfterDelete, err := mgr.MirrorScopeToKnowledgeDir(scopeType, scopeID, targetKnowledgeDir)
	if err != nil {
		t.Fatalf("MirrorScopeToKnowledgeDir after delete failed: %v", err)
	}
	if mirroredAfterDelete != 1 {
		t.Fatalf("expected 1 mirrored file after delete, got %d", mirroredAfterDelete)
	}

	if _, err := os.Stat(filepath.Join(targetKnowledgeDir, "org-static", "ops", "runbook.md")); !os.IsNotExist(err) {
		t.Fatalf("expected org-static/ops/runbook.md to be removed, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(targetKnowledgeDir, "org-static", "rules", "clearing.md")); err != nil {
		t.Fatalf("expected org-static/rules/clearing.md to remain: %v", err)
	}
	if _, err := os.Stat(inRepoKeep); err != nil {
		t.Fatalf("expected in-repo/keep.md to remain intact: %v", err)
	}
}

func TestStaticGitOpsManager_ExternalSyncScanReadAndRebaseConflict(t *testing.T) {
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "bare.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", bareDir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v\n%s", err, string(out))
	}

	mgr := NewStaticGitOpsManager(filepath.Join(tmp, "hub"))

	// Publish initial global doc.
	res1, err := mgr.PublishFiles(
		bareDir,
		"main",
		"global",
		"global",
		[]FileChange{
			{RelPath: "standards/api.md", Content: "# API Standard\n\nv1\n", Action: "upsert"},
		},
		"docs: global api standard",
		"bob",
	)
	if err != nil {
		t.Fatalf("PublishFiles global failed: %v", err)
	}

	// Verify global-static mirror was refreshed.
	if _, err := os.Stat(filepath.Join(mgr.GlobalStaticDir(), "standards", "api.md")); err != nil {
		t.Fatalf("expected global-static/standards/api.md to exist: %v", err)
	}

	// Simulate external push from another clone.
	extClone := filepath.Join(tmp, "ext-clone")
	if out, err := exec.Command("git", "clone", "-b", "main", bareDir, extClone).CombinedOutput(); err != nil {
		t.Fatalf("git clone ext failed: %v\n%s", err, string(out))
	}
	extProjFile := filepath.Join(extClone, "projects", "core-pay", "arch.md")
	if err := os.MkdirAll(filepath.Dir(extProjFile), 0o755); err != nil {
		t.Fatalf("mkdir ext proj failed: %v", err)
	}
	if err := os.WriteFile(extProjFile, []byte("# Core Pay Architecture\n"), 0o644); err != nil {
		t.Fatalf("write ext proj file failed: %v", err)
	}
	for _, args := range [][]string{
		{"-C", extClone, "add", "-A"},
		{"-C", extClone, "-c", "user.name=ext", "-c", "user.email=ext@local", "commit", "-m", "ext: add core-pay arch"},
		{"-C", extClone, "push", "origin", "main"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	extHeadOut, err := exec.Command("git", "-C", extClone, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse ext failed: %v", err)
	}
	extSHA := string(extHeadOut[:len(extHeadOut)-1])

	// SyncFromRemote with external SHA should pull, diff, and report ImpactedScopes.
	syncRes, err := mgr.SyncFromRemote(bareDir, "main", extSHA)
	if err != nil {
		t.Fatalf("SyncFromRemote external failed: %v", err)
	}
	if syncRes.SkippedSelfPush {
		t.Fatalf("expected SkippedSelfPush=false for external push")
	}
	if syncRes.BeforeSHA != res1.CommitSHA || syncRes.AfterSHA != extSHA {
		t.Fatalf("unexpected SHAs: before=%s after=%s (want %s -> %s)", syncRes.BeforeSHA, syncRes.AfterSHA, res1.CommitSHA, extSHA)
	}
	if len(syncRes.ImpactedScopes) != 1 || syncRes.ImpactedScopes[0] != (ScopeRef{ScopeType: "project", ScopeID: "core-pay"}) {
		t.Fatalf("unexpected ImpactedScopes: %+v", syncRes.ImpactedScopes)
	}

	// ScanAllDocs and ReadDoc.
	docs, err := mgr.ScanAllDocs()
	if err != nil {
		t.Fatalf("ScanAllDocs failed: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("expected 2 scanned docs, got %d", len(docs))
	}
	raw, fm, err := mgr.ReadDoc("global", "global", "standards/api.md")
	if err != nil {
		t.Fatalf("ReadDoc failed: %v", err)
	}
	if fm.Title != "API Standard" || raw == "" {
		t.Fatalf("unexpected ReadDoc result: fm=%+v rawLen=%d", fm, len(raw))
	}
}
