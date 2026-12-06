package qa

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

// maxUDSSocketPathLen is kept safely below the 104-byte (macOS/BSD) and 108-byte (Linux) sun_path limit.
const maxUDSSocketPathLen = 100

// BuildSocketPath constructs a flat, UDS-safe socket path inside socketDir.
// Path separators ('/' and '\') in id are replaced with "__" so multi-segment repo IDs
// (e.g. "bxbank/DEO/xone-auth") do not reference non-existent subdirectories under socketDir.
// If the resulting path exceeds maxUDSSocketPathLen, the sanitized ID is truncated and
// suffixed with an 8-character SHA-256 digest of the original id.
func BuildSocketPath(socketDir, prefix, id string) string {
	if socketDir == "" {
		socketDir = os.TempDir()
	}
	safeID := strings.ReplaceAll(id, "/", "__")
	safeID = strings.ReplaceAll(safeID, "\\", "__")
	safeID = strings.ReplaceAll(safeID, ":", "_")

	fileName := fmt.Sprintf("%s-%s.sock", prefix, safeID)
	fullPath := filepath.Join(socketDir, fileName)
	if len(fullPath) <= maxUDSSocketPathLen {
		return fullPath
	}

	sum := sha256.Sum256([]byte(id))
	shortHash := hex.EncodeToString(sum[:4]) // 8 hex chars
	suffix := fmt.Sprintf("-%s.sock", shortHash)
	prefixPart := filepath.Join(socketDir, prefix+"-")

	avail := maxUDSSocketPathLen - len(prefixPart) - len(suffix)
	if avail < 8 {
		return filepath.Join(socketDir, fmt.Sprintf("%s-%s.sock", prefix, shortHash))
	}
	return prefixPart + safeID[:avail] + suffix
}

const (
	defaultQANodeMaxOldSpaceMB = 1024
	defaultQAMaxActiveWorkers  = 4
	defaultQAScanExcludeDirs   = ".git,node_modules,.pnpm-store,.hg,.svn,dist,build,target,deploy,.next,.nuxt,.venv,venv,__pycache__"
)

// WorkerProcess represents an active repository QA daemon process.
type WorkerProcess struct {
	RepoID     string
	SocketPath string
	Cmd        *exec.Cmd
	CreatedAt  time.Time
	LastUsedAt time.Time
	InFlight   int
}

