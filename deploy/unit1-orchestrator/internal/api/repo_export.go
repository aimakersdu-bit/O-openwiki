package api

import (
	"archive/zip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func isExportableWikiAsset(relSlash, name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".md" {
		return true
	}
	if strings.HasPrefix(relSlash, "knowledge/") {
		switch ext {
		case ".png", ".jpg", ".jpeg", ".svg", ".webp", ".pdf":
			return true
		}
	}
	return false
}

func writeWikiZip(w io.Writer, wikiDir string) error {
	info, err := os.Stat(wikiDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("wiki directory unavailable")
	}
	zw := zip.NewWriter(w)
	defer zw.Close()

	return filepath.WalkDir(wikiDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != wikiDir && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		// Never follow symlinks or include hidden files
		if d.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
			return nil
		}
		rel, err := filepath.Rel(wikiDir, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if !isExportableWikiAsset(relSlash, name) {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		entry, err := zw.Create(relSlash)
		if err != nil {
			return err
		}
		_, err = io.Copy(entry, f)
		return err
	})
}

// handleRepoExportWiki serves GET /api/repos/export-wiki?repo_id=... or ?project_id=...
func (s *Server) handleRepoExportWiki(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	repoID := strings.TrimSpace(r.URL.Query().Get("repo_id"))
	projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
	if repoID == "" && projectID == "" {
		http.Error(w, `{"error":"repo_id or project_id is required"}`, http.StatusBadRequest)
		return
	}

	var wikiDir string
	var downloadName string
	database := s.getDB()
	if database == nil {
		http.Error(w, `{"error":"database unavailable"}`, http.StatusServiceUnavailable)
		return
	}

	if projectID != "" {
		proj, err := database.GetProject(projectID)
		if err != nil || proj == nil {
			http.Error(w, `{"error":"project not found"}`, http.StatusNotFound)
			return
		}
		if !GetAuthContext(r).AuthorizeProjectRead(proj) {
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
		wikiDir = filepath.Join(proj.LocalPath, "openwiki")
		if _, err := os.Stat(wikiDir); err != nil {
			wikiDir = filepath.Join(proj.LocalPath, "_project_hub", "openwiki")
		}
		downloadName = proj.ID + "-wiki.zip"
	} else {
		repo, err := database.GetRepo(repoID)
		if err != nil || repo == nil {
			http.Error(w, `{"error":"repository not found"}`, http.StatusNotFound)
			return
		}
		wikiDir = filepath.Join(repo.LocalPath, "openwiki")
		downloadName = strings.ReplaceAll(repo.ID, "/", "_") + "-wiki.zip"
	}

	if _, err := os.Stat(wikiDir); err != nil {
		http.Error(w, `{"error":"wiki not built yet"}`, http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, downloadName))
	if err := writeWikiZip(w, wikiDir); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"zip failed: %v"}`, err), http.StatusInternalServerError)
	}
}
