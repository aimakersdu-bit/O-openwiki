package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/openwiki/orchestrator/internal/db"
)

// DigestStats summarizes the prepared symlink-free digest workspace.
type DigestStats struct {
	WorkspaceDir   string            `json:"workspace_dir"`
	MemberCount    int               `json:"member_count"`
	ReadyMembers   int               `json:"ready_members"`
	CopiedFiles    int               `json:"copied_files"`
	TotalBytes     int64             `json:"total_bytes"`
	DigestHash     string            `json:"digest_hash"`
	StaticChecksum map[string]string `json:"-"`
}

// DigestMemberManifestEntry describes one member repository inside members-manifest.json.
type DigestMemberManifestEntry struct {
	RepoID    string `json:"repo_id"`
	RepoName  string `json:"repo_name"`
	Alias     string `json:"alias"`
	Role      string `json:"role"`
	Ready     bool   `json:"ready"`
	DigestDir string `json:"digest_dir"`
}

// DigestWorkspaceManifest is written to <wsDir>/members-manifest.json.
type DigestWorkspaceManifest struct {
	Mode        string                      `json:"mode"`
	ProjectID   string                      `json:"project_id"`
	ProjectName string                      `json:"project_name"`
	Description string                      `json:"description,omitempty"`
	Members     []DigestMemberManifestEntry `json:"members"`
}

