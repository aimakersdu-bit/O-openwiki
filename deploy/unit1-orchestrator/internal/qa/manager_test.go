package qa

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

type mockRoundTripper struct {
	fn func(req *http.Request) (*http.Response, error)
}

func (m *mockRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return m.fn(req)
}

func TestManagerWorkerLifecycle(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "qa-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Initialize test DB for RecordQASession
	dbPath := filepath.Join(tmpDir, "test.db")
	if err := db.InitDB(dbPath); err != nil {
		t.Skipf("skipping test, mysql not reachable: %v", err)
	}
	defer db.CloseDB()

	// Create manager with mock transport
	mgr := NewManager("scripts/qa-daemon.js", tmpDir, 10, "")
	defer mgr.Close()

	mgr.SetTransport(&mockRoundTripper{
		fn: func(req *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(req.Body)
			var parsed struct {
				Question string `json:"question"`
			}
			_ = json.Unmarshal(body, &parsed)
			respContent := fmt.Sprintf("event: status\ndata: {\"stage\":\"tool_start\",\"name\":\"test_tool\"}\n\nevent: delta\ndata: {\"text\":\"Hello %s\"}\n\nevent: done\ndata: {\"fullAnswer\":\"Hello %s\"}\n\n", parsed.Question, parsed.Question)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(respContent)),
			}, nil
		},
	})

	repo := &db.Repo{
		ID:        "test-repo-1",
		LocalPath: tmpDir,
	}

	// Send chat request
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var buf bytes.Buffer
	err = mgr.StreamChat(ctx, repo, "user-1", "sess-1", "World", &buf)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "event: status") {
		t.Errorf("expected output to contain 'event: status', got: %s", output)
	}
	if !strings.Contains(output, "Hello World") {
		t.Errorf("expected output to contain 'Hello World', got: %s", output)
	}

	// Verify DB record
	sessions, err := db.ListQASessions(repo.ID, "user-1", 10)
	if err != nil {
		t.Fatalf("ListQASessions failed: %v", err)
	}
	if len(sessions) == 0 {
		t.Fatalf("expected at least 1 QA session recorded, got 0")
	}
	if sessions[0].Question != "World" || !strings.Contains(sessions[0].Answer, "Hello World") {
		t.Errorf("unexpected session record: %+v", sessions[0])
	}

	// Test Evict
	mgr.Evict(repo.ID)
	if _, ok := mgr.workers[repo.ID]; ok {
		t.Errorf("expected repo worker to be evicted")
	}
}

func TestBuildSocketPathAndMultiSegmentRepoID(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "qa-multiseg-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// 1. Multi-segment repo ID should not create nested subdirectories in socket filename
	sockPath := BuildSocketPath("/tmp", "openwiki-qa", "bxbank/DEO/xone-auth")
	expected := "/tmp/openwiki-qa-bxbank__DEO__xone-auth.sock"
	if sockPath != expected {
		t.Fatalf("expected socket path %q, got %q", expected, sockPath)
	}
	if filepath.Dir(sockPath) != "/tmp" {
		t.Fatalf("expected socket parent dir '/tmp', got %q", filepath.Dir(sockPath))
	}

	// 2. Collision resistance between "a/b" and "a_b"
	p1 := BuildSocketPath("/tmp", "openwiki-qa", "a/b")
	p2 := BuildSocketPath("/tmp", "openwiki-qa", "a_b")
	if p1 == p2 {
		t.Fatalf("expected distinct socket paths for 'a/b' and 'a_b', both got %q", p1)
	}

	// 3. Length cap for Unix Domain Socket limit (<= 100 bytes)
	longRepoID := "bxbank/department-alpha-beta-gamma/subteam-delta-epsilon/microservice-authentication-gateway-v2-production"
	longSockPath := BuildSocketPath("/tmp", "openwiki-qa", longRepoID)
	if len(longSockPath) > 100 {
		t.Fatalf("expected socket path length <= 100 bytes for UDS safety, got %d (%q)", len(longSockPath), longSockPath)
	}
	if !strings.HasSuffix(longSockPath, ".sock") {
		t.Fatalf("expected truncated socket path to end with .sock, got %q", longSockPath)
	}

	// 4. End-to-end StreamChat with multi-segment repo ID
	dbPath := filepath.Join(tmpDir, "test_multiseg.db")
	if err := db.InitDB(dbPath); err != nil {
		t.Skipf("skipping test, mysql not reachable: %v", err)
	}
	defer db.CloseDB()

	mgr := NewManager("scripts/qa-daemon.js", tmpDir, 10, "")
	defer mgr.Close()

	mgr.SetTransport(&mockRoundTripper{
		fn: func(req *http.Request) (*http.Response, error) {
			respContent := "event: delta\ndata: {\"text\":\"OK\"}\n\nevent: done\ndata: {\"fullAnswer\":\"OK\"}\n\n"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(respContent)),
			}, nil
		},
	})

	repo := &db.Repo{
		ID:        "bxbank/DEO/xone-auth",
		LocalPath: filepath.Join(tmpDir, "repos", "bxbank", "DEO", "xone-auth"),
	}

	var buf bytes.Buffer
	if err := mgr.StreamChat(context.Background(), repo, "u1", "s1", "ping", &buf); err != nil {
		t.Fatalf("StreamChat with multi-segment repo ID failed: %v", err)
	}
	wp, ok := mgr.workers[repo.ID]
	if !ok {
		t.Fatalf("expected worker to be registered under key %q", repo.ID)
	}
	if filepath.Dir(wp.SocketPath) != filepath.Clean(tmpDir) {
		t.Fatalf("expected worker socket inside %q, got %q", tmpDir, wp.SocketPath)
	}
}

