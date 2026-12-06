package knowledge

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/openwiki/orchestrator/internal/scheduler"
)

// FileChange represents a single file mutation in a static knowledge publish batch.
type FileChange struct {
	RelPath string `json:"rel_path"`
	Content string `json:"content"`
	Action  string `json:"action"` // "upsert" (default) or "delete"
}

// PublishResult describes the outcome of publishing static knowledge files to the remote hub.
type PublishResult struct {
	CommitSHA    string `json:"commit_sha"`
	FilesChanged int    `json:"files_changed"`
}

// ScopeRef identifies a static knowledge scope.
type ScopeRef struct {
	ScopeType string `json:"scope_type"`
	ScopeID   string `json:"scope_id"`
}

// SyncResult describes the outcome of pulling remote static knowledge changes.
type SyncResult struct {
	SkippedSelfPush bool       `json:"skipped_self_push"`
	BeforeSHA       string     `json:"before_sha"`
	AfterSHA        string     `json:"after_sha"`
	ChangedFiles    []string   `json:"changed_files"`
	ImpactedScopes  []ScopeRef `json:"impacted_scopes"`
}

// ScannedStaticDoc represents a static knowledge document discovered in the local hub checkout.
type ScannedStaticDoc struct {
	DocID       string
	ScopeType   string
	ScopeID     string
	RelPath     string
	Frontmatter StaticFrontmatter
	CommitSHA   string
}

// StaticGitOpsManager manages bidirectional Git synchronization and local mirroring
// for the static knowledge hub repository.
type StaticGitOpsManager struct {
	mu               sync.Mutex
	baseDir          string
	staticHubDir     string
	globalStaticDir  string
	lastPublishedSHA string
	lastURL          string
}

// NewStaticGitOpsManager constructs a StaticGitOpsManager rooted at baseDir.
func NewStaticGitOpsManager(baseDir string) *StaticGitOpsManager {
	return &StaticGitOpsManager{
		baseDir:         baseDir,
		staticHubDir:    filepath.Join(baseDir, "static-hub"),
		globalStaticDir: filepath.Join(baseDir, "global-static"),
	}
}

// GlobalStaticDir returns the path to the local global-static mirror directory.
func (m *StaticGitOpsManager) GlobalStaticDir() string {
	return m.globalStaticDir
}

// StaticHubDir returns the path to the local static-hub Git checkout directory.
func (m *StaticGitOpsManager) StaticHubDir() string {
	return m.staticHubDir
}

// ScopeRootRel returns the slash-separated relative root directory within a knowledge hub
// for the given scopeType and scopeID.
func ScopeRootRel(scopeType, scopeID string) (string, error) {
	switch strings.TrimSpace(scopeType) {
	case "global":
		return "global", nil
	case "repo":
		encoded := EncodeRepoScopeKey(scopeID)
		if encoded == "" || encoded == "." || encoded == ".." {
			return "", errors.New("repo scope_id must not be empty")
		}
		return path.Join("repos", encoded), nil
	case "project":
		trimmed := strings.TrimSpace(scopeID)
		if trimmed == "" || trimmed == "." || strings.Contains(trimmed, "/") || strings.Contains(trimmed, "\\") || strings.Contains(trimmed, "..") {
			return "", fmt.Errorf("invalid project scope_id %q", scopeID)
		}
		return path.Join("projects", trimmed), nil
	default:
		return "", fmt.Errorf("unsupported scope_type %q", scopeType)
	}
}

// ScopeRootRel returns the slash-separated relative root directory within static-hub
// for the given scopeType and scopeID.
func (m *StaticGitOpsManager) ScopeRootRel(scopeType, scopeID string) (string, error) {
	return ScopeRootRel(scopeType, scopeID)
}