// WorkerStat summarizes one resident QA worker daemon for observability.
type WorkerStat struct {
	Key        string    `json:"key"`
	PID        int       `json:"pid"`
	InFlight   int       `json:"in_flight"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// ManagerStats summarizes active QA worker daemons and configured memory guardrails.
type ManagerStats struct {
	ActiveCount     int          `json:"active_count"`
	MaxWorkers      int          `json:"max_workers"`
	NodeMaxOldSpace int          `json:"node_max_old_space_mb"`
	IdleTimeoutSec  int          `json:"idle_timeout_sec"`
	Workers         []WorkerStat `json:"workers"`
}

// Manager manages lifecycle, Unix Domain Sockets, and request routing for repository Worker daemons.
type Manager struct {
	mu              sync.Mutex
	workers         map[string]*WorkerProcess
	daemonScript    string
	socketDir       string
	idleTimeout     int
	distDir         string
	maxWorkers      int
	nodeMaxOldSpace int
	llmBaseURL      string
	openwikiModel   string
	transport       http.RoundTripper
}

// SetTransport allows injecting a custom HTTP transport (e.g. for mock testing without real UDS).
func (m *Manager) SetTransport(tr http.RoundTripper) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.transport = tr
}

// SetMaxActiveWorkers configures the LRU cap of resident QA daemon processes (0 = unlimited).
func (m *Manager) SetMaxActiveWorkers(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.maxWorkers = n
}

// SetNodeMaxOldSpaceMB configures V8 --max-old-space-size in MB for qa-daemon processes (0 = unlimited).
func (m *Manager) SetNodeMaxOldSpaceMB(mb int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeMaxOldSpace = mb
}

// SetIdleTimeoutSec configures idle timeout in seconds for newly spawned qa-daemon processes.
func (m *Manager) SetIdleTimeoutSec(sec int) {
	if sec <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.idleTimeout = sec
}

// SetLLMConfig configures the internal LLMProxy base URL and model ID for qa-daemon processes.
func (m *Manager) SetLLMConfig(baseURL, model string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.llmBaseURL = strings.TrimSuffix(strings.TrimSpace(baseURL), "/")
	m.openwikiModel = strings.TrimSpace(model)
}

// Stats returns a snapshot of currently resident QA worker processes and guardrail limits.
func (m *Manager) Stats() ManagerStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := make([]WorkerStat, 0, len(m.workers))
	for k, wp := range m.workers {
		pid := 0
		if wp.Cmd != nil && wp.Cmd.Process != nil {
			pid = wp.Cmd.Process.Pid
		}
		list = append(list, WorkerStat{
			Key:        k,
			PID:        pid,
			InFlight:   wp.InFlight,
			CreatedAt:  wp.CreatedAt,
			LastUsedAt: wp.LastUsedAt,
		})
	}
	return ManagerStats{
		ActiveCount:     len(list),
		MaxWorkers:      m.maxWorkers,
		NodeMaxOldSpace: m.nodeMaxOldSpace,
		IdleTimeoutSec:  m.idleTimeout,
		Workers:         list,
	}
}

// NewManager creates a new repository worker daemon manager.
func NewManager(daemonScript, socketDir string, idleTimeoutSec int, distDir string) *Manager {
	if socketDir == "" {
		socketDir = os.TempDir()
	}
	if idleTimeoutSec <= 0 {
		idleTimeoutSec = 1800 // default 30 minutes
	}
	if daemonScript == "" {
		daemonScript = "scripts/qa-daemon.js"
	}
	return &Manager{
		workers:         make(map[string]*WorkerProcess),
		daemonScript:    daemonScript,
		socketDir:       socketDir,
		idleTimeout:     idleTimeoutSec,
		distDir:         distDir,
		maxWorkers:      defaultQAMaxActiveWorkers,
		nodeMaxOldSpace: defaultQANodeMaxOldSpaceMB,
	}
}

func findDaemonScript(customPath string) string {
	if customPath != "" && filepath.IsAbs(customPath) {
		if _, err := os.Stat(customPath); err == nil {
			return customPath
		}
	}
	if env := os.Getenv("OPENWIKI_QA_DAEMON_SCRIPT"); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env
		}
	}

	cwd, _ := os.Getwd()
	exe, _ := os.Executable()
	exeDir := filepath.Dir(exe)

	candidates := []string{
		customPath,
		filepath.Join(cwd, customPath),
		filepath.Join(cwd, "scripts", "qa-daemon.js"),
		filepath.Join(cwd, "deploy", "unit1-orchestrator", "scripts", "qa-daemon.js"),
		filepath.Join(cwd, "..", "unit1-orchestrator", "scripts", "qa-daemon.js"),
		filepath.Join(cwd, "..", "deploy", "unit1-orchestrator", "scripts", "qa-daemon.js"),
		filepath.Join(cwd, "..", "..", "deploy", "unit1-orchestrator", "scripts", "qa-daemon.js"),
		filepath.Join(exeDir, "scripts", "qa-daemon.js"),
		filepath.Join(exeDir, "..", "scripts", "qa-daemon.js"),
		"/app/scripts/qa-daemon.js",
	}

	for _, c := range candidates {
		if c == "" {
			continue
		}
		if abs, err := filepath.Abs(c); err == nil {
			if _, err := os.Stat(abs); err == nil {
				return abs
			}
		}
	}
	return customPath
}

func findNodeBinary() string {
	candidates := []string{
		"/opt/openwiki/node22/bin/node",
		"/usr/local/bin/node",
		"/opt/homebrew/bin/node",
		"/usr/bin/node",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	if path, err := exec.LookPath("node"); err == nil {
		return path
	}
	return "node"
}

// resolveQAHomesRootDir locates the .qa_homes directory sibling to the current .openwiki directory.
func resolveQAHomesRootDir() (string, string) {
	baseOpenwiki := os.Getenv("OPENWIKI_CONFIG_DIR")
	if baseOpenwiki == "" {
		baseOpenwiki = os.Getenv("OPENWIKI_HOME")
	}
	if baseOpenwiki == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			baseOpenwiki = filepath.Join(home, ".openwiki")
		}
	}
	if baseOpenwiki == "" {
		baseOpenwiki = ".openwiki"
	}
	baseOpenwiki = filepath.Clean(baseOpenwiki)

	var parentDir string
	if filepath.Base(baseOpenwiki) == ".openwiki" {
		parentDir = filepath.Dir(baseOpenwiki)
	} else {
		parentDir = baseOpenwiki
	}
	return filepath.Join(parentDir, ".qa_homes"), baseOpenwiki
}

// prepareWorkerHomeDir creates an isolated OPENWIKI_HOME directory for a QA worker
// under <sibling>/.qa_homes/<category>/<id> and syncs the base .env file if present.
func prepareWorkerHomeDir(category, id string) (string, error) {
	qaHomesRoot, baseOpenwiki := resolveQAHomesRootDir()
	cleanID := filepath.Clean(strings.TrimPrefix(id, "/"))
	if cleanID == "." || cleanID == "" || strings.HasPrefix(cleanID, "..") {
		cleanID = "default"
	}
	workerHome := filepath.Join(qaHomesRoot, category, cleanID)
	if err := os.MkdirAll(workerHome, 0o700); err != nil {
		return "", err
	}
	if baseOpenwiki != "" {
		srcEnv := filepath.Join(baseOpenwiki, ".env")
		if envData, err := os.ReadFile(srcEnv); err == nil {
			_ = os.WriteFile(filepath.Join(workerHome, ".env"), envData, 0o600)
		}
		srcRegistry := filepath.Join(baseOpenwiki, "wiki-workspaces.json")
		if regData, err := os.ReadFile(srcRegistry); err == nil {
			_ = os.WriteFile(filepath.Join(workerHome, "wiki-workspaces.json"), regData, 0o600)
		}
	}
	return workerHome, nil
}

func upsertWorkerEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func setWorkerEnvIfUnset(env []string, key, value string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			if strings.TrimSpace(strings.TrimPrefix(e, prefix)) == "" {
				env[i] = prefix + value
			}
			return env
		}
	}
	return append(env, prefix+value)
}

func appendWorkerNodeOptions(env []string, flags ...string) []string {
	existing := ""
	for _, e := range env {
		if strings.HasPrefix(e, "NODE_OPTIONS=") {
			existing = strings.TrimSpace(strings.TrimPrefix(e, "NODE_OPTIONS="))
			break
		}
	}
	parts := make([]string, 0, len(flags)+1)
	if existing != "" {
		parts = append(parts, existing)
	}
	for _, flag := range flags {
		flag = strings.TrimSpace(flag)
		if flag == "" {
			continue
		}
		if strings.HasPrefix(flag, "--max-old-space-size=") && strings.Contains(existing, "--max-old-space-size=") {
			continue
		}
		if !strings.Contains(existing, flag) {
			parts = append(parts, flag)
		}
	}
	if len(parts) == 0 {
		return env
	}
	return upsertWorkerEnv(env, "NODE_OPTIONS", strings.Join(parts, " "))
}

func buildWorkerEnv(distDir, workerHome string) []string {
	return buildWorkerEnvWithOptions(distDir, workerHome, defaultQANodeMaxOldSpaceMB, "", "")
}

func buildWorkerEnvWithOptions(distDir, workerHome string, maxOldSpaceMB int, llmBaseURL, openwikiModel string) []string {
	env := os.Environ()
	hasPath := false
	for i, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			env[i] = "PATH=/opt/openwiki/node22/bin:" + strings.TrimPrefix(e, "PATH=") + ":/usr/local/bin:/opt/homebrew/bin"
			hasPath = true
			break
		}
	}
	if !hasPath {
		env = append(env, "PATH=/opt/openwiki/node22/bin:/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin")
	}
	if distDir != "" {
		env = upsertWorkerEnv(env, "OPENWIKI_DIST_DIR", distDir)
	}
	if workerHome != "" {
		env = upsertWorkerEnv(env, "OPENWIKI_HOME", workerHome)
		env = upsertWorkerEnv(env, "OPENWIKI_CONFIG_DIR", workerHome)
	}
	if maxOldSpaceMB > 0 {
		env = appendWorkerNodeOptions(env, fmt.Sprintf("--max-old-space-size=%d", maxOldSpaceMB))
	}
	if openwikiModel != "" {
		env = setWorkerEnvIfUnset(env, "OPENWIKI_MODEL_ID", openwikiModel)
	}
	if llmBaseURL != "" {
		env = upsertWorkerEnv(env, "OPENAI_BASE_URL", llmBaseURL)
		env = upsertWorkerEnv(env, "OPENAI_COMPATIBLE_BASE_URL", llmBaseURL)
		env = setWorkerEnvIfUnset(env, "OPENWIKI_PROVIDER", "openai-compatible")
		env = setWorkerEnvIfUnset(env, "OPENWIKI_OPENAI_COMPATIBLE_STREAMING", "true")
	}
	env = setWorkerEnvIfUnset(env, "OPENWIKI_TELEMETRY_DISABLED", "1")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_SUMMARY_TRIGGER_TOKENS", "75000")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_SUMMARY_KEEP_TOKENS", "15000")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_RECURSION_LIMIT", "200")
	env = setWorkerEnvIfUnset(env, "OPENWIKI_SCAN_EXCLUDE_DIRS", defaultQAScanExcludeDirs)
	return env
}

// evictLRUIfNeededLocked frees one slot by terminating the least-recently-used idle worker.
// Caller must hold m.mu.
func (m *Manager) evictLRUIfNeededLocked() error {
	if m.maxWorkers <= 0 {
		return nil
	}
	for k, wp := range m.workers {
		if !m.isWorkerAlive(wp) {
			m.cleanupWorker(wp)
			delete(m.workers, k)
		}
	}
	for len(m.workers) >= m.maxWorkers {
		var victimKey string
		var victim *WorkerProcess
		for k, wp := range m.workers {
			if wp.InFlight > 0 {
				continue
			}
			if victim == nil || wp.LastUsedAt.Before(victim.LastUsedAt) {
				victimKey = k
				victim = wp
			}
		}
		if victim == nil {
			return fmt.Errorf("qa worker capacity full (%d/%d workers currently busy); please retry shortly", len(m.workers), m.maxWorkers)
		}
		log.Printf("[QA-Manager] LRU evicting idle worker %s (last_used=%s)", victimKey, victim.LastUsedAt.Format(time.RFC3339))
		m.cleanupWorker(victim)
		delete(m.workers, victimKey)
	}
	return nil
}

func (m *Manager) acquireWorker(ctx context.Context, repo *db.Repo) (*WorkerProcess, error) {
	return m.getOrStartWorker(ctx, repo)
}

func (m *Manager) acquireProjectWorker(ctx context.Context, proj *db.Project) (*WorkerProcess, error) {
	return m.getOrStartProjectWorker(ctx, proj)
}

func (m *Manager) releaseWorker(wp *WorkerProcess) {
	if wp == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if wp.InFlight > 0 {
		wp.InFlight--
	}
	wp.LastUsedAt = time.Now()
}

// getOrStartWorker returns an active, healthy worker for repo, or launches a new one.
func (m *Manager) getOrStartWorker(ctx context.Context, repo *db.Repo) (*WorkerProcess, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	// Check if existing worker is still running and healthy
	if wp, ok := m.workers[repo.ID]; ok {
		if m.isWorkerAlive(wp) {
			wp.InFlight++
			wp.LastUsedAt = now
			return wp, nil
		}
		// Worker is dead or unhealthy, clean up
		m.cleanupWorker(wp)
		delete(m.workers, repo.ID)
	}

	if err := m.evictLRUIfNeededLocked(); err != nil {
		return nil, err
	}

	if m.transport != nil {
		wp := &WorkerProcess{
			RepoID:     repo.ID,
			SocketPath: BuildSocketPath(m.socketDir, "mock", repo.ID),
			CreatedAt:  now,
			LastUsedAt: now,
			InFlight:   1,
		}
		m.workers[repo.ID] = wp
		return wp, nil
	}

	// Ensure repository directory exists
	if repo.LocalPath != "" {
		if _, err := os.Stat(repo.LocalPath); os.IsNotExist(err) {
			_ = os.MkdirAll(repo.LocalPath, 0o755)
		}
	}

	// Create and start new worker
	socketPath := BuildSocketPath(m.socketDir, "openwiki-qa", repo.ID)
	_ = os.MkdirAll(filepath.Dir(socketPath), 0o755)
	_ = os.Remove(socketPath) // Clean up stale socket if any

	// Locate daemon script and node binary
	scriptPath := findDaemonScript(m.daemonScript)
	nodeBin := findNodeBinary()

	args := []string{
		scriptPath,
		fmt.Sprintf("--socket=%s", socketPath),
		fmt.Sprintf("--ttl=%d", m.idleTimeout),
		fmt.Sprintf("--repo-dir=%s", repo.LocalPath),
	}

	cmd := exec.Command(nodeBin, args...)
	if repo.LocalPath != "" {
		cmd.Dir = repo.LocalPath
	}

	workerHome, err := prepareWorkerHomeDir("repos", repo.ID)
	if err != nil {
		log.Printf("[QA-Manager] Warning: failed to prepare isolated QA home for repo %s: %v", repo.ID, err)
	}
	cmd.Env = buildWorkerEnvWithOptions(m.distDir, workerHome, m.nodeMaxOldSpace, m.llmBaseURL, m.openwikiModel)

	// Capture stderr for debugging
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	cmd.Stdout = os.Stdout

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to start qa daemon for repo %s: %w (stderr: %s)", repo.ID, err, stderrBuf.String())
	}

	wp := &WorkerProcess{
		RepoID:     repo.ID,
		SocketPath: socketPath,
		Cmd:        cmd,
		CreatedAt:  now,
		LastUsedAt: now,
		InFlight:   1,
	}

	// Wait for UDS to become available (cold boot of large ESM modules can take 6-8s)
	if err := waitForSocket(ctx, cmd, socketPath, &stderrBuf); err != nil {
		return nil, err
	}

	m.workers[repo.ID] = wp
	log.Printf("[QA-Manager] Spawned QA Daemon for repo %s (PID: %d, Socket: %s)", repo.ID, cmd.Process.Pid, socketPath)
	return wp, nil
}

func waitForSocket(ctx context.Context, cmd *exec.Cmd, socketPath string, stderrBuf fmt.Stringer) error {
	readyTimeout := time.After(20 * time.Second)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			_ = os.Remove(socketPath)
			return ctx.Err()
		case <-readyTimeout:
			_ = cmd.Process.Kill()
			_ = os.Remove(socketPath)
			errDetails := ""
			if stderrBuf != nil {
				errDetails = fmt.Sprintf(" (stderr: %s)", stderrBuf.String())
			}
			return fmt.Errorf("timeout waiting for qa daemon UDS %s to become ready%s", socketPath, errDetails)
		case <-ticker.C:
			conn, dialErr := net.DialTimeout("unix", socketPath, 100*time.Millisecond)
			if dialErr == nil {
				_ = conn.Close()
				return nil
			}
		}
	}
}

func (m *Manager) isWorkerAlive(wp *WorkerProcess) bool {
	if m.transport != nil {
		return true
	}
	if wp.Cmd == nil || wp.Cmd.Process == nil {
		return false
	}
	// Check if process is still alive (POSIX signal 0; note os.Signal(nil) always fails on Linux)
	if err := wp.Cmd.Process.Signal(syscall.Signal(0)); err != nil {
		return false
	}
	// Verify socket can be dialed
	conn, err := net.DialTimeout("unix", wp.SocketPath, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (m *Manager) cleanupWorker(wp *WorkerProcess) {
	if wp.Cmd != nil && wp.Cmd.Process != nil {
		_ = wp.Cmd.Process.Kill()
		_ = wp.Cmd.Wait()
	}
	_ = os.Remove(wp.SocketPath)
}

// Evict terminates and removes any active QA worker daemon for the given repository.
func (m *Manager) Evict(repoID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if wp, exists := m.workers[repoID]; exists {
		m.cleanupWorker(wp)
		delete(m.workers, repoID)
		log.Printf("[QA-Manager] Evicted worker daemon for repo %s", repoID)
	}
}

// ChatPayload represents the request JSON payload sent to the Worker.
type ChatPayload struct {
	Question  string `json:"question"`
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id,omitempty"`
	ThreadID  string `json:"thread_id,omitempty"`
	Language  string `json:"language,omitempty"`
}

