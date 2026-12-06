package knowledge

import (
	"encoding/json"
	"path"
	"strings"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

// DynamicUpdateSignal carries metadata about a repository's dynamic wiki/code update
// used to evaluate drift rules against static knowledge documents.
type DynamicUpdateSignal struct {
	RepoID             string
	ProjectIDs         []string
	CommitSHA          string
	ChangedFiles       []string
	UpdatedDynamicDocs []string
	PagesUpdated       int
	DiffExcerpt        string
}

// MatchGlobPath matches filePath against pattern supporting '**', '*', and '?' wildcards.
func MatchGlobPath(pattern, filePath string) bool {
	p := strings.TrimSpace(strings.ReplaceAll(pattern, "\\", "/"))
	f := strings.TrimSpace(strings.ReplaceAll(filePath, "\\", "/"))
	if p == "" || f == "" {
		return false
	}
	if strings.HasSuffix(p, "/") {
		p += "**"
	}
	p = strings.Trim(path.Clean(p), "/")
	f = strings.Trim(path.Clean(f), "/")
	if p == "." || f == "." {
		return p == f
	}

	pSegs := strings.Split(p, "/")
	fSegs := strings.Split(f, "/")

	memo := make([][]int8, len(pSegs)+1)
	for i := range memo {
		memo[i] = make([]int8, len(fSegs)+1)
	}

	var match func(pi, fi int) bool
	match = func(pi, fi int) bool {
		if memo[pi][fi] != 0 {
			return memo[pi][fi] == 1
		}
		var res bool
		if pi == len(pSegs) {
			res = fi == len(fSegs)
		} else if pSegs[pi] == "**" {
			res = match(pi+1, fi) || (fi < len(fSegs) && match(pi, fi+1))
		} else if fi < len(fSegs) && matchSingleSegment(pSegs[pi], fSegs[fi]) {
			res = match(pi+1, fi+1)
		}
		if res {
			memo[pi][fi] = 1
		} else {
			memo[pi][fi] = -1
		}
		return res
	}
	return match(0, 0)
}

func matchSingleSegment(pattern, name string) bool {
	matched, err := path.Match(pattern, name)
	if err != nil {
		return false
	}
	return matched
}

// ShouldTriggerDrift evaluates whether a static knowledge doc's watch rules
// match the incoming DynamicUpdateSignal.
func ShouldTriggerDrift(doc db.StaticKnowledgeDoc, sig DynamicUpdateSignal) bool {
	mode := strings.ToLower(strings.TrimSpace(doc.WatchMode))
	if mode == "" {
		mode = "auto"
	}
	if mode == "off" {
		return false
	}

	if watchRepos := parseJSONStringList(doc.WatchReposJSON); len(watchRepos) > 0 && strings.TrimSpace(sig.RepoID) != "" {
		found := false
		for _, r := range watchRepos {
			if strings.TrimSpace(r) == strings.TrimSpace(sig.RepoID) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}

	watchPaths := parseJSONStringList(doc.WatchPathsJSON)
	watchDynamicDocs, watchDynamicBool := parseWatchDynamicDocs(doc.WatchDynamicDocsJSON)
	hasDeclaredWatch := len(watchPaths) > 0 || len(watchDynamicDocs) > 0 || watchDynamicBool

	matchesDeclared := func() bool {
		for _, wp := range watchPaths {
			for _, cf := range sig.ChangedFiles {
				if MatchGlobPath(wp, cf) {
					return true
				}
			}
		}
		if watchDynamicBool && (len(sig.UpdatedDynamicDocs) > 0 || sig.PagesUpdated > 0) {
			return true
		}
		for _, wd := range watchDynamicDocs {
			for _, ud := range sig.UpdatedDynamicDocs {
				if MatchGlobPath(wd, ud) {
					return true
				}
			}
		}
		return false
	}

	switch mode {
	case "strict":
		return matchesDeclared()
	case "auto":
		if hasDeclaredWatch {
			return matchesDeclared()
		}
		return sig.PagesUpdated > 0
	default:
		return false
	}
}

// IsDocCycleExpired reports whether doc has exceeded its review_cycle_days relative to now.
func IsDocCycleExpired(doc db.StaticKnowledgeDoc, now time.Time) bool {
	if doc.ReviewCycleDays <= 0 {
		return false
	}
	raw := strings.TrimSpace(doc.LastReviewedAt)
	if raw == "" {
		return false
	}
	layouts := []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"}
	var parsed time.Time
	var err error
	for _, layout := range layouts {
		parsed, err = time.Parse(layout, raw)
		if err == nil {
			break
		}
	}
	if err != nil {
		return false
	}
	cycle := time.Duration(doc.ReviewCycleDays) * 24 * time.Hour
	return now.Sub(parsed) > cycle
}

// DriftTriggerEngine evaluates dynamic update signals and review-cycle freshness
// against indexed static knowledge documents.
type DriftTriggerEngine struct {
	db *db.DB
}

// NewDriftTriggerEngine constructs a DriftTriggerEngine backed by database.
func NewDriftTriggerEngine(database *db.DB) *DriftTriggerEngine {
	return &DriftTriggerEngine{db: database}
}

// EvaluateDynamicUpdate checks repo and project static knowledge docs for drift
// against sig, upserting/merging review tasks and marking matched docs needs_review.
func (e *DriftTriggerEngine) EvaluateDynamicUpdate(sig DynamicUpdateSignal) (int, error) {
	if e == nil || e.db == nil {
		return 0, nil
	}

	seen := make(map[string]bool)
	var candidates []db.StaticKnowledgeDoc

	if repoID := strings.TrimSpace(sig.RepoID); repoID != "" {
		docs, err := e.db.ListStaticKnowledgeDocs("repo", repoID, "")
		if err != nil {
			return 0, err
		}
		for _, d := range docs {
			if !seen[d.ID] {
				seen[d.ID] = true
				candidates = append(candidates, d)
			}
		}
	}

	for _, pid := range sig.ProjectIDs {
		trimmed := strings.TrimSpace(pid)
		if trimmed == "" {
			continue
		}
		docs, err := e.db.ListStaticKnowledgeDocs("project", trimmed, "")
		if err != nil {
			return 0, err
		}
		for _, d := range docs {
			if !seen[d.ID] {
				seen[d.ID] = true
				candidates = append(candidates, d)
			}
		}
	}

	changedFilesJSON := "[]"
	if len(sig.ChangedFiles) > 0 {
		if raw, err := json.Marshal(sig.ChangedFiles); err == nil {
			changedFilesJSON = string(raw)
		}
	}
	diffExcerpt := db.TruncateDiffExcerpt(sig.DiffExcerpt, db.MaxDiffExcerptBytes)

	triggered := 0
	for _, doc := range candidates {
		if doc.Status != "approved" && doc.Status != "needs_review" {
			continue
		}
		if !ShouldTriggerDrift(doc, sig) {
			continue
		}
		task := &db.StaticReviewTask{
			DocID:              doc.ID,
			TriggerType:        "dynamic_update",
			TriggerRepoID:      sig.RepoID,
			TriggerCommit:      sig.CommitSHA,
			ChangedFilesJSON:   changedFilesJSON,
			DynamicDiffExcerpt: diffExcerpt,
			State:              "open",
		}
		if _, err := e.db.UpsertOrMergeReviewTask(task); err != nil {
			return triggered, err
		}
		if doc.Status != "needs_review" {
			if err := e.db.UpdateStaticKnowledgeDocStatus(doc.ID, "needs_review", ""); err != nil {
				return triggered, err
			}
		}
		triggered++
	}
	return triggered, nil
}

// RunCycleFreshnessSweep scans approved static knowledge docs and marks expired ones
// as stale while opening a cycle_expired review task.
func (e *DriftTriggerEngine) RunCycleFreshnessSweep(now time.Time) (int, error) {
	if e == nil || e.db == nil {
		return 0, nil
	}
	docs, err := e.db.ListStaticKnowledgeDocs("", "", "approved")
	if err != nil {
		return 0, err
	}

	expired := 0
	for _, doc := range docs {
		if !IsDocCycleExpired(doc, now) {
			continue
		}
		task := &db.StaticReviewTask{
			DocID:       doc.ID,
			TriggerType: "cycle_expired",
			State:       "open",
		}
		if _, err := e.db.UpsertOrMergeReviewTask(task); err != nil {
			return expired, err
		}
		if err := e.db.UpdateStaticKnowledgeDocStatus(doc.ID, "stale", ""); err != nil {
			return expired, err
		}
		expired++
	}
	return expired, nil
}

func parseJSONStringList(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil
	}
	return out
}

func parseWatchDynamicDocs(raw string) ([]string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || strings.EqualFold(trimmed, "false") {
		return nil, false
	}
	if strings.EqualFold(trimmed, "true") {
		return nil, true
	}
	return parseJSONStringList(trimmed), false
}