// PrepareDigestWorkspace prepares a symlink-free secondary digest workspace under project.LocalPath:
// 1. Initializes .git if needed and removes legacy root-level symlinks.
// 2. Lazily migrates legacy _project_hub/openwiki/knowledge/* into <wsDir>/openwiki/knowledge/.
// 3. Copies member repos' openwiki/*.md and openwiki/knowledge/ image assets into members/<alias>/openwiki/.
// 4. Materializes project static knowledge into <wsDir>/openwiki/knowledge/.
// 5. Writes members-manifest.json, .openwikiignore (without ignoring openwiki/knowledge/), and openwiki/INSTRUCTIONS.md.
func (m *WorkspaceManager) PrepareDigestWorkspace(
	project *db.Project,
	repos []db.RepoWithAlias,
	customDocs []db.ProjectCustomDoc,
) (*DigestStats, error) {
	wsDir := m.WorkspaceDir(project)
	if err := ensureGitRepo(wsDir); err != nil {
		return nil, err
	}

	// Remove legacy root-level symlinks (preserving real directories like members/, openwiki/, .git/).
	if entries, err := os.ReadDir(wsDir); err == nil {
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				_ = os.Remove(filepath.Join(wsDir, entry.Name()))
			}
		}
	}

	openwikiDir := filepath.Join(wsDir, "openwiki")
	knowledgeDir := filepath.Join(openwikiDir, "knowledge")
	membersRoot := filepath.Join(wsDir, "members")
	if err := os.MkdirAll(knowledgeDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir knowledge dir: %w", err)
	}
	if err := os.MkdirAll(membersRoot, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir members dir: %w", err)
	}

	// Lazy migration from legacy _project_hub/openwiki/knowledge/ (copy only if missing, preserve legacy dir).
	legacyKnowledgeDir := filepath.Join(wsDir, "_project_hub", "openwiki", "knowledge")
	if info, err := os.Stat(legacyKnowledgeDir); err == nil && info.IsDir() {
		_ = filepath.WalkDir(legacyKnowledgeDir, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, err := filepath.Rel(legacyKnowledgeDir, p)
			if err != nil {
				return nil
			}
			return copyFileIfMissing(p, filepath.Join(knowledgeDir, rel))
		})
	}

	stats := &DigestStats{WorkspaceDir: wsDir}
	manifest := DigestWorkspaceManifest{
		Mode:        "digest",
		ProjectID:   project.ID,
		ProjectName: project.Name,
		Description: project.Description,
		Members:     make([]DigestMemberManifestEntry, 0, len(repos)),
	}

	activeAliases := make(map[string]bool)
	for _, r := range repos {
		if strings.EqualFold(strings.TrimSpace(r.Role), "ignore") {
			continue
		}
		alias := r.AliasName
		if alias == "" {
			alias = r.ID
		}
		alias = sanitizeAlias(alias)
		activeAliases[alias] = true
		stats.MemberCount++

		dstOpenwiki := filepath.Join(membersRoot, alias, "openwiki")
		_ = os.RemoveAll(dstOpenwiki)

		srcOpenwiki := filepath.Join(r.LocalPath, "openwiki")
		copiedForMember := 0
		if info, err := os.Stat(srcOpenwiki); err == nil && info.IsDir() {
			if err := os.MkdirAll(dstOpenwiki, 0o755); err != nil {
				return nil, err
			}
			_ = filepath.WalkDir(srcOpenwiki, func(p string, d os.DirEntry, walkErr error) error {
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
				rel, err := filepath.Rel(srcOpenwiki, p)
				if err != nil {
					return nil
				}
				relSlash := filepath.ToSlash(rel)
				ext := strings.ToLower(filepath.Ext(name))
				inKnowledge := strings.HasPrefix(relSlash, "knowledge/")
				if ext != ".md" && !(inKnowledge && isStaticKnowledgeAsset(name)) {
					return nil
				}
				dstFile := filepath.Join(dstOpenwiki, rel)
				n, err := copyFileOverwrite(p, dstFile)
				if err != nil {
					return nil
				}
				copiedForMember++
				stats.CopiedFiles++
				stats.TotalBytes += n
				return nil
			})
		}

		ready := copiedForMember > 0
		if ready {
			stats.ReadyMembers++
		}
		manifest.Members = append(manifest.Members, DigestMemberManifestEntry{
			RepoID:    r.ID,
			RepoName:  r.Name,
			Alias:     alias,
			Role:      r.Role,
			Ready:     ready,
			DigestDir: filepath.ToSlash(filepath.Join("members", alias, "openwiki")),
		})
	}

	// Clean stale member digest directories
	if entries, err := os.ReadDir(membersRoot); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && !activeAliases[entry.Name()] {
				_ = os.RemoveAll(filepath.Join(membersRoot, entry.Name()))
			}
		}
	}

	// Materialize project static knowledge into <wsDir>/openwiki/knowledge/
	checksums, err := MaterializeProjectStaticKnowledge(wsDir, project, repos, customDocs)
	if err != nil {
		return nil, err
	}
	stats.StaticChecksum = checksums

	// Write members-manifest.json
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(wsDir, "members-manifest.json"), append(manifestBytes, '\n'), 0o644); err != nil {
		return nil, err
	}

	// Write .openwikiignore (must NOT ignore openwiki/knowledge/)
	if err := os.WriteFile(filepath.Join(wsDir, ".openwikiignore"), []byte(".git/\nnode_modules/\n"), 0o644); err != nil {
		return nil, err
	}

	// Write <wsDir>/openwiki/INSTRUCTIONS.md
	instr := renderDigestInstructions(project, manifest.Members)
	if err := os.WriteFile(filepath.Join(openwikiDir, "INSTRUCTIONS.md"), []byte(instr), 0o644); err != nil {
		return nil, err
	}

	digestHash, err := ComputeWorkspaceDigestHash(wsDir, project, repos, customDocs)
	if err != nil {
		return nil, err
	}
	stats.DigestHash = digestHash
	return stats, nil
}