// StreamChat forwards chat question to the repository's dedicated worker daemon.
func (m *Manager) StreamChat(ctx context.Context, repo *db.Repo, userID string, sessionID string, question string, outWriter io.Writer) error {
	var wp *WorkerProcess
	var err error

	// Attempt up to 2 times (in case worker died right as request arrived)
	for attempt := 0; attempt < 2; attempt++ {
		wp, err = m.acquireWorker(ctx, repo)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		errMsg := fmt.Sprintf("failed to acquire worker daemon: %v", err)
		if outWriter != nil {
			fmt.Fprintf(outWriter, "event: error\ndata: [Error: %s]\n\n", errMsg)
		}
		_ = db.RecordQASession(sessionID, repo.ID, userID, question, "Error: "+errMsg)
		return fmt.Errorf("%s", errMsg)
	}
	defer m.releaseWorker(wp)

	// Create HTTP client over Unix Domain Socket or mock transport
	var client *http.Client
	if m.transport != nil {
		client = &http.Client{
			Transport: m.transport,
		}
	} else {
		client = &http.Client{
			Transport: &http.Transport{
				DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
					return net.Dial("unix", wp.SocketPath)
				},
			},
		}
	}

	threadID := sessionID
	if threadID != "" {
		threadID = fmt.Sprintf("openwiki-%s-%s", repo.ID, sessionID)
	}

	payloadBytes, _ := json.Marshal(ChatPayload{
		Question:  question,
		UserID:    userID,
		SessionID: sessionID,
		ThreadID:  threadID,
		Language:  "zh-CN",
	})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/chat", bytes.NewReader(payloadBytes))
	if err != nil {
		return fmt.Errorf("create chat request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(httpReq)
	if err != nil {
		// Connection failed - possibly worker exited; clean up worker and record error
		m.mu.Lock()
		m.cleanupWorker(wp)
		delete(m.workers, repo.ID)
		m.mu.Unlock()

		errMsg := fmt.Sprintf("worker communication error: %v", err)
		if outWriter != nil {
			fmt.Fprintf(outWriter, "event: error\ndata: [Error: %s]\n\n", errMsg)
		}
		_ = db.RecordQASession(sessionID, repo.ID, userID, question, "Error: "+errMsg)
		return fmt.Errorf("%s", errMsg)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		errMsg := fmt.Sprintf("worker returned HTTP %d: %s", resp.StatusCode, string(body))
		if outWriter != nil {
			fmt.Fprintf(outWriter, "event: error\ndata: [Error: %s]\n\n", errMsg)
		}
		_ = db.RecordQASession(sessionID, repo.ID, userID, question, "Error: "+errMsg)
		return fmt.Errorf("%s", errMsg)
	}

	// Stream response line by line to outWriter while aggregating the full answer
	scanner := bufio.NewScanner(resp.Body)
	var fullAnswer strings.Builder
	flusher, hasFlusher := outWriter.(interface{ Flush() })

	for scanner.Scan() {
		line := scanner.Text()

		// Parse SSE data to aggregate answer for session record
		if strings.HasPrefix(line, "data: ") {
			dataContent := strings.TrimPrefix(line, "data: ")
			var parsed struct {
				Text       string `json:"text"`
				FullAnswer string `json:"fullAnswer"`
				Error      string `json:"error"`
			}
			if err := json.Unmarshal([]byte(dataContent), &parsed); err == nil {
				if parsed.FullAnswer != "" {
					fullAnswer.Reset()
					fullAnswer.WriteString(parsed.FullAnswer)
				} else if parsed.Text != "" {
					fullAnswer.WriteString(parsed.Text)
				} else if parsed.Error != "" && fullAnswer.Len() == 0 {
					fullAnswer.WriteString("Error: " + parsed.Error)
				}
			} else {
				// Plaintext fallback
				fullAnswer.WriteString(dataContent)
			}
		}

		if outWriter != nil {
			fmt.Fprintf(outWriter, "%s\n", line)
			if hasFlusher {
				flusher.Flush()
			}
		}
	}

	if err := scanner.Err(); err != nil && err != io.EOF {
		return fmt.Errorf("error reading stream from worker: %w", err)
	}

	// Ensure trailing newline for standard SSE block termination
	if outWriter != nil {
		fmt.Fprintf(outWriter, "\n")
		if hasFlusher {
			flusher.Flush()
		}
	}

	answerText := fullAnswer.String()
	if answerText == "" {
		answerText = "[Completed]"
	}

	// Record QA session in SQLite database
	if err := db.RecordQASession(sessionID, repo.ID, userID, question, answerText); err != nil {
		log.Printf("[QA-Manager] Warning: failed to record QA session: %v", err)
	}

	return nil
}

// getOrStartProjectWorker returns an active, healthy worker for a virtual project workspace.
func (m *Manager) getOrStartProjectWorker(ctx context.Context, proj *db.Project) (*WorkerProcess, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	workerKey := "proj:" + proj.ID

	if wp, ok := m.workers[workerKey]; ok {
		if m.isWorkerAlive(wp) {
			wp.InFlight++
			wp.LastUsedAt = now
			return wp, nil
		}
		m.cleanupWorker(wp)
		delete(m.workers, workerKey)
	}

	if err := m.evictLRUIfNeededLocked(); err != nil {
		return nil, err
	}

	if m.transport != nil {
		wp := &WorkerProcess{
			RepoID:     workerKey,
			SocketPath: BuildSocketPath(m.socketDir, "mock-proj", proj.ID),
			CreatedAt:  now,
			LastUsedAt: now,
			InFlight:   1,
		}
		m.workers[workerKey] = wp
		return wp, nil
	}

	if proj.LocalPath != "" {
		if _, err := os.Stat(proj.LocalPath); os.IsNotExist(err) {
			_ = os.MkdirAll(proj.LocalPath, 0o755)
		}
	}

	socketPath := BuildSocketPath(m.socketDir, "openwiki-qa-proj", proj.ID)
	_ = os.MkdirAll(filepath.Dir(socketPath), 0o755)
	_ = os.Remove(socketPath)

	scriptPath := findDaemonScript(m.daemonScript)
	nodeBin := findNodeBinary()

	args := []string{
		scriptPath,
		fmt.Sprintf("--socket=%s", socketPath),
		fmt.Sprintf("--ttl=%d", m.idleTimeout),
		fmt.Sprintf("--repo-dir=%s", proj.LocalPath),
	}

	cmd := exec.Command(nodeBin, args...)
	if proj.LocalPath != "" {
		cmd.Dir = proj.LocalPath
	}

	workerHome, err := prepareWorkerHomeDir("projects", proj.ID)
	if err != nil {
		log.Printf("[QA-Manager] Warning: failed to prepare isolated QA home for project %s: %v", proj.ID, err)
	}
	cmd.Env = buildWorkerEnvWithOptions(m.distDir, workerHome, m.nodeMaxOldSpace, m.llmBaseURL, m.openwikiModel)

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	cmd.Stdout = os.Stdout

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start project qa daemon for %s: %w (stderr: %s)", proj.ID, err, stderrBuf.String())
	}

	wp := &WorkerProcess{
		RepoID:     workerKey,
		SocketPath: socketPath,
		Cmd:        cmd,
		CreatedAt:  now,
		LastUsedAt: now,
		InFlight:   1,
	}
	m.workers[workerKey] = wp

	if err := waitForSocket(ctx, cmd, socketPath, &stderrBuf); err != nil {
		m.cleanupWorker(wp)
		delete(m.workers, workerKey)
		return nil, fmt.Errorf("project qa daemon socket not ready: %w", err)
	}

	log.Printf("[QA-Manager] Spawned QA Daemon for project %s (PID: %d, Socket: %s)", proj.ID, cmd.Process.Pid, socketPath)
	return wp, nil
}