// PublishFiles validates, normalizes frontmatter, writes/deletes files in the static-hub,
// commits, and pushes to the remote Git repository.
func (m *StaticGitOpsManager) PublishFiles(
	gitURL, branch, scopeType, scopeID string,
	files []FileChange,
	commitMsg, author string,
) (*PublishResult, error) {
	if len(files) == 0 {
		return nil, errors.New("no files provided")
	}
	if len(files) > MaxBatchUploadFiles {
		return nil, fmt.Errorf("batch exceeds maximum of %d files", MaxBatchUploadFiles)
	}

	scopeRel, err := m.ScopeRootRel(scopeType, scopeID)
	if err != nil {
		return nil, err
	}

	type validatedChange struct {
		relPath string
		content string
		action  string
	}
	validated := make([]validatedChange, 0, len(files))
	for _, f := range files {
		cleanRel, err := SanitizeRelPath(f.RelPath)
		if err != nil {
			return nil, fmt.Errorf("invalid rel_path %q: %w", f.RelPath, err)
		}
		action := strings.ToLower(strings.TrimSpace(f.Action))
		if action == "" {
			action = "upsert"
		}
		switch action {
		case "upsert":
			if len(f.Content) > MaxSingleUploadBytes {
				return nil, fmt.Errorf("file %q exceeds maximum size of %d bytes", cleanRel, MaxSingleUploadBytes)
			}
		case "delete":
		default:
			return nil, fmt.Errorf("unsupported action %q for %q", f.Action, cleanRel)
		}
		validated = append(validated, validatedChange{
			relPath: cleanRel,
			content: f.Content,
			action:  action,
		})
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := scheduler.EnsureGitRepoInitialized(gitURL, m.staticHubDir, branch); err != nil {
		return nil, err
	}
	if err := scheduler.GitPullRebase(m.staticHubDir, branch); err != nil {
		return nil, err
	}

	scopeDir := filepath.Join(m.staticHubDir, filepath.FromSlash(scopeRel))
	for _, vc := range validated {
		targetPath := filepath.Join(scopeDir, filepath.FromSlash(vc.relPath))
		if vc.action == "delete" {
			if err := os.Remove(targetPath); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("delete %s: %w", vc.relPath, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return nil, fmt.Errorf("mkdir %s: %w", vc.relPath, err)
		}
		normalized := EnsureFrontmatter(vc.content, path.Base(vc.relPath), author)
		if err := os.WriteFile(targetPath, []byte(normalized), 0o644); err != nil {
			return nil, fmt.Errorf("write %s: %w", vc.relPath, err)
		}
	}

	authorEmail := ""
	if strings.TrimSpace(author) != "" {
		authorEmail = strings.TrimSpace(author) + "@openwiki.local"
	}
	sha, err := scheduler.GitCommitAndPush(m.staticHubDir, branch, author, authorEmail, commitMsg)
	if err != nil {
		return nil, err
	}

	m.lastPublishedSHA = sha
	m.lastURL = gitURL

	if strings.TrimSpace(scopeType) == "global" {
		if _, err := mirrorDirectory(filepath.Join(m.staticHubDir, "global"), m.globalStaticDir); err != nil {
			return nil, fmt.Errorf("refresh global-static mirror: %w", err)
		}
	}

	return &PublishResult{
		CommitSHA:    sha,
		FilesChanged: len(validated),
	}, nil
}

// SyncFromRemote pulls upstream changes into static-hub unless webhookAfterSHA matches
// the last commit pushed by this manager instance.
func (m *StaticGitOpsManager) SyncFromRemote(gitURL, branch, webhookAfterSHA string) (*SyncResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if trimmedWebhook := strings.TrimSpace(webhookAfterSHA); trimmedWebhook != "" &&
		m.lastPublishedSHA != "" &&
		strings.EqualFold(trimmedWebhook, strings.TrimSpace(m.lastPublishedSHA)) {
		return &SyncResult{
			SkippedSelfPush: true,
			BeforeSHA:       m.lastPublishedSHA,
			AfterSHA:        m.lastPublishedSHA,
		}, nil
	}

	if err := scheduler.EnsureGitRepoInitialized(gitURL, m.staticHubDir, branch); err != nil {
		return nil, err
	}

	beforeSHA, _ := scheduler.GitCurrentHead(m.staticHubDir)
	if err := scheduler.GitPullRebase(m.staticHubDir, branch); err != nil {
		return nil, err
	}
	afterSHA, _ := scheduler.GitCurrentHead(m.staticHubDir)

	var changedFiles []string
	if afterSHA != "" && afterSHA != beforeSHA {
		files, err := scheduler.GitDiffNameOnly(m.staticHubDir, beforeSHA, afterSHA)
		if err != nil {
			return nil, err
		}
		changedFiles = files
	}

	impacted := extractImpactedScopes(changedFiles)

	if _, err := mirrorDirectory(filepath.Join(m.staticHubDir, "global"), m.globalStaticDir); err != nil {
		return nil, fmt.Errorf("refresh global-static mirror: %w", err)
	}

	return &SyncResult{
		SkippedSelfPush: false,
		BeforeSHA:       beforeSHA,
		AfterSHA:        afterSHA,
		ChangedFiles:    changedFiles,
		ImpactedScopes:  impacted,
	}, nil
}

// ScanAllDocs walks global/, repos/, and projects/ inside static-hub and returns
// metadata for every static knowledge document found.
func (m *StaticGitOpsManager) ScanAllDocs() ([]ScannedStaticDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	commitSHA, _ := scheduler.GitCurrentHead(m.staticHubDir)
	var docs []ScannedStaticDoc

	if err := scanScopeRoot(filepath.Join(m.staticHubDir, "global"), "global", "global", commitSHA, &docs); err != nil {
		return nil, err
	}

	for _, group := range []struct {
		dir       string
		scopeType string
		decode    func(string) string
	}{
		{dir: "repos", scopeType: "repo", decode: DecodeRepoScopeKey},
		{dir: "projects", scopeType: "project", decode: func(s string) string { return s }},
	} {
		groupDir := filepath.Join(m.staticHubDir, group.dir)
		entries, err := os.ReadDir(groupDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			scopeID := group.decode(entry.Name())
			root := filepath.Join(groupDir, entry.Name())
			if err := scanScopeRoot(root, group.scopeType, scopeID, commitSHA, &docs); err != nil {
				return nil, err
			}
		}
	}

	return docs, nil
}

// ReadDoc reads a single static knowledge document and parses its frontmatter.
func (m *StaticGitOpsManager) ReadDoc(scopeType, scopeID, relPath string) (string, StaticFrontmatter, error) {
	cleanRel, err := SanitizeRelPath(relPath)
	if err != nil {
		return "", StaticFrontmatter{}, err
	}
	scopeRel, err := m.ScopeRootRel(scopeType, scopeID)
	if err != nil {
		return "", StaticFrontmatter{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	fullPath := filepath.Join(m.staticHubDir, filepath.FromSlash(scopeRel), filepath.FromSlash(cleanRel))
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return "", StaticFrontmatter{}, err
	}
	fm, _ := ParseFrontmatter(string(data), path.Base(cleanRel))
	return string(data), fm, nil
}

// MirrorScopeToKnowledgeDir mirrors all files for the given scope into
// <targetKnowledgeDir>/org-static, removing stale files strictly inside org-static/
// without touching sibling directories such as in-repo/.
func (m *StaticGitOpsManager) MirrorScopeToKnowledgeDir(scopeType, scopeID, targetKnowledgeDir string) (int, error) {
	scopeRel, err := m.ScopeRootRel(scopeType, scopeID)
	if err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	srcDir := filepath.Join(m.staticHubDir, filepath.FromSlash(scopeRel))
	dstDir := filepath.Join(targetKnowledgeDir, "org-static")
	return mirrorDirectory(srcDir, dstDir)
}

func mirrorDirectory(srcDir, dstDir string) (int, error) {
	if err := os.RemoveAll(dstDir); err != nil {
		return 0, fmt.Errorf("clean mirror dir: %w", err)
	}
	if _, err := os.Stat(srcDir); os.IsNotExist(err) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}

	count := 0
	err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dstDir, rel)
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dstPath, data, 0o644); err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func scanScopeRoot(rootDir, scopeType, scopeID, commitSHA string, out *[]ScannedStaticDoc) error {
	if _, err := os.Stat(rootDir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fm, _ := ParseFrontmatter(string(data), path.Base(relSlash))
		*out = append(*out, ScannedStaticDoc{
			DocID:       ComputeDocID(scopeType, scopeID, relSlash),
			ScopeType:   scopeType,
			ScopeID:     scopeID,
			RelPath:     relSlash,
			Frontmatter: fm,
			CommitSHA:   commitSHA,
		})
		return nil
	})
}

func extractImpactedScopes(changedFiles []string) []ScopeRef {
	seen := make(map[ScopeRef]struct{})
	var scopes []ScopeRef
	for _, f := range changedFiles {
		parts := strings.Split(filepath.ToSlash(f), "/")
		if len(parts) < 2 {
			continue
		}
		var ref ScopeRef
		switch parts[0] {
		case "global":
			ref = ScopeRef{ScopeType: "global", ScopeID: "global"}
		case "repos":
			if len(parts) < 3 {
				continue
			}
			ref = ScopeRef{ScopeType: "repo", ScopeID: DecodeRepoScopeKey(parts[1])}
		case "projects":
			if len(parts) < 3 {
				continue
			}
			ref = ScopeRef{ScopeType: "project", ScopeID: parts[1]}
		default:
			continue
		}
		if _, ok := seen[ref]; !ok {
			seen[ref] = struct{}{}
			scopes = append(scopes, ref)
		}
	}
	return scopes
}
