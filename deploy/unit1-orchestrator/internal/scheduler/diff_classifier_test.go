package scheduler

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyGitDiffUsesDynamicKnowledgeDir(t *testing.T) {
	// 1. Repository with custom .openwikirc knowledge_dir = "bank-docs/specs"
	repoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repoDir, "bank-docs", "specs"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, ".openwikirc"), []byte(`{"knowledge_dir":"bank-docs/specs"}`), 0o644)

	relKnowledge := ResolveKnowledgeRelDir(repoDir)
	if relKnowledge != "bank-docs/specs" {
		t.Fatalf("expected bank-docs/specs, got %q", relKnowledge)
	}
	if got := ClassifyGitDiff([]string{"bank-docs/specs/clearing.md", "bank-docs/specs/flow.png"}, relKnowledge); got != DiffKnowledgeOnly {
		t.Fatalf("expected DiffKnowledgeOnly, got %s", got)
	}
	if got := ClassifyGitDiff([]string{"openwiki/quickstart.md", ".github/workflows/ci.yml", "pnpm-lock.yaml"}, relKnowledge); got != DiffNonCodeOnly {
		t.Fatalf("expected DiffNonCodeOnly, got %s", got)
	}
	if got := ClassifyGitDiff([]string{"bank-docs/specs/clearing.md", "src/settle.go"}, relKnowledge); got != DiffCodeChanged {
		t.Fatalf("expected DiffCodeChanged, got %s", got)
	}
	if got := ClassifyGitDiff(nil, relKnowledge); got != DiffNone {
		t.Fatalf("expected DiffNone for empty slice, got %s", got)
	}
}

