package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/openwiki/orchestrator/internal/db"
)

const wikiWorkspacesFilename = "wiki-workspaces.json"

// WikiRegistryEntry matches v0.9.0 wiki-workspaces.json wiki entries.
type WikiRegistryEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Root string `json:"root"`
}

// WikiWorkspaceEntry matches v0.9.0 wiki-workspaces.json workspace entries.
type WikiWorkspaceEntry struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Wikis []string `json:"wikis"`
}

// WikiActiveSelection matches v0.9.0 wiki-workspaces.json active entries.
type WikiActiveSelection struct {
	Wiki      string `json:"wiki"`
	Workspace string `json:"workspace"`
}

// WikiWorkspaceRegistry is the v0.9.0 ~/.openwiki/wiki-workspaces.json schema.
type WikiWorkspaceRegistry struct {
	Version    int                   `json:"version"`
	Wikis      []WikiRegistryEntry   `json:"wikis"`
	Workspaces []WikiWorkspaceEntry  `json:"workspaces"`
	Active     []WikiActiveSelection `json:"active"`
}

// WorkspaceProjectInput bundles a project and its member repositories for registry sync.
type WorkspaceProjectInput struct {
	Project db.Project
	Repos   []db.RepoWithAlias
}

// SyncWikiWorkspacesRegistry atomically writes a v0.9.0-compliant wiki-workspaces.json
// inside configDir, enforcing canonical realpaths, >=2 wikis per workspace, <=80-char
// case-insensitive unique workspace names, and valid [a-z0-9-] identifiers.
func SyncWikiWorkspacesRegistry(configDir string, inputs []WorkspaceProjectInput) (string, error) {
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir configDir: %w", err)
	}

	// Track wikis by canonical root so shared member repos get one stable ID.
	wikiByRoot := make(map[string]WikiRegistryEntry)
	usedWikiIDs := make(map[string]bool)
	usedWSIDs := make(map[string]bool)
	usedWSNames := make(map[string]bool)
	referencedWikis := make(map[string]bool)

	registerWiki := func(rawPath, preferredID, displayName string) (string, bool) {
		canonical, ok := canonicalWikiRoot(rawPath)
		if !ok {
			return "", false
		}
		if existing, found := wikiByRoot[canonical]; found {
			return existing.ID, true
		}
		id := allocateUniqueID(preferredID, canonical, usedWikiIDs)
		name := sanitizeDisplayName(displayName, id, 80)
		wikiByRoot[canonical] = WikiRegistryEntry{
			ID:   id,
			Name: name,
			Root: canonical,
		}
		return id, true
	}

	var workspaces []WikiWorkspaceEntry
	for _, item := range inputs {
		var memberIDs []string
		seenInWS := make(map[string]bool)

		for _, r := range item.Repos {
			if strings.EqualFold(strings.TrimSpace(r.Role), "ignore") {
				continue
			}
			preferredID := strings.TrimSpace(r.AliasName)
			if preferredID == "" {
				preferredID = r.Name
			}
			if preferredID == "" {
				preferredID = r.ID
			}
			display := r.Name
			if display == "" {
				display = preferredID
			}
			if id, ok := registerWiki(r.LocalPath, preferredID, display); ok && !seenInWS[id] {
				seenInWS[id] = true
				memberIDs = append(memberIDs, id)
			}
		}

		// Also register the project hub itself if its workspace has .git + openwiki/.last-update.json
		if strings.TrimSpace(item.Project.LocalPath) != "" {
			hubPreferredID := "proj-hub-" + item.Project.ID
			hubDisplay := item.Project.Name + " Hub"
			if id, ok := registerWiki(item.Project.LocalPath, hubPreferredID, hubDisplay); ok && !seenInWS[id] {
				seenInWS[id] = true
				memberIDs = append(memberIDs, id)
			}
		}

		// v0.9.0 strict invariant: a workspace MUST contain >= 2 wikis.
		if len(memberIDs) < 2 {
			continue
		}

		wsID := allocateUniqueID(item.Project.ID, item.Project.ID, usedWSIDs)
		wsName := allocateUniqueWorkspaceName(item.Project.Name, wsID, usedWSNames)
		workspaces = append(workspaces, WikiWorkspaceEntry{
			ID:    wsID,
			Name:  wsName,
			Wikis: memberIDs,
		})
		for _, id := range memberIDs {
			referencedWikis[id] = true
		}
	}

	// Prune orphan wikis not referenced by any valid workspace.
	var wikis []WikiRegistryEntry
	for _, w := range wikiByRoot {
		if referencedWikis[w.ID] {
			wikis = append(wikis, w)
		}
	}
	sort.Slice(wikis, func(i, j int) bool { return wikis[i].ID < wikis[j].ID })
	sort.Slice(workspaces, func(i, j int) bool { return workspaces[i].ID < workspaces[j].ID })
	if wikis == nil {
		wikis = []WikiRegistryEntry{}
	}
	if workspaces == nil {
		workspaces = []WikiWorkspaceEntry{}
	}

	reg := WikiWorkspaceRegistry{
		Version:    1,
		Wikis:      wikis,
		Workspaces: workspaces,
		Active:     []WikiActiveSelection{},
	}
	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')

	outPath := filepath.Join(configDir, wikiWorkspacesFilename)
	tmpPath := outPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return "", fmt.Errorf("write temp registry: %w", err)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("rename registry: %w", err)
	}
	return outPath, nil
}

func canonicalWikiRoot(rawPath string) (string, bool) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", false
	}
	real, err := filepath.EvalSymlinks(trimmed)
	if err != nil {
		return "", false
	}
	real = filepath.Clean(real)
	if _, err := os.Stat(filepath.Join(real, ".git")); err != nil {
		return "", false
	}
	metaInfo, err := os.Stat(filepath.Join(real, "openwiki", ".last-update.json"))
	if err != nil || !metaInfo.Mode().IsRegular() {
		return "", false
	}
	return real, true
}

func normalizeRegistryIdentifier(raw, seed string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	id := strings.Trim(b.String(), "-")
	if len(id) > 64 {
		id = strings.Trim(id[:64], "-")
	}
	if id == "" {
		sum := sha256.Sum256([]byte(seed))
		id = "wiki-" + hex.EncodeToString(sum[:4])
	}
	return id
}

func allocateUniqueID(raw, seed string, used map[string]bool) string {
	base := normalizeRegistryIdentifier(raw, seed)
	if !used[base] {
		used[base] = true
		return base
	}
	for i := 2; i < 1000; i++ {
		suffix := fmt.Sprintf("-%d", i)
		prefixMax := 64 - len(suffix)
		prefix := base
		if len(prefix) > prefixMax {
			prefix = strings.TrimRight(prefix[:prefixMax], "-")
		}
		candidate := prefix + suffix
		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
	sum := sha256.Sum256([]byte(seed + raw))
	candidate := "w-" + hex.EncodeToString(sum[:6])
	used[candidate] = true
	return candidate
}

func sanitizeDisplayName(name, fallback string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if cleaned == "" {
		cleaned = fallback
	}
	return truncateRunes(cleaned, maxRunes)
}

func allocateUniqueWorkspaceName(rawName, wsID string, usedLower map[string]bool) string {
	name := sanitizeDisplayName(rawName, wsID, 80)
	if !usedLower[strings.ToLower(name)] {
		usedLower[strings.ToLower(name)] = true
		return name
	}
	shortID := wsID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	suffix := " (" + shortID + ")"
	candidate := truncateRunes(name, 80-utf8.RuneCountInString(suffix)) + suffix
	usedLower[strings.ToLower(candidate)] = true
	return candidate
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes]))
}
