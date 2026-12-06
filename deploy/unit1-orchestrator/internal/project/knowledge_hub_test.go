package project

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

func TestMaterializeStaticKnowledgeAndIntegrity(t *testing.T) {
	wsDir := t.TempDir()
	knowledgeRepoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(knowledgeRepoDir, "specs"), 0o755)
	_ = os.WriteFile(filepath.Join(knowledgeRepoDir, "specs", "risk.md"), []byte("# Risk Rules\n"), 0o644)

	gitKnowledgeDir := filepath.Join(wsDir, "_knowledge_git", "guides")
	_ = os.MkdirAll(gitKnowledgeDir, 0o755)
	_ = os.WriteFile(filepath.Join(gitKnowledgeDir, "multi-doc-1.md"), []byte("# Multi Doc 1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gitKnowledgeDir, "multi-doc-2.md"), []byte("# Multi Doc 2\n"), 0o644)

	proj := &db.Project{
		ID:             "p1",
		Name:           "P1",
		LocalPath:      wsDir,
		ArchitectureMD: "# Project Architecture\n\nCore layout.\n",
	}
	repos := []db.RepoWithAlias{
		{Repo: db.Repo{ID: "org/docs", Name: "docs", LocalPath: knowledgeRepoDir}, AliasName: "docs", Role: "knowledge"},
	}
	docs := []db.ProjectCustomDoc{
		{ID: 1, ProjectID: "p1", DocPath: "glossary.md", Title: "Glossary", Content: "Settlement terms.", Owner: "fin-team"},
	}

	checksums, err := MaterializeProjectStaticKnowledge(wsDir, proj, repos, docs)
	if err != nil {
		t.Fatalf("MaterializeProjectStaticKnowledge failed: %v", err)
	}

	archPath := filepath.Join(wsDir, "openwiki", "knowledge", "architecture-overview.md")
	if _, err := os.Stat(archPath); err != nil {
		t.Fatalf("expected architecture-overview.md: %v", err)
	}
	glossaryPath := filepath.Join(wsDir, "openwiki", "knowledge", "glossary.md")
	if _, err := os.Stat(glossaryPath); err != nil {
		t.Fatalf("expected glossary.md: %v", err)
	}
	importedPath := filepath.Join(wsDir, "openwiki", "knowledge", "imported", "docs", "specs", "risk.md")
	if _, err := os.Stat(importedPath); err != nil {
		t.Fatalf("expected imported knowledge repo doc: %v", err)
	}
	gitSyncPath := filepath.Join(wsDir, "openwiki", "knowledge", "git-sync", "guides", "multi-doc-2.md")
	if _, err := os.Stat(gitSyncPath); err != nil {
		t.Fatalf("expected git-sync multi-doc-2.md: %v", err)
	}

	// Path traversal check
	badDocs := []db.ProjectCustomDoc{{ID: 2, ProjectID: "p1", DocPath: "../escape.md", Content: "x"}}
	if _, err := MaterializeProjectStaticKnowledge(wsDir, proj, repos, badDocs); err == nil {
		t.Fatalf("expected path traversal error")
	}

	// Integrity check & restore
	_ = os.WriteFile(glossaryPath, []byte("TAMPERED BY AI"), 0o644)
	tampered, err := VerifyStaticKnowledgeIntegrity(wsDir, checksums, docs, proj, repos)
	if err != nil {
		t.Fatalf("VerifyStaticKnowledgeIntegrity failed: %v", err)
	}
	if len(tampered) == 0 {
		t.Fatalf("expected tampered file to be detected")
	}
	restored, _ := os.ReadFile(glossaryPath)
	if string(restored) == "TAMPERED BY AI" {
		t.Fatalf("expected tampered file to be restored")
	}

	// EnsureProjectHubUpdateMetadata
	if err := EnsureProjectHubUpdateMetadata(wsDir); err != nil {
		t.Fatalf("EnsureProjectHubUpdateMetadata failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "openwiki", ".last-update.json")); err != nil {
		t.Fatalf("expected .last-update.json created: %v", err)
	}
}

func TestEvaluateStaticDocFreshness(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	docs := []db.ProjectCustomDoc{
		{
			ID:              1,
			DocPath:         "fresh.md",
			Title:           "Fresh",
			ReviewCycleDays: 30,
			ReviewedAt:      now.Add(-1 * 24 * time.Hour).Format(time.RFC3339),
			UpdatedAt:       now.Add(-5 * 24 * time.Hour).Format(time.RFC3339),
		},
		{
			ID:              2,
			DocPath:         "overdue.md",
			Title:           "Overdue",
			ReviewCycleDays: 30,
			ReviewedAt:      now.Add(-45 * 24 * time.Hour).Format(time.RFC3339),
			UpdatedAt:       now.Add(-45 * 24 * time.Hour).Format(time.RFC3339),
		},
		{
			ID:              3,
			DocPath:         "code-changed.md",
			Title:           "Code Changed",
			ReviewCycleDays: 90,
			ReviewedAt:      now.Add(-10 * 24 * time.Hour).Format(time.RFC3339),
			UpdatedAt:       now.Add(-10 * 24 * time.Hour).Format(time.RFC3339),
		},
	}
	latestMemberCodeUpdate := now.Add(-2 * 24 * time.Hour)

	reports := EvaluateStaticDocsFreshness(docs, latestMemberCodeUpdate, now)
	if len(reports) != 3 {
		t.Fatalf("expected 3 reports, got %d", len(reports))
	}
	if reports[0].Status != "fresh" {
		t.Fatalf("expected fresh, got %s", reports[0].Status)
	}
	if reports[1].Status != "overdue" {
		t.Fatalf("expected overdue, got %s", reports[1].Status)
	}
	if reports[2].Status != "needs_review_code_changed" {
		t.Fatalf("expected needs_review_code_changed, got %s", reports[2].Status)
	}
}
