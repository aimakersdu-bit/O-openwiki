package db

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
)

// ProjectCustomDoc represents a human-maintained static knowledge document for a multi-repo project.
type ProjectCustomDoc struct {
	ID              int64  `json:"id"`
	ProjectID       string `json:"project_id"`
	DocPath         string `json:"doc_path"`
	Title           string `json:"title"`
	Content         string `json:"content"`
	Owner           string `json:"owner"`
	ReviewedAt      string `json:"reviewed_at"`
	ReviewCycleDays int    `json:"review_cycle_days"`
	UpdatedBy       string `json:"updated_by"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// MCPToken represents an access token for domain-scoped MCP calls.
type MCPToken struct {
	ID                int64  `json:"id"`
	TokenHash         string `json:"-"`
	TokenPrefix       string `json:"token_prefix"`
	Name              string `json:"name"`
	UserID            string `json:"user_id"`
	Role              string `json:"role"`
	AuthorizedDomains string `json:"authorized_domains"`
	RevokedAt         string `json:"revoked_at"`
	ExpiresAt         string `json:"expires_at"`
	CreatedAt         string `json:"created_at"`
}

// NormalizeProjectDocPath normalizes a project static knowledge doc path relative to openwiki/knowledge/.
func NormalizeProjectDocPath(raw string) (string, error) {
	return NormalizeCustomDocPath(CustomPageKindHumanStatic, raw)
}

// HashMCPToken computes the SHA-256 hex digest of a bearer MCP token.
func HashMCPToken(rawToken string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	return hex.EncodeToString(sum[:])
}

// GenerateMCPToken creates a random bearer token (`owm_<hex>`), its SHA-256 hash, and a masked prefix.
func GenerateMCPToken() (rawToken, tokenHash, prefix string, err error) {
	buf := make([]byte, 24)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", err
	}
	rawToken = "owm_" + hex.EncodeToString(buf)
	tokenHash = HashMCPToken(rawToken)
	prefix = rawToken[:12] + "..."
	return rawToken, tokenHash, prefix, nil
}

// UpsertProjectCustomDoc inserts or updates a static custom knowledge document for a project.
func (db *DB) UpsertProjectCustomDoc(d *ProjectCustomDoc) error {
	if d == nil {
		return fmt.Errorf("doc is nil")
	}
	normPath, err := NormalizeProjectDocPath(d.DocPath)
	if err != nil {
		return err
	}
	d.DocPath = normPath
	if d.ReviewCycleDays <= 0 {
		d.ReviewCycleDays = 90
	}
	res, err := db.conn.Exec(`INSERT INTO project_custom_docs
		(project_id, doc_path, title, content, owner, review_cycle_days, updated_by, reviewed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON DUPLICATE KEY UPDATE
			title = VALUES(title),
			content = VALUES(content),
			owner = VALUES(owner),
			review_cycle_days = VALUES(review_cycle_days),
			updated_by = VALUES(updated_by)`,
		d.ProjectID, d.DocPath, d.Title, d.Content, d.Owner, d.ReviewCycleDays, d.UpdatedBy)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil && id > 0 {
		d.ID = id
	}
	return nil
}

// ListProjectCustomDocs lists all custom static knowledge docs for a project.
func (db *DB) ListProjectCustomDocs(projectID string) ([]ProjectCustomDoc, error) {
	rows, err := db.conn.Query(`SELECT id, project_id, doc_path, COALESCE(title,''), content,
		COALESCE(owner,''), COALESCE(DATE_FORMAT(reviewed_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(review_cycle_days, 90), COALESCE(updated_by,''),
		COALESCE(DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s'),''), COALESCE(DATE_FORMAT(updated_at, '%Y-%m-%d %H:%i:%s'),'')
		FROM project_custom_docs WHERE project_id = ? ORDER BY doc_path ASC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var docs []ProjectCustomDoc
	for rows.Next() {
		var d ProjectCustomDoc
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.DocPath, &d.Title, &d.Content,
			&d.Owner, &d.ReviewedAt, &d.ReviewCycleDays, &d.UpdatedBy,
			&d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}

// DeleteProjectCustomDoc deletes a project custom doc by ID.
func (db *DB) DeleteProjectCustomDoc(projectID string, docID int64) error {
	_, err := db.conn.Exec(`DELETE FROM project_custom_docs WHERE id = ? AND project_id = ?`, docID, projectID)
	return err
}

// MarkProjectDocReviewed updates reviewed_at timestamp for a project custom doc.
func (db *DB) MarkProjectDocReviewed(projectID string, docID int64) error {
	_, err := db.conn.Exec(`UPDATE project_custom_docs SET reviewed_at = CURRENT_TIMESTAMP WHERE id = ? AND project_id = ?`, docID, projectID)
	return err
}

// CreateMCPToken inserts a new MCP token record.
func (db *DB) CreateMCPToken(t *MCPToken) error {
	if t == nil {
		return fmt.Errorf("token is nil")
	}
	res, err := db.conn.Exec(`INSERT INTO mcp_tokens (token_hash, token_prefix, name, user_id, role, authorized_domains, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.TokenHash, t.TokenPrefix, t.Name, t.UserID, t.Role, t.AuthorizedDomains, nullIfEmpty(t.ExpiresAt))
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil && id > 0 {
		t.ID = id
	}
	return nil
}

// ListMCPTokens returns active/revoked MCP tokens (without hashes).
func (db *DB) ListMCPTokens(userID string) ([]MCPToken, error) {
	query := `SELECT id, token_prefix, name, user_id, role, authorized_domains,
		COALESCE(DATE_FORMAT(revoked_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(DATE_FORMAT(expires_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s'),'')
		FROM mcp_tokens`
	var args []any
	if strings.TrimSpace(userID) != "" {
		query += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	query += ` ORDER BY id DESC`
	rows, err := db.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tokens []MCPToken
	for rows.Next() {
		var t MCPToken
		if err := rows.Scan(&t.ID, &t.TokenPrefix, &t.Name, &t.UserID, &t.Role, &t.AuthorizedDomains,
			&t.RevokedAt, &t.ExpiresAt, &t.CreatedAt); err != nil {
			return nil, err
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// RevokeMCPToken marks an MCP token as revoked.
func (db *DB) RevokeMCPToken(id int64) error {
	_, err := db.conn.Exec(`UPDATE mcp_tokens SET revoked_at = CURRENT_TIMESTAMP WHERE id = ?`, id)
	return err
}

// LookupMCPTokenByHash returns an active (non-revoked, non-expired) MCPToken matching the SHA-256 hash.
func (db *DB) LookupMCPTokenByHash(tokenHash string) (*MCPToken, error) {
	var t MCPToken
	err := db.conn.QueryRow(`SELECT id, token_hash, token_prefix, name, user_id, role, authorized_domains,
		COALESCE(DATE_FORMAT(revoked_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(DATE_FORMAT(expires_at, '%Y-%m-%d %H:%i:%s'),''),
		COALESCE(DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s'),'')
		FROM mcp_tokens
		WHERE token_hash = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > NOW())
		LIMIT 1`, tokenHash).
		Scan(&t.ID, &t.TokenHash, &t.TokenPrefix, &t.Name, &t.UserID, &t.Role, &t.AuthorizedDomains,
			&t.RevokedAt, &t.ExpiresAt, &t.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// UpdateProjectDigestHash persists the latest computed workspace digest hash and clears digest_dirty.
func (db *DB) UpdateProjectDigestHash(projectID, digestHash string) error {
	_, err := db.conn.Exec(`UPDATE projects SET last_digest_hash = ?, digest_dirty = 0, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		digestHash, projectID)
	return err
}

// MarkProjectsDigestDirtyByRepo marks all projects containing repoID as needing digest re-aggregation check.
func (db *DB) MarkProjectsDigestDirtyByRepo(repoID string) error {
	_, err := db.conn.Exec(`UPDATE projects SET digest_dirty = 1 WHERE id IN (SELECT project_id FROM project_repos WHERE repo_id = ?)`, repoID)
	return err
}

// ListDirtyProjects returns all projects flagged with digest_dirty = 1.
func (db *DB) ListDirtyProjects() ([]Project, error) {
	rows, err := db.conn.Query(`SELECT ` + projectSelectColumns + ` FROM projects WHERE digest_dirty = 1 ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var projects []Project
	for rows.Next() {
		p, err := scanProjectRow(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, p)
	}
	return projects, rows.Err()
}

// UpdateRepoKnowledgeGit updates a repository's external knowledge Git URL and branch.
func (db *DB) UpdateRepoKnowledgeGit(repoID, gitURL, branch string) error {
	b := strings.TrimSpace(branch)
	if b == "" {
		b = "main"
	}
	_, err := db.conn.Exec(`UPDATE repos SET knowledge_git_url = ?, knowledge_branch = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		strings.TrimSpace(gitURL), b, repoID)
	return err
}

