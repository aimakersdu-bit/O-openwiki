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
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
	TargetName string `json:"target_name"`
	Ref        string `json:"ref"`
	Snippet    string `json:"snippet"`
	WikiURL    string `json:"wiki_url"`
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

	if len(targets) == 0 {
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []GlobalSearchHit{}})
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

	hits := make([]GlobalSearchHit, 0, len(parsed.Results))
	for _, item := range parsed.Results {
		ref := ""
		if len(item.Ref) > 0 {
			ref = item.Ref[0]
		}
		hits = append(hits, GlobalSearchHit{
			TargetType: item.TargetType,
			TargetID:   item.TargetID,
			TargetName: item.TargetName,
			Ref:        ref,
			Snippet:    item.Content,
			WikiURL:    buildWikiDeepLink(item.TargetType, item.TargetID, ref),
		})
	}
	globalSearchCache.set(cacheKey, hits)
	_ = json.NewEncoder(w).Encode(map[string]any{"results": hits})
}

