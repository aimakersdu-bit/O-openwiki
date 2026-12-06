package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const defaultScopeMaxWalk = 50000

// DirFileStat summarizes file count for a top-level directory.
type DirFileStat struct {
	Name  string `json:"name"`
	Files int    `json:"files"`
}

// RepoScopeReport describes .openwikiignore coverage and file counts.
type RepoScopeReport struct {
	IgnoreContent          string        `json:"ignore_content"`
	IncludedFiles          int           `json:"included_files"`
	ExcludedDirs           int           `json:"excluded_dirs"`
	ExceedsRecommendedLimit bool         `json:"exceeds_recommended_limit"`
	Truncated              bool          `json:"truncated"`
	TopDirs                []DirFileStat `json:"top_dirs"`
}

// RecommendedCustomPage is a template suggested from repository layout.
type RecommendedCustomPage struct {
	DocPath   string   `json:"doc_path"`
	Title     string   `json:"title"`
	SeedPaths []string `json:"seed_paths"`
	Prompt    string   `json:"prompt"`
}

var errScopeWalkLimit = errors.New("scope walk limit reached")

func parseOpenwikiIgnore(repoDir string) (string, []string) {
	raw, err := os.ReadFile(filepath.Join(repoDir, ".openwikiignore"))
	if err != nil {
		return "", nil
	}
	var patterns []string
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		trimmed = strings.TrimSuffix(strings.TrimPrefix(trimmed, "/"), "/")
		if trimmed != "" {
			patterns = append(patterns, trimmed)
		}
	}
	return string(raw), patterns
}

func matchesIgnorePattern(relSlash string, patterns []string) bool {
	for _, p := range patterns {
		if relSlash == p || strings.HasPrefix(relSlash, p+"/") {
			return true
		}
		if strings.HasPrefix(p, "*.") && strings.HasSuffix(relSlash, p[1:]) {
			return true
		}
	}
	return false
}

// InspectRepoScope walks repoDir up to maxWalk entries (skipping .git, openwiki, and symlinks).
func InspectRepoScope(ctx context.Context, repoDir string, maxWalk int) RepoScopeReport {
	if maxWalk <= 0 {
		maxWalk = defaultScopeMaxWalk
	}
	ignoreText, patterns := parseOpenwikiIgnore(repoDir)
	report := RepoScopeReport{
		IgnoreContent: ignoreText,
	}
	topCounts := make(map[string]int)
	visited := 0

	walkErr := filepath.WalkDir(repoDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errScopeWalkLimit
		default:
		}
		if p == repoDir {
			return nil
		}
		name := d.Name()
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(repoDir, p)
		if rErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if name == ".git" || name == "openwiki" {
				return filepath.SkipDir
			}
			if matchesIgnorePattern(relSlash, patterns) {
				report.ExcludedDirs++
				return filepath.SkipDir
			}
			return nil
		}
		if matchesIgnorePattern(relSlash, patterns) || name == ".openwikiignore" {
			return nil
		}
		visited++
		if visited > maxWalk {
			report.Truncated = true
			return errScopeWalkLimit
		}
		report.IncludedFiles++
		top := strings.SplitN(relSlash, "/", 2)[0]
		topCounts[top]++
		return nil
	})
	if errors.Is(walkErr, errScopeWalkLimit) {
		report.Truncated = true
	}
	report.ExceedsRecommendedLimit = report.IncludedFiles > 10000

	for k, v := range topCounts {
		report.TopDirs = append(report.TopDirs, DirFileStat{Name: k, Files: v})
	}
	sort.Slice(report.TopDirs, func(i, j int) bool { return report.TopDirs[i].Files > report.TopDirs[j].Files })
	if len(report.TopDirs) > 10 {
		report.TopDirs = report.TopDirs[:10]
	}
	return report
}

// RecommendCustomPages inspects top-level directories to suggest custom AI topic pages.
func RecommendCustomPages(repoDir string) []RecommendedCustomPage {
	var recs []RecommendedCustomPage
	check := func(rel string) bool {
		_, err := os.Stat(filepath.Join(repoDir, filepath.FromSlash(rel)))
		return err == nil
	}
	if check("internal/api") || check("src/api") || check("api") || check("proto") {
		var seeds []string
		for _, c := range []string{"internal/api", "src/api", "api", "proto"} {
			if check(c) {
				seeds = append(seeds, c+"/")
			}
		}
		recs = append(recs, RecommendedCustomPage{
			DocPath:   "api/endpoints.md",
			Title:     "对外接口与契约汇总",
			SeedPaths: seeds,
			Prompt:    "梳理核心 HTTP/RPC/MQ 接口路径、入参出参、鉴权方式与错误码口径。",
		})
	}
	if check("deploy/schema.sql") || check("migrations") || check("sql") {
		var seeds []string
		for _, c := range []string{"deploy/schema.sql", "migrations", "sql"} {
			if check(c) {
				seeds = append(seeds, c)
			}
		}
		recs = append(recs, RecommendedCustomPage{
			DocPath:   "data/schema-guide.md",
			Title:     "核心数据模型与表结构",
			SeedPaths: seeds,
			Prompt:    "梳理核心业务表结构、主键/索引设计、状态字段枚举与跨表关联关系。",
		})
	}
	if check("internal/scheduler") || check("src/clearing") || check("src/workflows") || check("cmd") {
		var seeds []string
		for _, c := range []string{"internal/scheduler", "src/clearing", "src/workflows", "cmd"} {
			if check(c) {
				seeds = append(seeds, c)
			}
		}
		recs = append(recs, RecommendedCustomPage{
			DocPath:   "workflows/core-flow.md",
			Title:     "核心业务流程与调度链路",
			SeedPaths: seeds,
			Prompt:    "按调用时序梳理主业务链路、异步任务入口、幂等控制与异常处理。",
		})
	}
	if len(recs) == 0 {
		recs = append(recs, RecommendedCustomPage{
			DocPath:   "workflows/core-flow.md",
			Title:     "核心业务主链路解析",
			SeedPaths: []string{"src/"},
			Prompt:    "梳理仓库核心业务模块职责与端到端调用链路。",
		})
	}
	return recs
}

func (s *Server) handleRepoScope(w http.ResponseWriter, r *http.Request) {
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		report := InspectRepoScope(ctx, repo.LocalPath, defaultScopeMaxWalk)
		_ = json.NewEncoder(w).Encode(report)

	case http.MethodPut:
		var req struct {
			IgnoreContent string `json:"ignore_content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
			return
		}
		if _, err := os.Stat(repo.LocalPath); err == nil {
			_ = os.WriteFile(filepath.Join(repo.LocalPath, ".openwikiignore"), []byte(req.IgnoreContent), 0o644)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		report := InspectRepoScope(ctx, repo.LocalPath, defaultScopeMaxWalk)
		_ = json.NewEncoder(w).Encode(report)

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleRepoCustomPagesRecommend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	repo, ok := s.authorizeRepoAccess(w, r, repoID)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	recs := RecommendCustomPages(repo.LocalPath)
	_ = json.NewEncoder(w).Encode(map[string]any{"recommendations": recs})
}

