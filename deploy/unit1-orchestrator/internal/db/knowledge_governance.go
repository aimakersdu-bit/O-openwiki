package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxDiffExcerptBytes bounds stored dynamic diff excerpts in static_review_tasks.
const MaxDiffExcerptBytes = 16 * 1024

// KnowledgeReposConfig holds global Git repository configuration for dual-state knowledge governance.
type KnowledgeReposConfig struct {
	StaticGitURL      string `json:"static_git_url"`
	StaticBranch      string `json:"static_branch"`
	SyncIntervalMin   int    `json:"sync_interval_min"`
	WebhookSecret     string `json:"webhook_secret"`
	DynamicEnabled    bool   `json:"dynamic_enabled"`
	DynamicGitURL     string `json:"dynamic_git_url"`
	DynamicBranch     string `json:"dynamic_branch"`
	LastStaticSyncAt  string `json:"last_static_sync_at"`
	LastStaticHeadSHA string `json:"last_static_head_sha"`
}

// StaticKnowledgeDoc represents an indexed static knowledge document from the external Git repo.
type StaticKnowledgeDoc struct {
	ID                   string `json:"id"`
	ScopeType            string `json:"scope_type"`
	ScopeID              string `json:"scope_id"`
	RelPath              string `json:"rel_path"`
	Title                string `json:"title"`
	Owner                string `json:"owner"`
	Status               string `json:"status"`
	ReviewCycleDays      int    `json:"review_cycle_days"`
	LastReviewedAt       string `json:"last_reviewed_at"`
	WatchMode            string `json:"watch_mode"`
	WatchReposJSON       string `json:"watch_repos_json"`
	WatchPathsJSON       string `json:"watch_paths_json"`
	WatchDynamicDocsJSON string `json:"watch_dynamic_docs_json"`
	GitCommitSHA         string `json:"git_commit_sha"`
	UpdatedAt            string `json:"updated_at"`
}