func renderDigestInstructions(project *db.Project, members []DigestMemberManifestEntry) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# Project Digest Instructions: %s\n\n", project.Name))
	if strings.TrimSpace(project.Description) != "" {
		b.WriteString(strings.TrimSpace(project.Description) + "\n\n")
	}
	b.WriteString("## Scope & Ground Rules\n\n")
	b.WriteString("- Read member summaries from `members/<alias>/openwiki/`.\n")
	b.WriteString("- Read human-maintained authoritative specs and diagrams under `openwiki/knowledge/` as read-only reference; NEVER modify or delete files in `openwiki/knowledge/`.\n")
	b.WriteString("- Synthesize cross-repository architecture, end-to-end call flows, and domain boundaries into `openwiki/`.\n\n")
	b.WriteString("## Member Repositories\n\n")
	b.WriteString("| Alias | Repo ID | Role | Digest Path | Ready |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	for _, m := range members {
		role := m.Role
		if role == "" {
			role = "service"
		}
		b.WriteString(fmt.Sprintf("| %s | %s | %s | `%s` | %t |\n", m.Alias, m.RepoID, role, m.DigestDir, m.Ready))
	}
	if strings.TrimSpace(project.CustomPrompt) != "" {
		b.WriteString("\n## Project Custom Requirements\n\n")
		b.WriteString(strings.TrimSpace(project.CustomPrompt) + "\n")
	}
	return b.String()
}

// ComputeWorkspaceDigestHash hashes only member openwiki/*.md files, project static knowledge,
// custom_prompt, and member roles so source-only edits do not trigger redundant project rebuilds.
func ComputeWorkspaceDigestHash(
	wsDir string,
	project *db.Project,
	repos []db.RepoWithAlias,
	customDocs []db.ProjectCustomDoc,
) (string, error) {
	h := sha256.New()
	if project != nil {
		_, _ = fmt.Fprintf(h, "project:%s|%s|%s\n", project.ID, project.CustomPrompt, project.ArchitectureMD)
	}

	sortedRepos := append([]db.RepoWithAlias(nil), repos...)
	sort.Slice(sortedRepos, func(i, j int) bool { return sortedRepos[i].ID < sortedRepos[j].ID })
	for _, r := range sortedRepos {
		if strings.EqualFold(strings.TrimSpace(r.Role), "ignore") {
			continue
		}
		_, _ = fmt.Fprintf(h, "repo:%s|%s|%s\n", r.ID, r.AliasName, r.Role)
		openwikiDir := filepath.Join(r.LocalPath, "openwiki")
		var files []string
		_ = filepath.WalkDir(openwikiDir, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.ToLower(filepath.Ext(d.Name())) == ".md" {
				files = append(files, p)
			}
			return nil
		})
		sort.Strings(files)
		for _, f := range files {
			rel, _ := filepath.Rel(openwikiDir, f)
			data, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(data)
			_, _ = fmt.Fprintf(h, "md:%s=%x\n", filepath.ToSlash(rel), sum)
		}
	}

	sortedDocs := append([]db.ProjectCustomDoc(nil), customDocs...)
	sort.Slice(sortedDocs, func(i, j int) bool { return sortedDocs[i].DocPath < sortedDocs[j].DocPath })
	for _, d := range sortedDocs {
		sum := sha256.Sum256([]byte(d.Title + "\n" + d.Content))
		_, _ = fmt.Fprintf(h, "doc:%s=%x\n", d.DocPath, sum)
	}

	gitKnowledgeDir := filepath.Join(wsDir, "_knowledge_git")
	if info, err := os.Stat(gitKnowledgeDir); err == nil && info.IsDir() {
		var kFiles []string
		_ = filepath.WalkDir(gitKnowledgeDir, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if isStaticKnowledgeAsset(d.Name()) {
				kFiles = append(kFiles, p)
			}
			return nil
		})
		sort.Strings(kFiles)
		for _, kf := range kFiles {
			rel, _ := filepath.Rel(gitKnowledgeDir, kf)
			if data, err := os.ReadFile(kf); err == nil {
				sum := sha256.Sum256(data)
				_, _ = fmt.Fprintf(h, "gitk:%s=%x\n", filepath.ToSlash(rel), sum)
			}
		}
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFileOverwrite(src, dst string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	n, err := io.Copy(out, in)
	if err != nil {
		return n, err
	}
	return n, out.Close()
}

