package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
	"github.com/openwiki/orchestrator/internal/project"
)

// GlobalSearchHit represents one federated search result returned by GET /api/search.
type GlobalSearchHit struct {
	TargetType    string `json:"target_type"`
	TargetID      string `json:"target_id"`
	TargetName    string `json:"target_name"`
	Ref           string `json:"ref"`
	Snippet       string `json:"snippet"`
	WikiURL       string `json:"wiki_url"`
	KnowledgeTier string `json:"knowledge_tier,omitempty"`
}

type searchCacheEntry struct {
	expiresAt time.Time
	hits      []GlobalSearchHit
}

type searchResultCache struct {
	mu    sync.RWMutex
	ttl   time.Duration
	items map[string]searchCacheEntry
}

func newSearchCache(ttl time.Duration) *searchResultCache {
	return &searchResultCache{
		ttl:   ttl,
		items: make(map[string]searchCacheEntry),
	}
}

func (c *searchResultCache) get(key string) ([]GlobalSearchHit, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ent, ok := c.items[key]
	if !ok || time.Now().After(ent.expiresAt) {
		return nil, false
	}
	return ent.hits, true
}

func (c *searchResultCache) set(key string, hits []GlobalSearchHit) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) > 200 {
		c.items = make(map[string]searchCacheEntry)
	}
	c.items[key] = searchCacheEntry{
		expiresAt: time.Now().Add(c.ttl),
		hits:      hits,
	}
}

var globalSearchCache = newSearchCache(30 * time.Second)

func filterAuthorizedProjects(authCtx *AuthContext, projects []db.Project) []db.Project {
	out := make([]db.Project, 0, len(projects))
	for _, p := range projects {
		if authCtx.AuthorizeProjectRead(&p) {
			out = append(out, p)
		}
	}
	return out
}

func buildWikiDeepLink(targetType, targetID, ref string) string {
	pagePart := strings.SplitN(ref, "#", 2)[0]
	pagePart = strings.TrimPrefix(pagePart, "/")
	pagePart = strings.TrimPrefix(pagePart, "openwiki/")
	pagePart = strings.TrimSuffix(pagePart, ".md")
	base := "/wiki/" + strings.Trim(targetID, "/") + "/"
	if targetType == "project" {
		base = "/wiki/projects/" + url.PathEscape(targetID) + "/"
	}
	if pagePart == "" {
		return base + "?ui=v2"
	}
	return base + "?ui=v2#page=" + url.QueryEscape(pagePart)
}

func (s *Server) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []GlobalSearchHit{}})
		return
	}
	limit := 12
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 30 {
		limit = v
	}

	authCtx := GetAuthContext(r)
	cacheKey := authCtx.Role + "|" + strings.Join(authCtx.AuthorizedDomains, ",") + "|" + query + "|" + strconv.Itoa(limit)
	if cached, ok := globalSearchCache.get(cacheKey); ok {
		_ = json.NewEncoder(w).Encode(map[string]any{"results": cached, "cached": true})
		return
	}

	database := s.getDB()
	if database == nil {
		http.Error(w, `{"error":"database unavailable"}`, http.StatusServiceUnavailable)
		return
	}

	var targets []project.MultiSearchTarget
	projects, _ := database.ListProjects()
	for _, p := range filterAuthorizedProjects(authCtx, projects) {
		if _, err := os.Stat(filepath.Join(p.LocalPath, "openwiki", ".last-update.json")); err == nil {
			targets = append(targets, project.MultiSearchTarget{
				Type: "project",
				ID:   p.ID,
				Name: p.Name,
				Root: p.LocalPath,
			})
		}
	}
	repos, _ := database.ListRepos()
	for _, repo := range repos {
		if authCtx.Role == "group_leader" && repo.BusinessDomain != "" && !authCtx.IsDomainAuthorized(repo.BusinessDomain) {
			continue
		}
		if _, err := os.Stat(filepath.Join(repo.LocalPath, "openwiki", ".last-update.json")); err == nil {
			targets = append(targets, project.MultiSearchTarget{
				Type: "repo",
				ID:   repo.ID,
				Name: repo.Name,
				Root: repo.LocalPath,
			})
		}
		if len(targets) >= 40 {
			break
		}
	}

	var globalHits []GlobalSearchHit
	statusMap := buildSearchStaticDocStatusMap(database)
	if s.staticGitOps != nil {
		globalHits = searchGlobalStaticHits(s.staticGitOps.GlobalStaticDir(), query, limit, statusMap)
	}

	if len(targets) == 0 {
		if len(globalHits) > limit {
			globalHits = globalHits[:limit]
		}
		if globalHits == nil {
			globalHits = []GlobalSearchHit{}
		}
		globalSearchCache.set(cacheKey, globalHits)
		_ = json.NewEncoder(w).Encode(map[string]any{"results": globalHits})
		return
	}

	distDir := ""
	configDir := ""
	if s.config != nil {
		distDir = s.config.OpenwikiDistDir
		configDir = s.config.OpenwikiHomeDir
	}
	retriever := project.NewFederatedRetriever("", distDir, configDir)
	retriever.Timeout = 5 * time.Second

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	raw, err := retriever.SearchMulti(ctx, targets, query, limit)
	if err != nil {
		http.Error(w, `{"error":"search failed"}`, http.StatusInternalServerError)
		return
	}

	var parsed struct {
		Results []struct {
			TargetType string   `json:"target_type"`
			TargetID   string   `json:"target_id"`
			TargetName string   `json:"target_name"`
			Ref        []string `json:"ref"`
			Content    string   `json:"content"`
		} `json:"results"`
	}
	_ = json.Unmarshal(raw, &parsed)

	hits := make([]GlobalSearchHit, 0, len(parsed.Results)+len(globalHits))
	for _, item := range parsed.Results {
		ref := ""
		if len(item.Ref) > 0 {
			ref = item.Ref[0]
		}
		hits = append(hits, GlobalSearchHit{
			TargetType:    item.TargetType,
			TargetID:      item.TargetID,
			TargetName:    item.TargetName,
			Ref:           ref,
			Snippet:       item.Content,
			WikiURL:       buildWikiDeepLink(item.TargetType, item.TargetID, ref),
			KnowledgeTier: classifySearchKnowledgeTier(ref, statusMap),
		})
	}
	for _, gh := range globalHits {
		if len(hits) >= limit {
			break
		}
		hits = append(hits, gh)
	}
	globalSearchCache.set(cacheKey, hits)
	_ = json.NewEncoder(w).Encode(map[string]any{"results": hits})
}

