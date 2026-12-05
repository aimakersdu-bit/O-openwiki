package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	CustomPageKindAIDynamic   = "ai_dynamic"
	CustomPageKindHumanStatic = "human_static"
)

// RepoCustomPage represents a per-repo Qoder-style custom AI topic page or human-authored static knowledge page.
type RepoCustomPage struct {
	ID              int64    `json:"id"`
	RepoID          string   `json:"repo_id"`
	DocPath         string   `json:"doc_path"`
	Title           string   `json:"title"`
	Kind            string   `json:"kind"` // "ai_dynamic" | "human_static"
	SeedPaths       []string `json:"seed_paths"`
	Prompt          string   `json:"prompt"`
	StaticContent   string   `json:"static_content"`
	Owner           string   `json:"owner"`
	ReviewedAt      string   `json:"reviewed_at"`
	ReviewCycleDays int      `json:"review_cycle_days"`
	LastGeneratedAt string   `json:"last_generated_at"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

// NormalizeCustomDocPath validates and canonicalizes a custom page path according to its kind.
// - For "ai_dynamic": returns "/openwiki/<rel>.md", rejecting traversal, reserved files, and /openwiki/knowledge/.
// - For "human_static": returns "<rel>.md" relative to openwiki/knowledge/, rejecting traversal and hidden files.
func NormalizeCustomDocPath(kind, raw string) (string, error) {
	cleaned := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if cleaned == "" {
		return "", fmt.Errorf("doc_path 不能为空")
	}
	for _, r := range cleaned {
		if r < ' ' || r == '\x7f' {
			return "", fmt.Errorf("doc_path 包含非法控制字符")
		}
	}

	parts := strings.Split(cleaned, "/")
	for _, seg := range parts {
		if seg == ".." || seg == "." || strings.HasPrefix(seg, ".") {
			return "", fmt.Errorf("doc_path 不允许包含 . / .. 或隐藏目录段: %q", raw)
		}
	}

	unrooted := strings.TrimLeft(cleaned, "/")
	if !strings.HasSuffix(strings.ToLower(unrooted), ".md") {
		return "", fmt.Errorf("doc_path 必须以 .md 结尾: %q", raw)
	}

	if kind == CustomPageKindHumanStatic {
		rel := strings.TrimPrefix(unrooted, "openwiki/knowledge/")
		rel = strings.TrimPrefix(rel, "knowledge/")
		rel = path.Clean(rel)
		if rel == "." || rel == "" || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") {
			return "", fmt.Errorf("非法人工静态知识路径: %q", raw)
		}
		return rel, nil
	}

	// Default: ai_dynamic
	rel := strings.TrimPrefix(unrooted, "openwiki/")
	rel = path.Clean(rel)
	if rel == "." || rel == "" || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("非法自定义页面路径: %q", raw)
	}
	lowerRel := strings.ToLower(rel)
	base := strings.ToLower(path.Base(rel))
	if base == "quickstart.md" || base == "index.md" || base == "log.md" || base == "instructions.md" {
		return "", fmt.Errorf("不允许覆盖保留文件 %s", path.Base(rel))
	}
	if lowerRel == "knowledge" || strings.HasPrefix(lowerRel, "knowledge/") {
		return "", fmt.Errorf("AI 自定义页面不允许写入人工只读目录 knowledge/")
	}
	return "/openwiki/" + rel, nil
}

// SyncRepoInstructionsFile atomically writes or removes <wikiDir>/INSTRUCTIONS.md.
func SyncRepoInstructionsFile(wikiDir, instructions string) error {
	if strings.TrimSpace(wikiDir) == "" {
		return fmt.Errorf("wikiDir is empty")
	}
	target := filepath.Join(wikiDir, "INSTRUCTIONS.md")
	trimmed := strings.TrimSpace(instructions)
	if trimmed == "" {
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(wikiDir, 0o755); err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, []byte(trimmed+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// UpdateRepoCustomInstructions updates repos.custom_instructions in DB.
func (db *DB) UpdateRepoCustomInstructions(repoID, instructions string) error {
	timeStr := time.Now().Local().Format("2006-01-02 15:04:05")
	_, err := db.conn.Exec(`UPDATE repos SET custom_instructions = ?, updated_at = ? WHERE id = ?`,
		instructions, timeStr, repoID)
	return err
}

// UpdateBuildTelemetry records v0.9.0 build classification and page-level counters.
func (db *DB) UpdateBuildTelemetry(buildID int64, buildKind string, pagesUpdated, pagesDeferred int) error {
	if buildID <= 0 || db == nil || db.conn == nil {
		return nil
	}
	if strings.TrimSpace(buildKind) == "" {
		buildKind = "incremental"
	}
	_, err := db.conn.Exec(`UPDATE builds SET build_kind = ?, pages_updated = ?, pages_deferred = ? WHERE id = ?`,
		buildKind, pagesUpdated, pagesDeferred, buildID)
	return err
}

// UpsertRepoCustomPage creates or updates a custom page definition for a repo.
func (db *DB) UpsertRepoCustomPage(p *RepoCustomPage) error {
	if p == nil {
		return fmt.Errorf("page is nil")
	}
	if p.Kind != CustomPageKindHumanStatic {
		p.Kind = CustomPageKindAIDynamic
	}
	normPath, err := NormalizeCustomDocPath(p.Kind, p.DocPath)
	if err != nil {
		return err
	}
	p.DocPath = normPath
	if p.ReviewCycleDays <= 0 {
		p.ReviewCycleDays = 90
	}
	seedJSON, _ := json.Marshal(p.SeedPaths)

	if p.ID > 0 {
		_, err = db.conn.Exec(`UPDATE repo_custom_pages
			SET doc_path = ?, title = ?, kind = ?, seed_paths = ?, prompt = ?, static_content = ?, owner = ?, review_cycle_days = ?
			WHERE id = ? AND repo_id = ?`,
			p.DocPath, p.Title, p.Kind, string(seedJSON), p.Prompt, p.StaticContent, p.Owner, p.ReviewCycleDays, p.ID, p.RepoID)
		return err
	}

	res, err := db.conn.Exec(`INSERT INTO repo_custom_pages
		(repo_id, doc_path, title, kind, seed_paths, prompt, static_content, owner, review_cycle_days, reviewed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, CASE WHEN ? = 'human_static' THEN CURRENT_TIMESTAMP ELSE NULL END)
		ON DUPLICATE KEY UPDATE
			title = VALUES(title),
			kind = VALUES(kind),
			seed_paths = VALUES(seed_paths),
			prompt = VALUES(prompt),
			static_content = VALUES(static_content),
			owner = VALUES(owner),
			review_cycle_days = VALUES(review_cycle_days)`,
		p.RepoID, p.DocPath, p.Title, p.Kind, string(seedJSON), p.Prompt, p.StaticContent, p.Owner, p.ReviewCycleDays, p.Kind)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil && id > 0 {
		p.ID = id
	}
	return nil
}

// ListRepoCustomPages returns all custom pages configured for a repository.
func (db *DB) ListRepoCustomPages(repoID string) ([]RepoCustomPage, error) {
	rows, err := db.conn.Query(`SELECT id, repo_id, doc_path, title, kind,
		COALESCE(seed_paths,'[]'), COALESCE(prompt,''), COALESCE(static_content,''),
		COALESCE(owner,''), COALESCE(DATE_FORMAT(reviewed_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(review_cycle_days, 90), COALESCE(DATE_FORMAT(last_generated_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s'),''), COALESCE(DATE_FORMAT(updated_at, '%Y-%m-%d %H:%i:%s'),'')
		FROM repo_custom_pages WHERE repo_id = ? ORDER BY kind ASC, doc_path ASC`, repoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pages []RepoCustomPage
	for rows.Next() {
		var p RepoCustomPage
		var seedJSON string
		if err := rows.Scan(&p.ID, &p.RepoID, &p.DocPath, &p.Title, &p.Kind,
			&seedJSON, &p.Prompt, &p.StaticContent,
			&p.Owner, &p.ReviewedAt, &p.ReviewCycleDays, &p.LastGeneratedAt,
			&p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(seedJSON), &p.SeedPaths)
		if p.SeedPaths == nil {
			p.SeedPaths = []string{}
		}
		pages = append(pages, p)
	}
	return pages, rows.Err()
}

// GetRepoCustomPage fetches a single custom page by ID and repoID.
func (db *DB) GetRepoCustomPage(repoID string, pageID int64) (*RepoCustomPage, error) {
	var p RepoCustomPage
	var seedJSON string
	err := db.conn.QueryRow(`SELECT id, repo_id, doc_path, title, kind,
		COALESCE(seed_paths,'[]'), COALESCE(prompt,''), COALESCE(static_content,''),
		COALESCE(owner,''), COALESCE(DATE_FORMAT(reviewed_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(review_cycle_days, 90), COALESCE(DATE_FORMAT(last_generated_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s'),''), COALESCE(DATE_FORMAT(updated_at, '%Y-%m-%d %H:%i:%s'),'')
		FROM repo_custom_pages WHERE id = ? AND repo_id = ?`, pageID, repoID).
		Scan(&p.ID, &p.RepoID, &p.DocPath, &p.Title, &p.Kind,
			&seedJSON, &p.Prompt, &p.StaticContent,
			&p.Owner, &p.ReviewedAt, &p.ReviewCycleDays, &p.LastGeneratedAt,
			&p.CreatedAt, &p.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(seedJSON), &p.SeedPaths)
	if p.SeedPaths == nil {
		p.SeedPaths = []string{}
	}
	return &p, nil
}

// DeleteRepoCustomPage deletes a custom page by ID and repoID.
func (db *DB) DeleteRepoCustomPage(repoID string, pageID int64) error {
	_, err := db.conn.Exec(`DELETE FROM repo_custom_pages WHERE id = ? AND repo_id = ?`, pageID, repoID)
	return err
}

// MarkRepoCustomPageGenerated updates last_generated_at timestamp.
func (db *DB) MarkRepoCustomPageGenerated(repoID string, pageID int64) error {
	_, err := db.conn.Exec(`UPDATE repo_custom_pages SET last_generated_at = CURRENT_TIMESTAMP WHERE id = ? AND repo_id = ?`, pageID, repoID)
	return err
}

// MarkRepoCustomPageReviewed updates reviewed_at timestamp for a human static knowledge page.
func (db *DB) MarkRepoCustomPageReviewed(repoID string, pageID int64) error {
	_, err := db.conn.Exec(`UPDATE repo_custom_pages SET reviewed_at = CURRENT_TIMESTAMP WHERE id = ? AND repo_id = ?`, pageID, repoID)
	return err
}