func TestPrepareWorkerHomeDirAndEnvIsolation(t *testing.T) {
	rootDir := t.TempDir()
	baseOpenwiki := filepath.Join(rootDir, ".openwiki")
	if err := os.MkdirAll(baseOpenwiki, 0700); err != nil {
		t.Fatal(err)
	}
	expectedEnvContent := "OPENAI_API_KEY=qa-secret-key\nOPENWIKI_MODEL_ID=glm-5\n"
	if err := os.WriteFile(filepath.Join(baseOpenwiki, ".env"), []byte(expectedEnvContent), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENWIKI_HOME", baseOpenwiki)

	// 1. 验证多段 RepoID 的专属 OPENWIKI_HOME 路径位于 .openwiki 同级的 .qa_homes/repos 下
	repoHome, err := prepareWorkerHomeDir("repos", "bxbank/CAC/source")
	if err != nil {
		t.Fatalf("prepareWorkerHomeDir for repo failed: %v", err)
	}
	expectedRepoHome := filepath.Join(rootDir, ".qa_homes", "repos", "bxbank", "CAC", "source")
	if repoHome != expectedRepoHome {
		t.Fatalf("expected repo worker home %q, got %q", expectedRepoHome, repoHome)
	}

	// 2. 验证全局 .env 已自动同步至该仓库专属目录
	syncedEnv, err := os.ReadFile(filepath.Join(repoHome, ".env"))
	if err != nil {
		t.Fatalf("expected .env synced to repo worker home: %v", err)
	}
	if string(syncedEnv) != expectedEnvContent {
		t.Fatalf("unexpected synced .env content: %q", string(syncedEnv))
	}

	// 3. 验证聚合项目的专属 OPENWIKI_HOME 位于 .qa_homes/projects 下，与单仓互不干扰
	projHome, err := prepareWorkerHomeDir("projects", "proj-deo")
	if err != nil {
		t.Fatalf("prepareWorkerHomeDir for project failed: %v", err)
	}
	expectedProjHome := filepath.Join(rootDir, ".qa_homes", "projects", "proj-deo")
	if projHome != expectedProjHome {
		t.Fatalf("expected project worker home %q, got %q", expectedProjHome, projHome)
	}

	// 4. 验证 buildWorkerEnv 正确覆盖注入 OPENWIKI_HOME 与 OPENWIKI_DIST_DIR
	env := buildWorkerEnv("/opt/openwiki/dist", repoHome)
	envMap := make(map[string]string)
	for _, item := range env {
		parts := strings.SplitN(item, "=", 2)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}
	if envMap["OPENWIKI_HOME"] != repoHome {
		t.Fatalf("expected OPENWIKI_HOME=%q, got %q", repoHome, envMap["OPENWIKI_HOME"])
	}
	if envMap["OPENWIKI_CONFIG_DIR"] != repoHome {
		t.Fatalf("expected OPENWIKI_CONFIG_DIR=%q, got %q", repoHome, envMap["OPENWIKI_CONFIG_DIR"])
	}
	if envMap["OPENWIKI_DIST_DIR"] != "/opt/openwiki/dist" {
		t.Fatalf("expected OPENWIKI_DIST_DIR=/opt/openwiki/dist, got %q", envMap["OPENWIKI_DIST_DIR"])
	}
}

func TestBuildWorkerEnvInjectsMemoryAndContextGuardrails(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "")
	t.Setenv("OPENWIKI_SUMMARY_TRIGGER_TOKENS", "")
	t.Setenv("OPENWIKI_SUMMARY_KEEP_TOKENS", "")
	t.Setenv("OPENWIKI_RECURSION_LIMIT", "")
	t.Setenv("OPENWIKI_SCAN_EXCLUDE_DIRS", "")

	env := buildWorkerEnvWithOptions("/app/dist", "/tmp/qa-home", 1024, "http://127.0.0.1:3000/internal/llm/v1", "glm-5.2")

	lookup := func(key string) string {
		prefix := key + "="
		for _, e := range env {
			if strings.HasPrefix(e, prefix) {
				return strings.TrimPrefix(e, prefix)
			}
		}
		return ""
	}

	if got := lookup("NODE_OPTIONS"); !strings.Contains(got, "--max-old-space-size=1024") {
		t.Fatalf("expected NODE_OPTIONS to contain --max-old-space-size=1024, got %q", got)
	}
	if got := lookup("OPENWIKI_SUMMARY_TRIGGER_TOKENS"); got != "75000" {
		t.Fatalf("expected OPENWIKI_SUMMARY_TRIGGER_TOKENS=75000, got %q", got)
	}
	if got := lookup("OPENWIKI_SUMMARY_KEEP_TOKENS"); got != "15000" {
		t.Fatalf("expected OPENWIKI_SUMMARY_KEEP_TOKENS=15000, got %q", got)
	}
	if got := lookup("OPENWIKI_RECURSION_LIMIT"); got != "200" {
		t.Fatalf("expected OPENWIKI_RECURSION_LIMIT=200, got %q", got)
	}
	if got := lookup("OPENWIKI_SCAN_EXCLUDE_DIRS"); !strings.Contains(got, "node_modules") {
		t.Fatalf("expected OPENWIKI_SCAN_EXCLUDE_DIRS to exclude node_modules, got %q", got)
	}
	if got := lookup("OPENAI_BASE_URL"); got != "http://127.0.0.1:3000/internal/llm/v1" {
		t.Fatalf("expected OPENAI_BASE_URL routed to LLMProxy, got %q", got)
	}
	if got := lookup("OPENWIKI_MODEL_ID"); got != "glm-5.2" {
		t.Fatalf("expected OPENWIKI_MODEL_ID=glm-5.2, got %q", got)
	}
}

