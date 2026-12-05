package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DiffCategory classifies a set of git-changed file paths for build routing.
type DiffCategory string

const (
	DiffNone          DiffCategory = "none"
	DiffKnowledgeOnly DiffCategory = "knowledge_only"
	DiffNonCodeOnly   DiffCategory = "non_code_only"
	DiffCodeChanged   DiffCategory = "code_changed"
)

// ResolveKnowledgeRelDir resolves the repository-relative POSIX path of the active knowledge directory
// using FindKnowledgeSourceDir (supporting .openwikirc, doc/knowledge, docs, wiki). Falls back to "doc/knowledge".
func ResolveKnowledgeRelDir(repoPath string) string {
	srcDir := FindKnowledgeSourceDir(repoPath)
	if srcDir == "" {
		return "doc/knowledge"
	}
	rel, err := filepath.Rel(repoPath, srcDir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "doc/knowledge"
	}
	return filepath.ToSlash(strings.Trim(rel, "/"))
}

// ListGitChangedFiles returns repository-relative POSIX paths changed between oldHead and newHead.
func ListGitChangedFiles(repoPath, oldHead, newHead string) ([]string, error) {
	if strings.TrimSpace(oldHead) == "" || strings.TrimSpace(newHead) == "" || oldHead == newHead {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := gitOutput(ctx, repoPath, "diff", "--name-only", oldHead+".."+newHead)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			files = append(files, filepath.ToSlash(trimmed))
		}
	}
	return files, nil
}

// ClassifyGitDiff categorizes changed repository paths into DiffNone, DiffKnowledgeOnly, DiffNonCodeOnly, or DiffCodeChanged.
func ClassifyGitDiff(changedFiles []string, knowledgeRelDir string) DiffCategory {
	if len(changedFiles) == 0 {
		return DiffNone
	}
	kPrefix := strings.Trim(filepath.ToSlash(strings.TrimSpace(knowledgeRelDir)), "/")
	if kPrefix == "" {
		kPrefix = "doc/knowledge"
	}
	kPrefixSlash := kPrefix + "/"

	allKnowledge := true
	allNonCode := true
	for _, f := range changedFiles {
		norm := strings.TrimLeft(filepath.ToSlash(strings.TrimSpace(f)), "/")
		if norm == "" {
			continue
		}
		isKnowledge := norm == kPrefix || strings.HasPrefix(norm, kPrefixSlash)
		if !isKnowledge {
			allKnowledge = false
		}
		if !isKnowledge && !isNonCodePath(norm) {
			allNonCode = false
		}
	}
	if allKnowledge {
		return DiffKnowledgeOnly
	}
	if allNonCode {
		return DiffNonCodeOnly
	}
	return DiffCodeChanged
}

func isNonCodePath(norm string) bool {
	lower := strings.ToLower(norm)
	if lower == "openwiki" || strings.HasPrefix(lower, "openwiki/") ||
		strings.HasPrefix(lower, ".github/") || strings.HasPrefix(lower, ".gitlab/") ||
		strings.HasPrefix(lower, ".vscode/") || strings.HasPrefix(lower, ".idea/") {
		return true
	}
	base := filepath.Base(lower)
	switch base {
	case ".gitignore", ".gitattributes", ".editorconfig", ".prettierrc", ".eslintignore",
		"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "go.sum", "cargo.lock", "poetry.lock":
		return true
	}
	return false
}

// AdvanceLastUpdateGitHead advances gitHead in <wikiDir>/.last-update.json without invoking the LLM,
// preventing non-code commits (CI, lockfiles, openwiki/) from repeatedly triggering diffs on subsequent nights.
func AdvanceLastUpdateGitHead(wikiDir, newHead string) error {
	if strings.TrimSpace(wikiDir) == "" || strings.TrimSpace(newHead) == "" {
		return nil
	}
	metaPath := filepath.Join(wikiDir, ".last-update.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	payload["gitHead"] = newHead
	out, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	tmp := metaPath + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, metaPath)
}

