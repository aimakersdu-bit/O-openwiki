package project

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openwiki/orchestrator/internal/db"
)

func TestFederatedRetrieverSearchAndReadWithSingleRepoFallback(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	distDir := filepath.Join(repoRoot, "dist")
	if _, err := os.Stat(filepath.Join(distDir, "retrieval", "wiki.js")); err != nil {
		t.Skip("dist/retrieval/wiki.js not built; skipping federated retrieval integration test")
	}
	scriptPath := filepath.Join(repoRoot, "deploy", "unit1-orchestrator", "scripts", "federated-retrieval.mjs")

	configDir := t.TempDir()
	anchor := makeValidWikiRepo(t, filepath.Join(t.TempDir(), "solo-core"))
	_ = os.MkdirAll(filepath.Join(anchor, "openwiki", "architecture"), 0o755)
	_ = os.WriteFile(
		filepath.Join(anchor, "openwiki", "architecture", "settlement.md"),
		[]byte("---\ntitle: 资金清算架构\ndescription: 清算对账流程\nsource: src/settle.go\n---\n\n# 资金清算架构\n\n## 日终对账\n\n每日凌晨执行日终资金清算对账。\n"),
		0o644,
	)

	// Single-repo project -> wiki-workspaces.json has 0 workspaces, SearchProject with workspaceID="" falls back cleanly
	_, err = SyncWikiWorkspacesRegistry(configDir, []WorkspaceProjectInput{
		{
			Project: db.Project{ID: "proj-solo", Name: "Solo"},
			Repos:   []db.RepoWithAlias{{Repo: db.Repo{ID: "org/solo", Name: "solo", LocalPath: anchor}, Role: "core"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	retriever := NewFederatedRetriever(scriptPath, distDir, configDir)
	resBytes, err := retriever.SearchProject(context.Background(), anchor, "", "清算对账", 5)
	if err != nil {
		t.Fatalf("SearchProject failed: %v", err)
	}
	var searchResp struct {
		Results []struct {
			Ref []string `json:"ref"`
		} `json:"results"`
	}
	if err := json.Unmarshal(resBytes, &searchResp); err != nil {
		t.Fatalf("unmarshal searchResp: %v (%s)", err, string(resBytes))
	}
	if len(searchResp.Results) == 0 || !strings.HasPrefix(searchResp.Results[0].Ref[0], "openwiki/architecture/settlement.md") {
		t.Fatalf("expected settlement.md match, got %s", string(resBytes))
	}

	readBytes, err := retriever.ReadProjectSection(context.Background(), anchor, "", "openwiki/architecture/settlement.md", []string{"日终对账"})
	if err != nil {
		t.Fatalf("ReadProjectSection failed: %v", err)
	}
	if !strings.Contains(string(readBytes), "每日凌晨执行日终资金清算对账") {
		t.Fatalf("unexpected read section output: %s", string(readBytes))
	}
}