func classifySearchKnowledgeTier(ref string, statusMap map[string]string) string {
	pagePart := strings.SplitN(strings.TrimSpace(ref), "#", 2)[0]
	norm := strings.TrimPrefix(filepath.ToSlash(pagePart), "/")
	norm = strings.TrimPrefix(norm, "openwiki/")

	isStatic := strings.HasPrefix(norm, "knowledge/") ||
		strings.Contains(norm, "/knowledge/") ||
		strings.HasPrefix(norm, "org-static/") ||
		strings.HasPrefix(norm, "global-static/")
	if !isStatic {
		return "dynamic_auto"
	}

	candidates := []string{
		norm,
		strings.TrimPrefix(norm, "knowledge/"),
		strings.TrimPrefix(norm, "knowledge/org-static/"),
		strings.TrimPrefix(norm, "org-static/"),
		strings.TrimPrefix(norm, "global-static/"),
	}
	for _, key := range candidates {
		if key == "" {
			continue
		}
		if status, ok := statusMap[key]; ok {
			switch strings.TrimSpace(strings.ToLower(status)) {
			case "needs_review":
				return "static_needs_review"
			case "stale":
				return "static_stale"
			default:
				return "static_approved"
			}
		}
	}
	return "static_approved"
}

func buildSearchStaticDocStatusMap(database *db.DB) map[string]string {
	if database == nil {
		return nil
	}
	docs, err := database.ListStaticKnowledgeDocs("", "", "")
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(docs)*3)
	for _, d := range docs {
		rel := filepath.ToSlash(strings.TrimSpace(d.RelPath))
		if rel == "" {
			continue
		}
		out[rel] = d.Status
		out["knowledge/"+rel] = d.Status
		out["knowledge/org-static/"+rel] = d.Status
		if d.ScopeType == "global" {
			out["global-static/"+rel] = d.Status
		}
	}
	return out
}

func searchGlobalStaticHits(globalDir, query string, limit int, statusMap map[string]string) []GlobalSearchHit {
	if strings.TrimSpace(globalDir) == "" || strings.TrimSpace(query) == "" {
		return nil
	}
	info, err := os.Stat(globalDir)
	if err != nil || !info.IsDir() {
		return nil
	}
	if limit <= 0 {
		limit = 12
	}
	qLower := strings.ToLower(strings.TrimSpace(query))
	var hits []GlobalSearchHit
	_ = filepath.Walk(globalDir, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || len(hits) >= limit {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(fi.Name()), ".md") {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		text := string(data)
		rel, relErr := filepath.Rel(globalDir, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !strings.Contains(strings.ToLower(text), qLower) && !strings.Contains(strings.ToLower(rel), qLower) {
			return nil
		}
		snippet := strings.TrimSpace(text)
		if idx := strings.Index(strings.ToLower(text), qLower); idx >= 0 {
			start := idx - 60
			if start < 0 {
				start = 0
			}
			end := idx + len(qLower) + 140
			if end > len(text) {
				end = len(text)
			}
			snippet = strings.TrimSpace(text[start:end])
		} else if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		fullRel := "global-static/" + rel
		hits = append(hits, GlobalSearchHit{
			TargetType:    "global",
			TargetID:      "global-static",
			TargetName:    "Global Static Knowledge",
			Ref:           fullRel,
			Snippet:       snippet,
			WikiURL:       "/wiki/global-static/?ui=v2#page=" + url.QueryEscape(strings.TrimSuffix(rel, ".md")),
			KnowledgeTier: classifySearchKnowledgeTier(fullRel, statusMap),
		})
		return nil
	})
	return hits
}

