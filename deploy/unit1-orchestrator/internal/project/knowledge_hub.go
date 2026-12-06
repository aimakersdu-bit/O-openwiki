package project

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

// StaticDocFreshnessReport summarizes review freshness for one project custom doc.
type StaticDocFreshnessReport struct {
	DocID           int64  `json:"doc_id"`
	DocPath         string `json:"doc_path"`
	Title           string `json:"title"`
	Owner           string `json:"owner"`
	ReviewedAt      string `json:"reviewed_at"`
	ReviewCycleDays int    `json:"review_cycle_days"`
	DaysSinceReview int    `json:"days_since_review"`
	Status          string `json:"status"` // fresh | overdue | needs_review_code_changed
}

// MaterializeProjectStaticKnowledge writes project-level architecture_md, knowledge-role
// repositories, and DB-backed project_custom_docs into <wsDir>/openwiki/knowledge/.
// Returns a map of relative-to-knowledge-dir path -> SHA-256 hex checksum.
func MaterializeProjectStaticKnowledge(
	wsDir string,
	proj *db.Project,
	repos []db.RepoWithAlias,
	customDocs []db.ProjectCustomDoc,
) (map[string]string, error) {
	knowledgeDir := filepath.Join(wsDir, "openwiki", "knowledge")
	if err := os.MkdirAll(knowledgeDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir knowledge dir: %w", err)
	}

	checksums := make(map[string]string)

	writeTracked := func(relPath string, data []byte) error {
		cleanRel := filepath.ToSlash(filepath.Clean(relPath))
		if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
			return fmt.Errorf("invalid knowledge relative path: %q", relPath)
		}
		target := filepath.Join(knowledgeDir, filepath.FromSlash(cleanRel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		checksums[cleanRel] = hex.EncodeToString(sum[:])
		return nil
	}

	if proj != nil && strings.TrimSpace(proj.ArchitectureMD) != "" {
		content := proj.ArchitectureMD
		if !strings.HasPrefix(strings.TrimSpace(content), "---") {
			content = fmt.Sprintf("---\ntitle: %s Architecture Overview\ntype: Knowledge\n---\n\n%s\n", proj.Name, strings.TrimSpace(content))
		}
		if err := writeTracked("architecture-overview.md", []byte(content)); err != nil {
			return nil, err
		}
	}

	for _, r := range repos {
		if !strings.EqualFold(strings.TrimSpace(r.Role), "knowledge") {
			continue
		}
		if strings.TrimSpace(r.LocalPath) == "" {
			continue
		}
		alias := r.AliasName
		if alias == "" {
			alias = r.Name
		}
		if alias == "" {
			alias = r.ID
		}
		alias = sanitizeAlias(alias)
		if err := copyKnowledgeTree(r.LocalPath, filepath.Join("imported", alias), writeTracked); err != nil {
			return nil, fmt.Errorf("copy knowledge repo %s: %w", alias, err)
		}
	}

	// Copy external GitOps knowledge repository (cloned/pulled into <wsDir>/_knowledge_git)
	gitKnowledgeDir := filepath.Join(wsDir, "_knowledge_git")
	if info, err := os.Stat(gitKnowledgeDir); err == nil && info.IsDir() {
		if err := copyKnowledgeTree(gitKnowledgeDir, "git-sync", writeTracked); err != nil {
			return nil, fmt.Errorf("copy git-sync knowledge: %w", err)
		}
	}

	for _, doc := range customDocs {
		normPath, err := db.NormalizeProjectDocPath(doc.DocPath)
		if err != nil {
			return nil, err
		}
		content := doc.Content
		if !strings.HasPrefix(strings.TrimSpace(content), "---") {
			title := strings.TrimSpace(doc.Title)
			if title == "" {
				title = normPath
			}
			content = fmt.Sprintf("---\ntitle: %s\ntype: Knowledge\nowner: %s\n---\n\n%s\n", title, doc.Owner, strings.TrimSpace(content))
		}
		if err := writeTracked(normPath, []byte(content)); err != nil {
			return nil, err
		}
	}

	return checksums, nil
}

func copyKnowledgeTree(srcRoot, dstRelPrefix string, writeTracked func(relPath string, data []byte) error) error {
	info, err := os.Stat(srcRoot)
	if err != nil || !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(srcRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !isStaticKnowledgeAsset(name) {
			return nil
		}
		rel, err := filepath.Rel(srcRoot, p)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return writeTracked(filepath.ToSlash(filepath.Join(dstRelPrefix, rel)), data)
	})
}