// StaticReviewTask represents a review task triggered by code/dynamic-wiki changes or review cycle expiry.
type StaticReviewTask struct {
	ID                 int64  `json:"id"`
	DocID              string `json:"doc_id"`
	TriggerType        string `json:"trigger_type"`
	TriggerRepoID      string `json:"trigger_repo_id"`
	TriggerCommit      string `json:"trigger_commit"`
	ChangedFilesJSON   string `json:"changed_files_json"`
	DynamicDiffExcerpt string `json:"dynamic_diff_excerpt"`
	State              string `json:"state"`
	ResolvedBy         string `json:"resolved_by"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
	ResolvedAt         string `json:"resolved_at"`
}

// StaticChangeRequest represents a human-submitted change request targeting the static knowledge repo.
type StaticChangeRequest struct {
	ID                 int64  `json:"id"`
	ScopeType          string `json:"scope_type"`
	ScopeID            string `json:"scope_id"`
	Title              string `json:"title"`
	Submitter          string `json:"submitter"`
	FilesJSON          string `json:"files_json"`
	CommitMessage      string `json:"commit_message"`
	Status             string `json:"status"`
	Reviewer           string `json:"reviewer"`
	ReviewComment      string `json:"review_comment"`
	PublishedCommitSHA string `json:"published_commit_sha"`
	CreatedAt          string `json:"created_at"`
	ReviewedAt         string `json:"reviewed_at"`
}

// NormalizeKnowledgeReposConfig converts raw system_settings key/value pairs into a normalized KnowledgeReposConfig.
func NormalizeKnowledgeReposConfig(kv map[string]string) KnowledgeReposConfig {
	get := func(k string) string {
		if kv == nil {
			return ""
		}
		return strings.TrimSpace(kv[k])
	}

	staticBranch := get("static_knowledge_git_branch")
	if staticBranch == "" {
		staticBranch = "main"
	}
	dynamicBranch := get("dynamic_knowledge_git_branch")
	if dynamicBranch == "" {
		dynamicBranch = "main"
	}

	interval := 10
	if raw := get("static_knowledge_sync_interval_min"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			interval = parsed
		}
	}

	rawEnabled := get("dynamic_knowledge_git_enabled")
	dynamicEnabled := strings.EqualFold(rawEnabled, "true") || rawEnabled == "1"

	return KnowledgeReposConfig{
		StaticGitURL:      get("static_knowledge_git_url"),
		StaticBranch:      staticBranch,
		SyncIntervalMin:   interval,
		WebhookSecret:     get("static_knowledge_webhook_secret"),
		DynamicEnabled:    dynamicEnabled,
		DynamicGitURL:     get("dynamic_knowledge_git_url"),
		DynamicBranch:     dynamicBranch,
		LastStaticSyncAt:  get("static_knowledge_last_sync_at"),
		LastStaticHeadSHA: get("static_knowledge_last_head_sha"),
	}
}

// TruncateDiffExcerpt truncates a diff string to at most maxBytes without splitting multi-byte UTF-8 runes.
func TruncateDiffExcerpt(diff string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = MaxDiffExcerptBytes
	}
	if len(diff) <= maxBytes {
		return diff
	}

	const suffix = "\n... (truncated)"
	limit := maxBytes
	appendSuffix := false
	if maxBytes > len(suffix) {
		limit = maxBytes - len(suffix)
		appendSuffix = true
	}

	for limit > 0 && !utf8.RuneStart(diff[limit]) {
		limit--
	}
	if appendSuffix {
		return diff[:limit] + suffix
	}
	return diff[:limit]
}

// GetKnowledgeReposConfig loads and normalizes knowledge repo settings from system_settings.
func (db *DB) GetKnowledgeReposConfig() (*KnowledgeReposConfig, error) {
	kv, err := db.GetAllSettings()
	if err != nil {
		return nil, err
	}
	cfg := NormalizeKnowledgeReposConfig(kv)
	return &cfg, nil
}

// SaveKnowledgeReposConfig persists knowledge repo settings into system_settings.
func (db *DB) SaveKnowledgeReposConfig(cfg KnowledgeReposConfig) error {
	staticBranch := strings.TrimSpace(cfg.StaticBranch)
	if staticBranch == "" {
		staticBranch = "main"
	}
	dynamicBranch := strings.TrimSpace(cfg.DynamicBranch)
	if dynamicBranch == "" {
		dynamicBranch = "main"
	}
	interval := cfg.SyncIntervalMin
	if interval <= 0 {
		interval = 10
	}

	pairs := map[string]string{
		"static_knowledge_git_url":           strings.TrimSpace(cfg.StaticGitURL),
		"static_knowledge_git_branch":        staticBranch,
		"static_knowledge_sync_interval_min": strconv.Itoa(interval),
		"static_knowledge_webhook_secret":    strings.TrimSpace(cfg.WebhookSecret),
		"dynamic_knowledge_git_enabled":      strconv.FormatBool(cfg.DynamicEnabled),
		"dynamic_knowledge_git_url":          strings.TrimSpace(cfg.DynamicGitURL),
		"dynamic_knowledge_git_branch":       dynamicBranch,
	}
	for k, v := range pairs {
		if err := db.SetSetting(k, v); err != nil {
			return err
		}
	}
	return nil
}

// UpdateStaticKnowledgeSyncStatus records the latest static knowledge Git sync timestamp and HEAD SHA.
func (db *DB) UpdateStaticKnowledgeSyncStatus(headSHA string) error {
	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	if err := db.SetSetting("static_knowledge_last_sync_at", nowStr); err != nil {
		return err
	}
	return db.SetSetting("static_knowledge_last_head_sha", strings.TrimSpace(headSHA))
}

const staticDocSelectCols = `id, scope_type, scope_id, rel_path, title, owner, status, review_cycle_days,
	COALESCE(DATE_FORMAT(last_reviewed_at, '%Y-%m-%d %H:%i:%s'), ''),
	watch_mode, COALESCE(watch_repos_json, ''), COALESCE(watch_paths_json, ''),
	COALESCE(watch_dynamic_docs_json, ''), git_commit_sha,
	COALESCE(DATE_FORMAT(updated_at, '%Y-%m-%d %H:%i:%s'), '')`

func scanStaticKnowledgeDoc(scanner interface{ Scan(...any) error }) (StaticKnowledgeDoc, error) {
	var d StaticKnowledgeDoc
	err := scanner.Scan(
		&d.ID, &d.ScopeType, &d.ScopeID, &d.RelPath, &d.Title, &d.Owner, &d.Status, &d.ReviewCycleDays,
		&d.LastReviewedAt, &d.WatchMode, &d.WatchReposJSON, &d.WatchPathsJSON,
		&d.WatchDynamicDocsJSON, &d.GitCommitSHA, &d.UpdatedAt,
	)
	return d, err
}

// UpsertStaticKnowledgeDoc inserts or updates a static knowledge document metadata record.
func (db *DB) UpsertStaticKnowledgeDoc(d *StaticKnowledgeDoc) error {
	if d == nil {
		return fmt.Errorf("static knowledge doc is nil")
	}
	if strings.TrimSpace(d.ID) == "" {
		return fmt.Errorf("static knowledge doc id is required")
	}
	if strings.TrimSpace(d.Status) == "" {
		d.Status = "active"
	}
	if d.ReviewCycleDays <= 0 {
		d.ReviewCycleDays = 90
	}
	if strings.TrimSpace(d.WatchMode) == "" {
		d.WatchMode = "none"
	}

	_, err := db.conn.Exec(`INSERT INTO static_knowledge_docs
		(id, scope_type, scope_id, rel_path, title, owner, status, review_cycle_days,
		 last_reviewed_at, watch_mode, watch_repos_json, watch_paths_json, watch_dynamic_docs_json, git_commit_sha, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON DUPLICATE KEY UPDATE
			scope_type = VALUES(scope_type),
			scope_id = VALUES(scope_id),
			rel_path = VALUES(rel_path),
			title = VALUES(title),
			owner = VALUES(owner),
			status = VALUES(status),
			review_cycle_days = VALUES(review_cycle_days),
			last_reviewed_at = VALUES(last_reviewed_at),
			watch_mode = VALUES(watch_mode),
			watch_repos_json = VALUES(watch_repos_json),
			watch_paths_json = VALUES(watch_paths_json),
			watch_dynamic_docs_json = VALUES(watch_dynamic_docs_json),
			git_commit_sha = VALUES(git_commit_sha),
			updated_at = CURRENT_TIMESTAMP`,
		d.ID, d.ScopeType, d.ScopeID, d.RelPath, d.Title, d.Owner, d.Status, d.ReviewCycleDays,
		nullIfEmpty(d.LastReviewedAt), d.WatchMode, d.WatchReposJSON, d.WatchPathsJSON,
		d.WatchDynamicDocsJSON, d.GitCommitSHA)
	return err
}

// ListStaticKnowledgeDocs returns static knowledge docs filtered by optional scopeType, scopeID, and status.
func (db *DB) ListStaticKnowledgeDocs(scopeType, scopeID, status string) ([]StaticKnowledgeDoc, error) {
	query := `SELECT ` + staticDocSelectCols + ` FROM static_knowledge_docs`
	where, args := buildWhereFilters([]string{"scope_type = ?", "scope_id = ?", "status = ?"}, scopeType, scopeID, status)
	query += where + ` ORDER BY scope_type ASC, scope_id ASC, rel_path ASC`

	rows, err := db.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var docs []StaticKnowledgeDoc
	for rows.Next() {
		d, err := scanStaticKnowledgeDoc(rows)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}

// GetStaticKnowledgeDoc returns a single static knowledge doc by ID, or nil if not found.
func (db *DB) GetStaticKnowledgeDoc(id string) (*StaticKnowledgeDoc, error) {
	row := db.conn.QueryRow(`SELECT `+staticDocSelectCols+` FROM static_knowledge_docs WHERE id = ?`, id)
	d, err := scanStaticKnowledgeDoc(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// UpdateStaticKnowledgeDocStatus updates status (and optionally last_reviewed_at) for a static knowledge doc.
func (db *DB) UpdateStaticKnowledgeDocStatus(id, status, lastReviewedAt string) error {
	if strings.TrimSpace(lastReviewedAt) != "" {
		_, err := db.conn.Exec(`UPDATE static_knowledge_docs SET status = ?, last_reviewed_at = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
			status, strings.TrimSpace(lastReviewedAt), id)
		return err
	}
	_, err := db.conn.Exec(`UPDATE static_knowledge_docs SET status = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		status, id)
	return err
}

// DeleteStaticDocsNotInSet removes docs whose IDs are absent from validIDs and dismisses their open review tasks.
func (db *DB) DeleteStaticDocsNotInSet(validIDs map[string]bool) (int, error) {
	rows, err := db.conn.Query(`SELECT id FROM static_knowledge_docs`)
	if err != nil {
		return 0, err
	}
	var staleIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		if !validIDs[id] {
			staleIDs = append(staleIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	if len(staleIDs) == 0 {
		return 0, nil
	}

	placeholders := strings.Repeat("?,", len(staleIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(staleIDs))
	for i, id := range staleIDs {
		args[i] = id
	}

	tx, err := db.conn.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE static_review_tasks SET state = 'dismissed', updated_at = CURRENT_TIMESTAMP, resolved_at = CURRENT_TIMESTAMP WHERE state = 'open' AND doc_id IN (`+placeholders+`)`, args...); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM static_knowledge_docs WHERE id IN (`+placeholders+`)`, args...)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	return int(affected), nil
}

const reviewTaskSelectCols = `t.id, t.doc_id, t.trigger_type, t.trigger_repo_id, t.trigger_commit,
	COALESCE(t.changed_files_json, ''), COALESCE(t.dynamic_diff_excerpt, ''), t.state, t.resolved_by,
	COALESCE(DATE_FORMAT(t.created_at, '%Y-%m-%d %H:%i:%s'), ''),
	COALESCE(DATE_FORMAT(t.updated_at, '%Y-%m-%d %H:%i:%s'), ''),
	COALESCE(DATE_FORMAT(t.resolved_at, '%Y-%m-%d %H:%i:%s'), '')`

func scanStaticReviewTask(scanner interface{ Scan(...any) error }) (StaticReviewTask, error) {
	var t StaticReviewTask
	err := scanner.Scan(
		&t.ID, &t.DocID, &t.TriggerType, &t.TriggerRepoID, &t.TriggerCommit,
		&t.ChangedFilesJSON, &t.DynamicDiffExcerpt, &t.State, &t.ResolvedBy,
		&t.CreatedAt, &t.UpdatedAt, &t.ResolvedAt,
	)
	return t, err
}

// UpsertOrMergeReviewTask creates a new review task or merges into an existing open task for the same doc_id and trigger_type.
func (db *DB) UpsertOrMergeReviewTask(task *StaticReviewTask) (int64, error) {
	if task == nil {
		return 0, fmt.Errorf("review task is nil")
	}
	if strings.TrimSpace(task.DocID) == "" || strings.TrimSpace(task.TriggerType) == "" {
		return 0, fmt.Errorf("doc_id and trigger_type are required")
	}
	if strings.TrimSpace(task.State) == "" {
		task.State = "open"
	}
	task.DynamicDiffExcerpt = TruncateDiffExcerpt(task.DynamicDiffExcerpt, MaxDiffExcerptBytes)

	var existingID int64
	var existingFiles, existingDiff string
	err := db.conn.QueryRow(`SELECT id, COALESCE(changed_files_json, ''), COALESCE(dynamic_diff_excerpt, '')
		FROM static_review_tasks
		WHERE doc_id = ? AND trigger_type = ? AND state = 'open'
		ORDER BY id DESC LIMIT 1`, task.DocID, task.TriggerType).
		Scan(&existingID, &existingFiles, &existingDiff)
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}

	if err == nil && existingID > 0 {
		mergedFiles := mergeJSONStringLists(existingFiles, task.ChangedFilesJSON)
		mergedDiff := existingDiff
		if strings.TrimSpace(task.DynamicDiffExcerpt) != "" {
			if strings.TrimSpace(mergedDiff) != "" {
				mergedDiff = TruncateDiffExcerpt(mergedDiff+"\n---\n"+task.DynamicDiffExcerpt, MaxDiffExcerptBytes)
			} else {
				mergedDiff = task.DynamicDiffExcerpt
			}
		}
		_, err = db.conn.Exec(`UPDATE static_review_tasks
			SET trigger_repo_id = ?, trigger_commit = ?, changed_files_json = ?, dynamic_diff_excerpt = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ?`,
			task.TriggerRepoID, task.TriggerCommit, mergedFiles, mergedDiff, existingID)
		if err != nil {
			return 0, err
		}
		task.ID = existingID
		return existingID, nil
	}

	res, err := db.conn.Exec(`INSERT INTO static_review_tasks
		(doc_id, trigger_type, trigger_repo_id, trigger_commit, changed_files_json, dynamic_diff_excerpt, state, resolved_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		task.DocID, task.TriggerType, task.TriggerRepoID, task.TriggerCommit,
		task.ChangedFilesJSON, task.DynamicDiffExcerpt, task.State, task.ResolvedBy)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	task.ID = id
	return id, nil
}