func TestBuildWorkerEnvPreservesExplicitNodeOptions(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "--max-old-space-size=1536")
	env := buildWorkerEnvWithOptions("/app/dist", "/tmp/qa-home", 1024, "", "")

	var nodeOpts string
	for _, e := range env {
		if strings.HasPrefix(e, "NODE_OPTIONS=") {
			nodeOpts = strings.TrimPrefix(e, "NODE_OPTIONS=")
		}
	}
	if !strings.Contains(nodeOpts, "--max-old-space-size=1536") || strings.Contains(nodeOpts, "--max-old-space-size=1024") {
		t.Fatalf("expected explicit NODE_OPTIONS --max-old-space-size=1536 to be preserved, got %q", nodeOpts)
	}
}

func TestManagerLRUEvictionRespectsInFlight(t *testing.T) {
	mgr := NewManager("scripts/qa-daemon.js", t.TempDir(), 60, "")
	defer mgr.Close()
	mgr.SetMaxActiveWorkers(2)
	mgr.SetTransport(&mockRoundTripper{
		fn: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("event: done\ndata: {\"fullAnswer\":\"ok\"}\n\n")),
			}, nil
		},
	})

	ctx := context.Background()
	r1 := &db.Repo{ID: "repo-1", LocalPath: t.TempDir()}
	r2 := &db.Repo{ID: "repo-2", LocalPath: t.TempDir()}
	r3 := &db.Repo{ID: "repo-3", LocalPath: t.TempDir()}

	wp1, err := mgr.acquireWorker(ctx, r1)
	if err != nil {
		t.Fatalf("acquire r1: %v", err)
	}
	wp2, err := mgr.acquireWorker(ctx, r2)
	if err != nil {
		t.Fatalf("acquire r2: %v", err)
	}
	mgr.releaseWorker(wp2)

	wp3, err := mgr.acquireWorker(ctx, r3)
	if err != nil {
		t.Fatalf("acquire r3: %v", err)
	}
	defer mgr.releaseWorker(wp1)
	defer mgr.releaseWorker(wp3)

	stats := mgr.Stats()
	if stats.ActiveCount != 2 {
		t.Fatalf("expected ActiveCount=2, got %d", stats.ActiveCount)
	}
	found := map[string]bool{}
	for _, w := range stats.Workers {
		found[w.Key] = true
	}
	if !found["repo-1"] || !found["repo-3"] || found["repo-2"] {
		t.Fatalf("expected repo-1 and repo-3 to remain (repo-2 evicted), got %+v", stats.Workers)
	}

	r4 := &db.Repo{ID: "repo-4", LocalPath: t.TempDir()}
	if _, err := mgr.acquireWorker(ctx, r4); err == nil || !strings.Contains(err.Error(), "capacity full") {
		t.Fatalf("expected capacity full error when all workers are in-flight, got %v", err)
	}
}

func TestPrepareWorkerHomeDirSyncsWikiWorkspaces(t *testing.T) {
	baseHome := t.TempDir()
	t.Setenv("OPENWIKI_HOME", baseHome)
	t.Setenv("OPENWIKI_CONFIG_DIR", baseHome)
	if err := os.WriteFile(filepath.Join(baseHome, "wiki-workspaces.json"), []byte(`{"version":1,"wikis":[],"workspaces":[],"active":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	workerHome, err := prepareWorkerHomeDir("projects", "proj-sync-test")
	if err != nil {
		t.Fatalf("prepareWorkerHomeDir failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(workerHome, "wiki-workspaces.json"))
	if err != nil {
		t.Fatalf("expected wiki-workspaces.json synced into workerHome: %v", err)
	}
	if !strings.Contains(string(data), `"version":1`) {
		t.Fatalf("unexpected wiki-workspaces.json contents: %s", string(data))
	}
}

