package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// FederatedRetriever invokes scripts/federated-retrieval.mjs to run v0.9.0
// searchWiki(root, req) and readWikiSections(root, req) across linked workspaces.
type FederatedRetriever struct {
	ScriptPath  string
	DistDir     string
	ConfigDir   string
	Timeout     time.Duration
}

// NewFederatedRetriever creates a retriever with sensible defaults.
func NewFederatedRetriever(scriptPath, distDir, configDir string) *FederatedRetriever {
	if strings.TrimSpace(scriptPath) == "" {
		scriptPath = resolveFederatedScriptPath()
	}
	return &FederatedRetriever{
		ScriptPath: scriptPath,
		DistDir:    distDir,
		ConfigDir:  configDir,
		Timeout:    15 * time.Second,
	}
}

func resolveFederatedScriptPath() string {
	candidates := []string{
		filepath.Join("scripts", "federated-retrieval.mjs"),
		filepath.Join("deploy", "unit1-orchestrator", "scripts", "federated-retrieval.mjs"),
		filepath.Join("..", "..", "scripts", "federated-retrieval.mjs"),
		"/app/scripts/federated-retrieval.mjs",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return "scripts/federated-retrieval.mjs"
}

type MultiSearchTarget struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Root      string `json:"root"`
	Workspace string `json:"workspace,omitempty"`
}

type federatedRetrievalRequest struct {
	Action            string              `json:"action"`
	Root              string              `json:"root,omitempty"`
	Targets           []MultiSearchTarget `json:"targets,omitempty"`
	Query             string              `json:"query,omitempty"`
	Limit             int                 `json:"limit,omitempty"`
	Workspace         string              `json:"workspace,omitempty"`
	Page              string              `json:"page,omitempty"`
	Sections          []string            `json:"sections,omitempty"`
	Wiki              string              `json:"wiki,omitempty"`
	IncludeProvenance bool                `json:"includeProvenance,omitempty"`
}

// SearchProject runs federated search across a project workspace (or single-repo fallback when workspaceID is empty).
func (r *FederatedRetriever) SearchProject(ctx context.Context, anchorRoot, workspaceID, query string, limit int) (json.RawMessage, error) {
	if limit <= 0 {
		limit = 8
	}
	realRoot, err := filepath.EvalSymlinks(anchorRoot)
	if err != nil {
		realRoot = anchorRoot
	}
	return r.invoke(ctx, federatedRetrievalRequest{
		Action:    "search",
		Root:      realRoot,
		Query:     query,
		Limit:     limit,
		Workspace: workspaceID,
	})
}

// SearchMulti executes federated search across multiple targets in a single Node process.
func (r *FederatedRetriever) SearchMulti(ctx context.Context, targets []MultiSearchTarget, query string, limit int) (json.RawMessage, error) {
	if limit <= 0 {
		limit = 12
	}
	resolved := make([]MultiSearchTarget, 0, len(targets))
	for _, t := range targets {
		realRoot, err := filepath.EvalSymlinks(t.Root)
		if err != nil {
			realRoot = t.Root
		}
		t.Root = realRoot
		resolved = append(resolved, t)
	}
	return r.invoke(ctx, federatedRetrievalRequest{
		Action:  "search_multi",
		Targets: resolved,
		Query:   query,
		Limit:   limit,
	})
}

// ReadProjectSection reads exact sections from a wiki page in a project or member repo.
func (r *FederatedRetriever) ReadProjectSection(ctx context.Context, anchorRoot, wikiID, page string, sections []string) (json.RawMessage, error) {
	realRoot, err := filepath.EvalSymlinks(anchorRoot)
	if err != nil {
		realRoot = anchorRoot
	}
	return r.invoke(ctx, federatedRetrievalRequest{
		Action:   "read",
		Root:     realRoot,
		Page:     page,
		Sections: sections,
		Wiki:     wikiID,
	})
}

func (r *FederatedRetriever) invoke(ctx context.Context, payload federatedRetrievalRequest) (json.RawMessage, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(runCtx, "node", r.ScriptPath)
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	env := os.Environ()
	if strings.TrimSpace(r.DistDir) != "" {
		env = append(env, "OPENWIKI_DIST_DIR="+r.DistDir)
	}
	if strings.TrimSpace(r.ConfigDir) != "" {
		env = append(env, "OPENWIKI_CONFIG_DIR="+r.ConfigDir, "OPENWIKI_HOME="+r.ConfigDir)
	}
	cmd.Env = env

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("federated-retrieval failed: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return json.RawMessage(stdout.Bytes()), nil
}