// ListStaticReviewTasks lists review tasks filtered by optional state, doc scopeType, and doc scopeID.
func (db *DB) ListStaticReviewTasks(state, scopeType, scopeID string) ([]StaticReviewTask, error) {
	query := `SELECT ` + reviewTaskSelectCols + ` FROM static_review_tasks t
		LEFT JOIN static_knowledge_docs d ON t.doc_id = d.id`
	where, args := buildWhereFilters([]string{"t.state = ?", "d.scope_type = ?", "d.scope_id = ?"}, state, scopeType, scopeID)
	query += where + ` ORDER BY t.id DESC`

	rows, err := db.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tasks []StaticReviewTask
	for rows.Next() {
		t, err := scanStaticReviewTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// GetStaticReviewTask returns a single review task by ID, or nil if not found.
func (db *DB) GetStaticReviewTask(id int64) (*StaticReviewTask, error) {
	row := db.conn.QueryRow(`SELECT `+reviewTaskSelectCols+` FROM static_review_tasks t WHERE t.id = ?`, id)
	t, err := scanStaticReviewTask(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ResolveStaticReviewTask updates a review task's state and resolved metadata.
func (db *DB) ResolveStaticReviewTask(id int64, state, resolvedBy string) error {
	if strings.TrimSpace(state) == "" {
		state = "resolved"
	}
	_, err := db.conn.Exec(`UPDATE static_review_tasks
		SET state = ?, resolved_by = ?, updated_at = CURRENT_TIMESTAMP, resolved_at = CURRENT_TIMESTAMP
		WHERE id = ?`, state, strings.TrimSpace(resolvedBy), id)
	return err
}

const changeReqSelectCols = `id, scope_type, scope_id, title, submitter, files_json, commit_message,
	status, reviewer, COALESCE(review_comment, ''), published_commit_sha,
	COALESCE(DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s'), ''),
	COALESCE(DATE_FORMAT(reviewed_at, '%Y-%m-%d %H:%i:%s'), '')`

func scanStaticChangeRequest(scanner interface{ Scan(...any) error }) (StaticChangeRequest, error) {
	var r StaticChangeRequest
	err := scanner.Scan(
		&r.ID, &r.ScopeType, &r.ScopeID, &r.Title, &r.Submitter, &r.FilesJSON, &r.CommitMessage,
		&r.Status, &r.Reviewer, &r.ReviewComment, &r.PublishedCommitSHA,
		&r.CreatedAt, &r.ReviewedAt,
	)
	return r, err
}

// CreateStaticChangeRequest inserts a new static knowledge change request.
func (db *DB) CreateStaticChangeRequest(req *StaticChangeRequest) (int64, error) {
	if req == nil {
		return 0, fmt.Errorf("change request is nil")
	}
	if strings.TrimSpace(req.Status) == "" {
		req.Status = "pending"
	}
	if strings.TrimSpace(req.FilesJSON) == "" {
		req.FilesJSON = "[]"
	}
	res, err := db.conn.Exec(`INSERT INTO static_change_requests
		(scope_type, scope_id, title, submitter, files_json, commit_message, status, reviewer, review_comment, published_commit_sha)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		req.ScopeType, req.ScopeID, req.Title, req.Submitter, req.FilesJSON, req.CommitMessage,
		req.Status, req.Reviewer, req.ReviewComment, req.PublishedCommitSHA)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	req.ID = id
	return id, nil
}

// ListStaticChangeRequests lists static change requests filtered by optional status, scopeType, and scopeID.
func (db *DB) ListStaticChangeRequests(status, scopeType, scopeID string) ([]StaticChangeRequest, error) {
	query := `SELECT ` + changeReqSelectCols + ` FROM static_change_requests`
	where, args := buildWhereFilters([]string{"status = ?", "scope_type = ?", "scope_id = ?"}, status, scopeType, scopeID)
	query += where + ` ORDER BY id DESC`

	rows, err := db.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var reqs []StaticChangeRequest
	for rows.Next() {
		r, err := scanStaticChangeRequest(rows)
		if err != nil {
			return nil, err
		}
		reqs = append(reqs, r)
	}
	return reqs, rows.Err()
}

// GetStaticChangeRequest returns a single static change request by ID, or nil if not found.
func (db *DB) GetStaticChangeRequest(id int64) (*StaticChangeRequest, error) {
	row := db.conn.QueryRow(`SELECT `+changeReqSelectCols+` FROM static_change_requests WHERE id = ?`, id)
	r, err := scanStaticChangeRequest(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// UpdateStaticChangeRequestStatus updates review status, reviewer, comment, and published commit SHA for a change request.
func (db *DB) UpdateStaticChangeRequestStatus(id int64, status, reviewer, comment, commitSHA string) error {
	_, err := db.conn.Exec(`UPDATE static_change_requests
		SET status = ?, reviewer = ?, review_comment = ?, published_commit_sha = ?, reviewed_at = CURRENT_TIMESTAMP
		WHERE id = ?`,
		strings.TrimSpace(status), strings.TrimSpace(reviewer), comment, strings.TrimSpace(commitSHA), id)
	return err
}

func buildWhereFilters(clauses []string, values ...string) (string, []any) {
	var parts []string
	var args []any
	for i, val := range values {
		if i >= len(clauses) {
			break
		}
		if trimmed := strings.TrimSpace(val); trimmed != "" {
			parts = append(parts, clauses[i])
			args = append(args, trimmed)
		}
	}
	if len(parts) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(parts, " AND "), args
}

func mergeJSONStringLists(existingRaw, incomingRaw string) string {
	var existing, incoming []string
	errA := json.Unmarshal([]byte(existingRaw), &existing)
	errB := json.Unmarshal([]byte(incomingRaw), &incoming)
	if errA != nil || errB != nil {
		if strings.TrimSpace(incomingRaw) != "" {
			return incomingRaw
		}
		return existingRaw
	}
	seen := make(map[string]bool, len(existing)+len(incoming))
	var merged []string
	for _, item := range append(existing, incoming...) {
		if !seen[item] {
			seen[item] = true
			merged = append(merged, item)
		}
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return incomingRaw
	}
	return string(b)
}