// StreamProjectChat forwards chat question to the project workspace dedicated worker daemon.
func (m *Manager) StreamProjectChat(ctx context.Context, proj *db.Project, userID string, sessionID string, question string, outWriter io.Writer) error {
	var wp *WorkerProcess
	var err error

	for attempt := 0; attempt < 2; attempt++ {
		wp, err = m.acquireProjectWorker(ctx, proj)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		errMsg := fmt.Sprintf("failed to acquire project worker daemon: %v", err)
		if outWriter != nil {
			fmt.Fprintf(outWriter, "event: error\ndata: [Error: %s]\n\n", errMsg)
		}
		_ = db.RecordProjectQASession(sessionID, proj.ID, userID, question, "Error: "+errMsg)
		return fmt.Errorf("%s", errMsg)
	}
	defer m.releaseWorker(wp)

	var client *http.Client
	if m.transport != nil {
		client = &http.Client{
			Transport: m.transport,
		}
	} else {
		client = &http.Client{
			Transport: &http.Transport{
				DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
					return net.Dial("unix", wp.SocketPath)
				},
			},
		}
	}

	threadID := sessionID
	if threadID != "" {
		threadID = fmt.Sprintf("openwiki-proj-%s-%s", proj.ID, sessionID)
	}

	payloadBytes, _ := json.Marshal(ChatPayload{
		Question:  question,
		UserID:    userID,
		SessionID: sessionID,
		ThreadID:  threadID,
		Language:  "zh-CN",
	})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/chat", bytes.NewReader(payloadBytes))
	if err != nil {
		return fmt.Errorf("create chat request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(httpReq)
	if err != nil {
		workerKey := "proj:" + proj.ID
		m.mu.Lock()
		m.cleanupWorker(wp)
		delete(m.workers, workerKey)
		m.mu.Unlock()

		errMsg := fmt.Sprintf("project worker communication error: %v", err)
		if outWriter != nil {
			fmt.Fprintf(outWriter, "event: error\ndata: [Error: %s]\n\n", errMsg)
		}
		_ = db.RecordProjectQASession(sessionID, proj.ID, userID, question, "Error: "+errMsg)
		return fmt.Errorf("%s", errMsg)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		errMsg := fmt.Sprintf("project worker returned HTTP %d: %s", resp.StatusCode, string(body))
		if outWriter != nil {
			fmt.Fprintf(outWriter, "event: error\ndata: [Error: %s]\n\n", errMsg)
		}
		_ = db.RecordProjectQASession(sessionID, proj.ID, userID, question, "Error: "+errMsg)
		return fmt.Errorf("%s", errMsg)
	}

	scanner := bufio.NewScanner(resp.Body)
	var fullAnswer strings.Builder
	flusher, hasFlusher := outWriter.(interface{ Flush() })

	for scanner.Scan() {
		line := scanner.Text()

		if strings.HasPrefix(line, "data: ") {
			dataContent := strings.TrimPrefix(line, "data: ")
			var deltaPayload struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(dataContent), &deltaPayload); err == nil && deltaPayload.Text != "" {
				fullAnswer.WriteString(deltaPayload.Text)
			}
		}

		if outWriter != nil {
			fmt.Fprintf(outWriter, "%s\n", line)
			if hasFlusher {
				flusher.Flush()
			}
		}
	}

	if err := scanner.Err(); err != nil && err != io.EOF {
		return fmt.Errorf("error reading stream from project worker: %w", err)
	}

	if outWriter != nil {
		fmt.Fprintf(outWriter, "\n")
		if hasFlusher {
			flusher.Flush()
		}
	}

	answerText := fullAnswer.String()
	if answerText == "" {
		answerText = "[Completed]"
	}

	if err := db.RecordProjectQASession(sessionID, proj.ID, userID, question, answerText); err != nil {
		log.Printf("[QA-Manager] Warning: failed to record project QA session: %v", err)
	}

	return nil
}

// Close gracefully terminates all running workers.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, wp := range m.workers {
		m.cleanupWorker(wp)
		delete(m.workers, id)
	}
}