func isStaticKnowledgeAsset(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".md", ".png", ".jpg", ".jpeg", ".svg", ".webp", ".pdf":
		return true
	default:
		return false
	}
}

// VerifyStaticKnowledgeIntegrity checks materialized files under <wsDir>/openwiki/knowledge/
// against beforeChecksums and restores any tampered or deleted files from DB/inputs.
func VerifyStaticKnowledgeIntegrity(
	wsDir string,
	beforeChecksums map[string]string,
	customDocs []db.ProjectCustomDoc,
	proj *db.Project,
	repos []db.RepoWithAlias,
) ([]string, error) {
	if len(beforeChecksums) == 0 {
		return nil, nil
	}
	knowledgeDir := filepath.Join(wsDir, "openwiki", "knowledge")
	var tampered []string
	for rel, expected := range beforeChecksums {
		target := filepath.Join(knowledgeDir, filepath.FromSlash(rel))
		data, err := os.ReadFile(target)
		if err != nil {
			tampered = append(tampered, rel)
			continue
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != expected {
			tampered = append(tampered, rel)
		}
	}
	if len(tampered) > 0 {
		if _, err := MaterializeProjectStaticKnowledge(wsDir, proj, repos, customDocs); err != nil {
			return tampered, fmt.Errorf("restore static knowledge: %w", err)
		}
	}
	return tampered, nil
}

// EnsureProjectHubUpdateMetadata ensures <wsDir> has .git and openwiki/.last-update.json
// so SyncWikiWorkspacesRegistry can register the project hub for federated retrieval.
func EnsureProjectHubUpdateMetadata(wsDir string) error {
	if err := ensureGitRepo(wsDir); err != nil {
		return err
	}
	openwikiDir := filepath.Join(wsDir, "openwiki")
	if err := os.MkdirAll(openwikiDir, 0o755); err != nil {
		return err
	}
	metaPath := filepath.Join(openwikiDir, ".last-update.json")
	if _, err := os.Stat(metaPath); err == nil {
		return nil
	}
	return os.WriteFile(metaPath, []byte("{\"status\":\"complete\"}\n"), 0o644)
}

func ensureGitRepo(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cmd := exec.Command("git", "init")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git init %s: %v (%s)", dir, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// EvaluateStaticDocsFreshness computes freshness status for each custom doc relative to now and latestMemberCodeUpdate.
func EvaluateStaticDocsFreshness(docs []db.ProjectCustomDoc, latestMemberCodeUpdate time.Time, now time.Time) []StaticDocFreshnessReport {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	reports := make([]StaticDocFreshnessReport, 0, len(docs))
	for _, doc := range docs {
		cycle := doc.ReviewCycleDays
		if cycle <= 0 {
			cycle = 30
		}
		reviewedStr := strings.TrimSpace(doc.ReviewedAt)
		if reviewedStr == "" {
			reviewedStr = strings.TrimSpace(doc.UpdatedAt)
		}
		reviewedAt, ok := parseFlexibleTimestamp(reviewedStr)
		status := "fresh"
		daysSince := 0
		if !ok {
			status = "overdue"
			daysSince = cycle + 1
		} else {
			daysSince = int(now.Sub(reviewedAt).Hours() / 24)
			if daysSince < 0 {
				daysSince = 0
			}
			if now.Sub(reviewedAt) > time.Duration(cycle)*24*time.Hour {
				status = "overdue"
			} else if !latestMemberCodeUpdate.IsZero() && reviewedAt.Before(latestMemberCodeUpdate) {
				status = "needs_review_code_changed"
			}
		}
		reports = append(reports, StaticDocFreshnessReport{
			DocID:           doc.ID,
			DocPath:         doc.DocPath,
			Title:           doc.Title,
			Owner:           doc.Owner,
			ReviewedAt:      reviewedStr,
			ReviewCycleDays: cycle,
			DaysSinceReview: daysSince,
			Status:          status,
		})
	}
	return reports
}

func parseFlexibleTimestamp(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func copyFileIfMissing(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

