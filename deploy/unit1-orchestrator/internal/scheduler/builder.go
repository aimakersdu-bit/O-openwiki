package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

// BuildMode specifies the execution granularity for building a repository wiki.
type BuildMode string

const (
	// BuildModeFull performs code diff checks, init/update LLM wiki generation, knowledge ingestion, and static graph export.
	BuildModeFull BuildMode = "full"
	// BuildModeKnowledgeOnly skips heavy LLM code scans (init/update) and only ingests custom knowledge & exports static visualizer assets.
	BuildModeKnowledgeOnly BuildMode = "knowledge-only"
)

// Builder handles the openwiki update and static export process for a single repo.
type Builder struct {
	mu              sync.RWMutex
	OpenwikiCLI     string // path to openwiki CLI
	OpenwikiDistDir string // path to openwiki dist/ directory (for visualize assets)
	VendorAssetsDir string // path to pre-downloaded vendor/ assets
	StaticOutputDir string // base output dir (e.g. /var/www/openwiki-static)
	DefaultLanguage string // default language tag for init/update (e.g. "zh-CN")
	LLMBaseURL      string // optional base URL for internal LLM proxy
	LLMTimeoutSec   int    // configured per-request LLM timeout in seconds (default 600)
	OpenwikiModel   string // configured default model id (e.g. "glm-5.2")

	buildTimeoutSec int  // hard cap per openwiki CLI invocation (0 = unlimited)
	buildTimeoutSet bool // whether buildTimeoutSec was explicitly configured

	skeletonFirst     bool // order quickstart & shallow framework pages first
	skeletonFirstSet  bool
	pageTimeoutSec    int // per-page timeout in seconds (default 600)
	pageTimeoutSet    bool
	runSoftBudgetSec  int // soft run budget in seconds (0 = auto 75% of buildTimeoutSec)
	runSoftBudgetSet  bool
	maxPagesPerRun    int // optional cap on pages per run (0 = unlimited)
	maxPagesPerRunSet bool

	humanStaticMaterializer func(repoID, wikiDir string) (int, error)
}

// SetHumanStaticMaterializer registers a callback that rematerializes DB-backed human_static pages
// into <wikiDir>/knowledge/ during Step 0.5 (protecting them from --init wipes).
func (b *Builder) SetHumanStaticMaterializer(fn func(repoID, wikiDir string) (int, error)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.humanStaticMaterializer = fn
}

// NewBuilder creates a new Builder instance.
func NewBuilder(cli, vendorDir, distDir, outputDir string, defaultLang ...string) *Builder {
	if cli == "" {
		cli = "openwiki"
	}
	if outputDir == "" {
		outputDir = "/var/www/openwiki-static"
	}
	lang := "zh-CN"
	if len(defaultLang) > 0 && defaultLang[0] != "" {
		lang = defaultLang[0]
	}
	return &Builder{
		OpenwikiCLI:     cli,
		VendorAssetsDir: vendorDir,
		OpenwikiDistDir: distDir,
		StaticOutputDir: outputDir,
		DefaultLanguage: lang,
		LLMTimeoutSec:   600,
		skeletonFirst:   true,
		pageTimeoutSec:  600,
	}
}

// SetProgressiveGuardrails hot-updates skeleton-first and per-page/run budget settings for subsequent builds.
func (b *Builder) SetProgressiveGuardrails(skeletonFirst bool, pageTimeoutSec, runSoftBudgetSec, maxPagesPerRun int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.skeletonFirst = skeletonFirst
	b.skeletonFirstSet = true
	if pageTimeoutSec >= 0 {
		b.pageTimeoutSec = pageTimeoutSec
		b.pageTimeoutSet = true
	}
	if runSoftBudgetSec >= 0 {
		b.runSoftBudgetSec = runSoftBudgetSec
		b.runSoftBudgetSet = true
	}
	if maxPagesPerRun >= 0 {
		b.maxPagesPerRun = maxPagesPerRun
		b.maxPagesPerRunSet = true
	}
}

// GetProgressiveGuardrails returns the effective progressive build guardrail settings.
func (b *Builder) GetProgressiveGuardrails() (skeletonFirst bool, pageTimeoutSec, runSoftBudgetSec, maxPagesPerRun int) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	skeletonFirst = true
	if b.skeletonFirstSet {
		skeletonFirst = b.skeletonFirst
	}
	pageTimeoutSec = 600
	if b.pageTimeoutSet {
		pageTimeoutSec = b.pageTimeoutSec
	}
	runSoftBudgetSec = b.runSoftBudgetSec
	maxPagesPerRun = b.maxPagesPerRun
	return skeletonFirst, pageTimeoutSec, runSoftBudgetSec, maxPagesPerRun
}

// SetLLMBaseURL sets the base URL for internal LLM gateway forwarding.
func (b *Builder) SetLLMBaseURL(url string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.LLMBaseURL = url
}

// SetLLMTimeoutSec updates the LLM request timeout propagated to openwiki CLI subprocesses.
func (b *Builder) SetLLMTimeoutSec(sec int) {
	if sec <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.LLMTimeoutSec = sec
}

// GetLLMTimeoutSec returns the configured LLM request timeout in seconds (default 600).
func (b *Builder) GetLLMTimeoutSec() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.LLMTimeoutSec <= 0 {
		return 600
	}
	return b.LLMTimeoutSec
}

// BuildResult holds the outcome of a build.
type BuildResult struct {
	Success       bool
	Partial       bool // true when framework docs were published while detail subpages were deferred to nightly update
	Log           string
	Error         string
	GitHead       string
	BuildKind     string
	PagesUpdated  int
	PagesDeferred int
	IsNoop        bool
}

// BuildRepo runs the full build pipeline for a single repository:
//  1. openwiki code --update --print --language zh-CN (incremental wiki generation)
//  2. Export graph.json via buildGraph()
//  3. Copy visualizer frontend assets (PAGE HTML + client.js + client-lib.js)
//  4. Copy pre-downloaded vendor/ libraries for intranet offline use
//
// logStep prints to console log and appends to in-memory log buffer, triggering onProgress if provided.
func (b *Builder) logStep(repoID, msg string, logBuf *strings.Builder, onProgress ...func(string)) {
	log.Printf("[build][%s] %s", repoID, msg)
	logBuf.WriteString(msg)
	if !strings.HasSuffix(msg, "\n") {
		logBuf.WriteString("\n")
	}
	if len(onProgress) > 0 && onProgress[0] != nil {
		onProgress[0](logBuf.String())
	}
}

// createOpenWikiCmd constructs an exec.Cmd with enriched PATH and OPENWIKI_HOME environment.
func (b *Builder) createOpenWikiCmd(repoPath string, args ...string) *exec.Cmd {
	return b.createOpenWikiCmdWithBuildID(0, repoPath, args...)
}

// createOpenWikiCmdWithBuildID constructs an exec.Cmd with LLM proxy environment variables and build attribution.
func (b *Builder) createOpenWikiCmdWithBuildID(buildID int64, repoPath string, args ...string) *exec.Cmd {
	return b.createOpenWikiCmdWithHome(buildID, "", repoPath, args...)
}

// createOpenWikiCmdWithHome constructs an exec.Cmd with LLM proxy environment variables, build attribution, and isolated task OPENWIKI_HOME.
func (b *Builder) createOpenWikiCmdWithHome(buildID int64, taskHomeDir, repoPath string, args ...string) *exec.Cmd {
	cli := b.OpenwikiCLI
	if cli == "" {
		cli = "openwiki"
	}

	var cmd *exec.Cmd

	// If cli is not absolute, attempt to locate openwiki binary or fall back to node dist/cli/cli.js
	if !filepath.IsAbs(cli) {
		searchPaths := []string{
			"/usr/local/bin/openwiki",
			"/opt/homebrew/bin/openwiki",
			filepath.Join(os.Getenv("HOME"), ".openwiki", "bin", "openwiki"),
		}
		found := false
		for _, p := range searchPaths {
			if _, err := os.Stat(p); err == nil {
				cli = p
				found = true
				break
			}
		}

		if !found {
			// Fallback to node dist/cli/cli.js if distDir is known
			cliJS := ""
			if b.OpenwikiDistDir != "" {
				cliJS = filepath.Join(b.OpenwikiDistDir, "cli", "cli.js")
			}
			if cliJS != "" {
				if _, err := os.Stat(cliJS); err == nil {
					cmd = exec.Command("node", append([]string{cliJS}, args...)...)
				}
			}
		}
	}

	if cmd == nil {
		cmd = exec.Command(cli, args...)
	}

	cmd.Dir = repoPath

	// Environment setup
	env := os.Environ()
	// Prepend the openwiki CLI's directory to PATH so that `#!/usr/bin/env node`
	// resolves to the correct Node version bundled with the CLI.
	cliDir := ""
	if b.OpenwikiCLI != "" {
		cliDir = filepath.Dir(b.OpenwikiCLI)
	}
	hasPath := false
	for i, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			extra := "/usr/local/bin:/opt/homebrew/bin"
			if cliDir != "" {
				env[i] = "PATH=" + cliDir + ":" + strings.TrimPrefix(e, "PATH=") + ":" + extra
			} else {
				env[i] = e + ":" + extra
			}
			hasPath = true
			break
		}
	}
	if !hasPath {
		base := "/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin"
		if cliDir != "" {
			env = append(env, "PATH="+cliDir+":"+base)
		} else {
			env = append(env, "PATH="+base)
		}
	}
	if b.OpenwikiDistDir != "" {
		env = append(env, fmt.Sprintf("OPENWIKI_DIST_DIR=%s", b.OpenwikiDistDir))
	}

	// Task-isolated OPENWIKI_HOME & OPENWIKI_CONFIG_DIR prevents concurrent SQLite lock contention
	if taskHomeDir != "" {
		env = upsertEnv(env, "OPENWIKI_HOME", taskHomeDir)
		env = upsertEnv(env, "OPENWIKI_CONFIG_DIR", taskHomeDir)
	} else if os.Getenv("OPENWIKI_HOME") == "" && os.Getenv("OPENWIKI_CONFIG_DIR") == "" {
		home, _ := os.UserHomeDir()
		if home != "" {
			defaultHome := filepath.Join(home, ".openwiki")
			env = append(env, fmt.Sprintf("OPENWIKI_HOME=%s", defaultHome))
			env = append(env, fmt.Sprintf("OPENWIKI_CONFIG_DIR=%s", defaultHome))
		}
	}

	// Inject Node v22 ESM json import shim & require polyfill via NODE_OPTIONS if loader file exists
	shimCandidates := []string{
		filepath.Join(filepath.Dir(b.OpenwikiDistDir), "deploy", "unit1-orchestrator", "scripts", "json-import-shim.mjs"),
		"/Users/bigc/openwiki/deploy/unit1-orchestrator/scripts/json-import-shim.mjs",
	}
	for _, shim := range shimCandidates {
		if _, err := os.Stat(shim); err == nil {
			env = appendNodeOptions(env, fmt.Sprintf("--import=%s", shim), fmt.Sprintf("--experimental-loader=%s", shim))
			break
		}
	}
	if maxOldSpaceMB := resolveNodeMaxOldSpaceMB(); maxOldSpaceMB > 0 {
		env = appendNodeOptions(env, fmt.Sprintf("--max-old-space-size=%d", maxOldSpaceMB))
	}

	// LLM Proxy & Timeout Environment Injection
	b.mu.RLock()
	llmBaseURL := b.LLMBaseURL
	llmTimeoutSec := b.LLMTimeoutSec
	openwikiModel := b.OpenwikiModel
	b.mu.RUnlock()
	if llmTimeoutSec <= 0 {
		llmTimeoutSec = 600
	}

	if openwikiModel != "" {
		env = setEnvIfUnset(env, "OPENWIKI_MODEL_ID", openwikiModel)
	}

	if llmBaseURL != "" {
		baseURL := strings.TrimSuffix(llmBaseURL, "/")
		if buildID > 0 {
			baseURL = fmt.Sprintf("%s/build/%d", baseURL, buildID)
		}
		env = upsertEnv(env, "OPENAI_BASE_URL", baseURL)
		env = upsertEnv(env, "OPENAI_COMPATIBLE_BASE_URL", baseURL)

		// When routing through LLMProxy, default to standard OpenAI-compatible gateway (/v1/chat/completions)
		env = setEnvIfUnset(env, "OPENWIKI_PROVIDER", "openai-compatible")
		env = setEnvIfUnset(env, "OPENWIKI_OPENAI_COMPATIBLE_STREAMING", "true")

		// When routing through LLMProxy, give the outer CLI client more headroom than
		// a single proxy attempt timeout so proxy retries/backoff complete without racing,
		// and keep inner CLI retries minimal unless explicitly overridden by the user.
		cliTimeoutSec := llmTimeoutSec*2 + 120
		env = upsertEnv(env, "OPENWIKI_LLM_TIMEOUT_SEC", fmt.Sprintf("%d", cliTimeoutSec))
		env = setEnvIfUnset(env, "OPENWIKI_PROVIDER_RETRY_ATTEMPTS", "1")
	} else {
		env = upsertEnv(env, "OPENWIKI_LLM_TIMEOUT_SEC", fmt.Sprintf("%d", llmTimeoutSec))
	}
	if buildID > 0 {
		keyVal := fmt.Sprintf("ow-build-%d", buildID)
		env = upsertEnv(env, "OPENAI_API_KEY", keyVal)
		env = upsertEnv(env, "OPENAI_COMPATIBLE_API_KEY", keyVal)
	} else if llmBaseURL != "" {
		// Provide placeholder credentials for buildID == 0 so CLI provider checks pass
		env = setEnvIfUnset(env, "OPENAI_API_KEY", "ow-build-0")
		env = setEnvIfUnset(env, "OPENAI_COMPATIBLE_API_KEY", "ow-build-0")
	}
	// Avoid 30s PostHog shutdown timeout hangs in private / air-gapped environments unless explicitly configured.
	env = setEnvIfUnset(env, "OPENWIKI_TELEMETRY_DISABLED", "1")
	// Enable verbose CLI diagnostic logs for evidence in private / air-gapped environments
	env = setEnvIfUnset(env, "OPENWIKI_DEBUG", "1")
	// Stability guardrails for large repositories (overridable via environment).
	env = setEnvIfUnset(env, "OPENWIKI_SUMMARY_TRIGGER_TOKENS", "75000")
	env = setEnvIfUnset(env, "OPENWIKI_SUMMARY_KEEP_TOKENS", "15000")
	env = setEnvIfUnset(env, "OPENWIKI_RECURSION_LIMIT", "400")
	env = setEnvIfUnset(env, "OPENWIKI_SCAN_EXCLUDE_DIRS", defaultOrchestratorScanExcludeDirs)
	// Progressive skeleton-first build & per-page timeout guardrails (hot-reloaded from system_settings or env).
	b.mu.RLock()
	skSet := b.skeletonFirstSet
	skVal := b.skeletonFirst
	ptSet := b.pageTimeoutSet
	ptVal := b.pageTimeoutSec
	sbSet := b.runSoftBudgetSet
	sbVal := b.runSoftBudgetSec
	mpSet := b.maxPagesPerRunSet
	mpVal := b.maxPagesPerRun
	b.mu.RUnlock()

	if skSet {
		env = upsertEnv(env, "OPENWIKI_SKELETON_FIRST", strconv.FormatBool(skVal))
	} else {
		env = setEnvIfUnset(env, "OPENWIKI_SKELETON_FIRST", "true")
	}
	if ptSet {
		env = upsertEnv(env, "OPENWIKI_PAGE_TIMEOUT_SEC", strconv.Itoa(ptVal))
	} else {
		env = setEnvIfUnset(env, "OPENWIKI_PAGE_TIMEOUT_SEC", "600")
	}
	if sbSet {
		if sbVal > 0 {
			env = upsertEnv(env, "OPENWIKI_RUN_SOFT_BUDGET_SEC", strconv.Itoa(sbVal))
		} else if softSec := b.resolveRunSoftBudgetSec(); softSec > 0 {
			env = upsertEnv(env, "OPENWIKI_RUN_SOFT_BUDGET_SEC", strconv.Itoa(softSec))
		} else {
			env = upsertEnv(env, "OPENWIKI_RUN_SOFT_BUDGET_SEC", "0")
		}
	} else if softSec := b.resolveRunSoftBudgetSec(); softSec > 0 {
		env = setEnvIfUnset(env, "OPENWIKI_RUN_SOFT_BUDGET_SEC", strconv.Itoa(softSec))
	}
	if mpSet {
		env = upsertEnv(env, "OPENWIKI_MAX_PAGES_PER_RUN", strconv.Itoa(mpVal))
	}

	cmd.Env = env

	return cmd
}

func upsertEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func setEnvIfUnset(env []string, key, value string) []string {
	prefix := key + "="
	for i, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if strings.TrimSpace(strings.TrimPrefix(entry, prefix)) == "" {
				env[i] = prefix + value
			}
			return env
		}
	}
	return append(env, prefix+value)
}

const (
	defaultNodeMaxOldSpaceMB           = 2048
	defaultOrchestratorScanExcludeDirs = ".git,node_modules,.pnpm-store,.hg,.svn,dist,build,target,deploy,.next,.nuxt,.venv,venv,__pycache__"
)

func resolveNodeMaxOldSpaceMB() int {
	raw := strings.TrimSpace(os.Getenv("OPENWIKI_NODE_MAX_OLD_SPACE_MB"))
	if raw == "" {
		return defaultNodeMaxOldSpaceMB
	}
	mb, err := strconv.Atoi(raw)
	if err != nil || mb < 0 {
		return defaultNodeMaxOldSpaceMB
	}
	return mb
}

func appendNodeOptions(env []string, flags ...string) []string {
	existing := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, "NODE_OPTIONS=") {
			existing = strings.TrimSpace(strings.TrimPrefix(entry, "NODE_OPTIONS="))
			break
		}
	}

	parts := make([]string, 0, len(flags)+2)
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
	return upsertEnv(env, "NODE_OPTIONS", strings.Join(parts, " "))
}

// resolveSiblingTmpDir locates or computes the .tmp directory sibling to the current .openwiki directory.
// Returns the .tmp directory path and the base .openwiki directory path.
func resolveSiblingTmpDir() (string, string) {
	baseOpenwiki := os.Getenv("OPENWIKI_CONFIG_DIR")
	if baseOpenwiki == "" {
		baseOpenwiki = os.Getenv("OPENWIKI_HOME")
	}
	if baseOpenwiki == "" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			baseOpenwiki = filepath.Join(home, ".openwiki")
		}
	}
	if baseOpenwiki == "" {
		baseOpenwiki = ".openwiki"
	}
	baseOpenwiki = filepath.Clean(baseOpenwiki)

	var tmpParent string
	if filepath.Base(baseOpenwiki) == ".openwiki" {
		tmpParent = filepath.Dir(baseOpenwiki)
	} else {
		tmpParent = baseOpenwiki
	}
	return filepath.Join(tmpParent, ".tmp"), baseOpenwiki
}

// BuildRepo runs the full build pipeline for a single repository.
func (b *Builder) BuildRepo(repoID, repoPath, wikiDir string, onProgress ...func(string)) *BuildResult {
	return b.BuildRepoWithBuildID(0, repoID, repoPath, wikiDir, onProgress...)
}

// BuildRepoWithBuildID runs the full build pipeline for a single repository with build attribution.
func (b *Builder) BuildRepoWithBuildID(buildID int64, repoID, repoPath, wikiDir string, onProgress ...func(string)) *BuildResult {
	return b.BuildRepoWithMode(buildID, repoID, repoPath, wikiDir, BuildModeFull, onProgress...)
}

// BuildRepoWithMode runs the build pipeline for a repository according to the specified BuildMode.
func (b *Builder) BuildRepoWithMode(buildID int64, repoID, repoPath, wikiDir string, mode BuildMode, onProgress ...func(string)) *BuildResult {
	return b.BuildRepoWithModeCtx(context.Background(), buildID, repoID, repoPath, wikiDir, mode, onProgress...)
}

// BuildRepoWithModeCtx is BuildRepoWithMode with cancellation: cancelling ctx (e.g. CancelBatch)
// kills the running openwiki CLI process group.
func (b *Builder) BuildRepoWithModeCtx(ctx context.Context, buildID int64, repoID, repoPath, wikiDir string, mode BuildMode, onProgress ...func(string)) *BuildResult {
	var logBuf strings.Builder
	result := &BuildResult{}

	lang := b.DefaultLanguage
	if lang == "" {
		lang = "zh-CN"
	}

	// Resolve wiki directory
	if wikiDir == "" {
		wikiDir = filepath.Join(repoPath, "openwiki")
	}

	// Resolve static output directory for this repo, and create a staging directory for zero-downtime atomic swap
	finalStaticDir := filepath.Join(b.StaticOutputDir, repoID)
	defer InvalidateCompletenessCache(finalStaticDir, wikiDir)
	stagingDir := filepath.Join(b.StaticOutputDir, fmt.Sprintf("%s_tmp_%d", strings.ReplaceAll(repoID, "/", "_"), time.Now().UnixNano()))

	// Setup isolated temporary OPENWIKI_HOME under sibling .tmp directory (only when CLI execution is needed)
	var taskHomeDir string
	if mode != BuildModeKnowledgeOnly {
		tmpRootDir, baseOpenwiki := resolveSiblingTmpDir()
		_ = os.MkdirAll(tmpRootDir, 0755)

		safeRepoName := strings.ReplaceAll(strings.ReplaceAll(repoID, "/", "_"), "\\", "_")
		taskHomeDir = filepath.Join(tmpRootDir, fmt.Sprintf("build_%d_%s_%d", buildID, safeRepoName, time.Now().UnixNano()))
		if err := os.MkdirAll(taskHomeDir, 0700); err != nil {
			b.logStep(repoID, fmt.Sprintf("WARNING: failed to create task home %s: %v, falling back to base home", taskHomeDir, err), &logBuf, onProgress...)
			taskHomeDir = ""
		} else if baseOpenwiki != "" {
			// Inherit base .env if present (e.g. DeepSeek tokens or private configs)
			srcEnv := filepath.Join(baseOpenwiki, ".env")
			if envData, err := os.ReadFile(srcEnv); err == nil {
				_ = os.WriteFile(filepath.Join(taskHomeDir, ".env"), envData, 0600)
			}
		}
	}

	defer func() {
		// Clean up staging directory if it still exists (e.g. on build failure)
		if _, err := os.Stat(stagingDir); err == nil {
			os.RemoveAll(stagingDir)
		}

		// Clean up task temporary home ONLY if build succeeded without any CLI error.
		// If init or update failed (even if offline static export continued), preserve for troubleshooting.
		if taskHomeDir != "" {
			if result.Success && result.Error == "" {
				if _, err := os.Stat(taskHomeDir); err == nil {
					_ = os.RemoveAll(taskHomeDir)
				}
			} else {
				b.logStep(repoID, fmt.Sprintf("Build failed; preserving temporary home directory for troubleshooting: %s", taskHomeDir), &logBuf, onProgress...)
			}
		}
		// Always sync final logBuf snapshot so deferred troubleshooting messages are persisted in DB
		result.Log = logBuf.String()
	}()

	ranInit := false
	if mode != BuildModeKnowledgeOnly {
		// Step 0: Run openwiki code --init if wiki is incomplete OR an interrupted init .run.json exists
		// (calling --update while .run.json has mode="init" would conflict in v0.9.0).
		if !b.IsWikiComplete(wikiDir) || HasInterruptedInitRun(wikiDir) {
			b.logStep(repoID, fmt.Sprintf("=== Step 0: openwiki code --init --print --language %s ===", lang), &logBuf, onProgress...)
			cmdInit := b.createOpenWikiCmdWithHome(buildID, taskHomeDir, repoPath, "code", "--init", "--print", "--language", lang)
			if err := b.runCommandWithStreaming(ctx, cmdInit, repoID, &logBuf, onProgress...); err != nil {
				if HasSalvageableWikiDocs(wikiDir) {
					result.Partial = true
					result.Error = fmt.Sprintf("openwiki init partial (deferred details to nightly update): %v", err)
					ensureInterruptedMarker(wikiDir)
					InvalidateCompletenessCache(finalStaticDir, wikiDir)
					b.logStep(repoID, "WARNING: "+result.Error+" — salvaging generated framework docs and proceeding to static export", &logBuf, onProgress...)
				} else {
					result.Log = logBuf.String()
					result.Error = fmt.Sprintf("openwiki init failed: %v", err)
					b.logStep(repoID, "ERROR: "+result.Error, &logBuf, onProgress...)
					return result
				}
			} else {
				b.logStep(repoID, "openwiki init completed successfully", &logBuf, onProgress...)
				if IsWikiEnrichmentPending(wikiDir) {
					result.Partial = true
					b.logStep(repoID, "INFO: framework docs published; deferred subpages will be enriched on nightly incremental run", &logBuf, onProgress...)
				}
			}
			ranInit = true
		}
	} else {
		b.logStep(repoID, "Knowledge-only build mode active: skipping openwiki code --init", &logBuf, onProgress...)
	}

	// Step 0.5: Knowledge Ingestion (doc/knowledge + DB human_static -> openwiki/knowledge)
	b.logStep(repoID, "=== Step 0.5: Knowledge Ingestion ===", &logBuf, onProgress...)
	gitKnowledgeIngested := b.ingestKnowledge(repoID, repoPath, &logBuf, onProgress...)
	if gitKnowledgeIngested {
		b.logStep(repoID, "Knowledge documents linked to openwiki/knowledge/", &logBuf, onProgress...)
	} else {
		b.logStep(repoID, "No doc/knowledge directory found, skipping git knowledge ingestion", &logBuf, onProgress...)
	}
	dbKnowledgeCount := 0
	b.mu.RLock()
	matFn := b.humanStaticMaterializer
	b.mu.RUnlock()
	if matFn != nil {
		if count, mErr := matFn(repoID, wikiDir); mErr != nil {
			b.logStep(repoID, fmt.Sprintf("WARNING: failed to materialize DB human_static pages: %v", mErr), &logBuf, onProgress...)
		} else if count > 0 {
			dbKnowledgeCount = count
			b.logStep(repoID, fmt.Sprintf("Materialized %d DB human_static knowledge page(s) into openwiki/knowledge/", count), &logBuf, onProgress...)
		}
	}
	knowledgeIngested := gitKnowledgeIngested || dbKnowledgeCount > 0

	// Step 1: Run openwiki code --update --print --language <lang> (skip if init just ran or in knowledge-only mode)
	if mode == BuildModeKnowledgeOnly {
		result.BuildKind = "knowledge_only"
		b.logStep(repoID, "Knowledge-only mode: skipping Step 1 openwiki code --update", &logBuf, onProgress...)
	} else if ranInit {
		tel := ParseV090BuildTelemetry(logBuf.String())
		result.BuildKind = "init"
		result.PagesUpdated = tel.PagesUpdated
		result.PagesDeferred = tel.PagesDeferred
		b.logStep(repoID, "=== Step 1: openwiki code --update skipped ===", &logBuf, onProgress...)
		b.logStep(repoID, "openwiki init already generated fresh wiki, skipping redundant openwiki update", &logBuf, onProgress...)
	} else {
		b.logStep(repoID, fmt.Sprintf("=== Step 1: openwiki code --update --print --language %s ===", lang), &logBuf, onProgress...)
		cmd := b.createOpenWikiCmdWithHome(buildID, taskHomeDir, repoPath, "code", "--update", "--print", "--language", lang)
		updateErr := b.runCommandWithStreaming(ctx, cmd, repoID, &logBuf, onProgress...)
		if updateErr != nil {
			result.Error = fmt.Sprintf("openwiki update failed: %v", updateErr)
			b.logStep(repoID, "WARNING: "+result.Error+" (continuing with offline graph export & static site release to ensure custom knowledge docs are published)", &logBuf, onProgress...)
		} else {
			b.logStep(repoID, "openwiki update completed successfully", &logBuf, onProgress...)
		}
		if IsWikiEnrichmentPending(wikiDir) {
			result.Partial = true
		}
		tel := ParseV090BuildTelemetry(logBuf.String())
		result.PagesUpdated = tel.PagesUpdated
		result.PagesDeferred = tel.PagesDeferred
		if result.Partial || tel.PagesDeferred > 0 {
			result.BuildKind = "enrichment"
		} else {
			result.BuildKind = "incremental"
		}
		if updateErr == nil && tel.IsNoop && !knowledgeIngested && b.IsStaticOutputComplete(repoID) {
			head, _ := GitCurrentHead(repoPath)
			result.GitHead = head
			result.IsNoop = true
			result.BuildKind = "noop"
			result.Success = true
			b.logStep(repoID, "v0.9.0 CLI reported noop and static output is complete; skipping redundant static export", &logBuf, onProgress...)
			result.Log = logBuf.String()
			return result
		}
	}

	// Get current git head
	head, _ := GitCurrentHead(repoPath)
	result.GitHead = head

	// Step 2~5: Export graph, copy visualizer/vendor assets, and atomic swap
	b.exportAndSwapStatic(repoID, wikiDir, stagingDir, finalStaticDir, &logBuf, onProgress...)

	result.Success = true
	result.Log = logBuf.String()
	b.logStep(repoID, "=== BUILD SUCCESSFUL ===", &logBuf, onProgress...)
	return result
}

// SyncRepoInstructionsBeforeBuild applies custom DB instructions to <wikiDir>/INSTRUCTIONS.md
// after git pull completes. If customInstructions is empty and INSTRUCTIONS.md is tracked in Git,
// the repository-owned file is preserved.
func SyncRepoInstructionsBeforeBuild(repoPath, wikiDir, customInstructions string) error {
	if strings.TrimSpace(customInstructions) == "" && IsGitTrackedFile(repoPath, "openwiki/INSTRUCTIONS.md") {
		return nil
	}
	return db.SyncRepoInstructionsFile(wikiDir, customInstructions)
}

// BuildScopedUpdatePrompt formats a v0.9.0 Scoped Update Mandate targeting a single custom wiki page.
func BuildScopedUpdatePrompt(docPath, title string, seedPaths []string, userPrompt string) string {
	var sb strings.Builder
	sb.WriteString("Scoped custom page request: Document ONLY the page ")
	sb.WriteString(docPath)
	if strings.TrimSpace(title) != "" {
		sb.WriteString(" (Title: ")
		sb.WriteString(strings.TrimSpace(title))
		sb.WriteString(")")
	}
	sb.WriteString(". Preserve all unrelated existing pages and framing; only update cross-references/navigation if required.\n")
	if len(seedPaths) > 0 {
		sb.WriteString("Focus on repository seedPaths: ")
		sb.WriteString(strings.Join(seedPaths, ", "))
		sb.WriteString("\n")
	}
	if strings.TrimSpace(userPrompt) != "" {
		sb.WriteString("Requirements:\n")
		sb.WriteString(strings.TrimSpace(userPrompt))
		sb.WriteString("\n")
	}
	return sb.String()
}

// BuildRepoScoped executes a targeted v0.9.0 Scoped Update Mandate for a single custom wiki page,
// followed by static graph export and atomic site swap.
func (b *Builder) BuildRepoScoped(ctx context.Context, buildID int64, repoID, repoPath, wikiDir, scopedPrompt string, onProgress ...func(string)) *BuildResult {
	var logBuf strings.Builder
	result := &BuildResult{BuildKind: "scoped_custom"}

	lang := b.DefaultLanguage
	if lang == "" {
		lang = "zh-CN"
	}
	if wikiDir == "" {
		wikiDir = filepath.Join(repoPath, "openwiki")
	}

	finalStaticDir := filepath.Join(b.StaticOutputDir, repoID)
	defer InvalidateCompletenessCache(finalStaticDir, wikiDir)
	stagingDir := filepath.Join(b.StaticOutputDir, fmt.Sprintf("%s_scoped_%d", strings.ReplaceAll(repoID, "/", "_"), time.Now().UnixNano()))

	tmpRootDir, baseOpenwiki := resolveSiblingTmpDir()
	_ = os.MkdirAll(tmpRootDir, 0o755)
	safeRepoName := strings.ReplaceAll(strings.ReplaceAll(repoID, "/", "_"), "\\", "_")
	taskHomeDir := filepath.Join(tmpRootDir, fmt.Sprintf("scoped_%d_%s_%d", buildID, safeRepoName, time.Now().UnixNano()))
	if err := os.MkdirAll(taskHomeDir, 0o700); err != nil {
		taskHomeDir = ""
	} else if baseOpenwiki != "" {
		if envData, err := os.ReadFile(filepath.Join(baseOpenwiki, ".env")); err == nil {
			_ = os.WriteFile(filepath.Join(taskHomeDir, ".env"), envData, 0o600)
		}
	}

	defer func() {
		_ = os.RemoveAll(stagingDir)
		if taskHomeDir != "" && result.Success && result.Error == "" {
			_ = os.RemoveAll(taskHomeDir)
		}
		result.Log = logBuf.String()
	}()

	b.logStep(repoID, fmt.Sprintf("=== Scoped Custom Page Build: openwiki code --update --print --language %s ===", lang), &logBuf, onProgress...)
	cmd := b.createOpenWikiCmdWithHome(buildID, taskHomeDir, repoPath, "code", "--update", "--print", "--language", lang, scopedPrompt)
	if err := b.runCommandWithStreaming(ctx, cmd, repoID, &logBuf, onProgress...); err != nil {
		result.Error = fmt.Sprintf("scoped openwiki update failed: %v", err)
		b.logStep(repoID, "ERROR: "+result.Error, &logBuf, onProgress...)
		return result
	}

	head, _ := GitCurrentHead(repoPath)
	result.GitHead = head
	result.PagesUpdated = 1
	b.exportAndSwapStatic(repoID, wikiDir, stagingDir, finalStaticDir, &logBuf, onProgress...)
	result.Success = true
	b.logStep(repoID, "=== SCOPED BUILD SUCCESSFUL ===", &logBuf, onProgress...)
	return result
}

func (b *Builder) exportAndSwapStatic(repoID, wikiDir, stagingDir, finalStaticDir string, logBuf *strings.Builder, onProgress ...func(string)) {
	b.logStep(repoID, "=== Step 2: Export graph.json ===", logBuf, onProgress...)
	if err := b.exportGraph(wikiDir, stagingDir, logBuf); err != nil {
		b.logStep(repoID, fmt.Sprintf("graph export failed: %v", err), logBuf, onProgress...)
	} else {
		b.logStep(repoID, "graph.json exported successfully", logBuf, onProgress...)
	}

	b.logStep(repoID, "=== Step 3: Copy visualizer assets ===", logBuf, onProgress...)
	if err := b.copyVisualizerAssets(stagingDir, logBuf); err != nil {
		b.logStep(repoID, fmt.Sprintf("copy visualizer assets failed: %v", err), logBuf, onProgress...)
	} else {
		b.logStep(repoID, "visualizer assets copied successfully", logBuf, onProgress...)
	}
	b.copyKnowledgeAssets(wikiDir, stagingDir, logBuf)

	b.logStep(repoID, "=== Step 4: Copy vendor libraries ===", logBuf, onProgress...)
	if err := b.copyVendorAssets(stagingDir, logBuf); err != nil {
		b.logStep(repoID, fmt.Sprintf("copy vendor assets failed: %v", err), logBuf, onProgress...)
	} else {
		b.logStep(repoID, "vendor libraries copied successfully", logBuf, onProgress...)
	}

	b.logStep(repoID, "=== Step 5: Atomic directory swap ===", logBuf, onProgress...)
	b.EnsureStaticPermissions(stagingDir)
	if err := os.MkdirAll(filepath.Dir(finalStaticDir), 0o755); err != nil {
		b.logStep(repoID, fmt.Sprintf("mkdir static base failed: %v", err), logBuf, onProgress...)
	}
	oldDir := finalStaticDir + "_old"
	_ = os.RemoveAll(oldDir)

	if _, err := os.Stat(finalStaticDir); err == nil {
		if err := os.Rename(finalStaticDir, oldDir); err != nil {
			b.logStep(repoID, fmt.Sprintf("rename active static dir failed: %v", err), logBuf, onProgress...)
		}
	}

	if err := os.Rename(stagingDir, finalStaticDir); err != nil {
		b.logStep(repoID, fmt.Sprintf("atomic swap staging to final failed: %v", err), logBuf, onProgress...)
		if _, errOld := os.Stat(oldDir); errOld == nil {
			_ = os.Rename(oldDir, finalStaticDir)
		}
	} else {
		_ = os.RemoveAll(oldDir)
		b.EnsureStaticPermissions(finalStaticDir)
		b.logStep(repoID, "atomic swap completed successfully", logBuf, onProgress...)
	}
}

// DeployVisualizer populates staticDir with graph.json, index.html, client.js, client-lib.js and vendor assets for wikiDir.
func (b *Builder) DeployVisualizer(wikiDir, staticDir string) error {
	var logBuf strings.Builder
	_ = b.exportGraph(wikiDir, staticDir, &logBuf)
	_ = b.copyVisualizerAssets(staticDir, &logBuf)
	b.copyKnowledgeAssets(wikiDir, staticDir, &logBuf)
	_ = b.copyVendorAssets(staticDir, &logBuf)
	b.EnsureStaticPermissions(staticDir)
	return nil
}

// resolveVisualizerFile locates a visualizer asset (e.g. client.js, client-lib.js, index.html, graph.js)
// across configured assets/dist directories and standard offline installation paths.
func (b *Builder) resolveVisualizerFile(filename string) string {
	assetsDir := filepath.Dir(b.VendorAssetsDir)
	var candidates []string
	if b.OpenwikiDistDir != "" {
		candidates = append(candidates, filepath.Join(b.OpenwikiDistDir, "visualize", filename))
	}
	if assetsDir != "" && assetsDir != "." {
		candidates = append(candidates, filepath.Join(assetsDir, filename))
	}
	candidates = append(candidates,
		filepath.Join("/opt/openwiki/dist/visualize", filename),
		filepath.Join("/app/assets", filename),
		filepath.Join("/opt/openwiki/assets", filename),
		filepath.Join("/usr/local/lib/node_modules/openwiki/dist/visualize", filename),
		filepath.Join("/opt/homebrew/lib/node_modules/openwiki/dist/visualize", filename),
	)
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	if assetsDir != "" && assetsDir != "." {
		return filepath.Join(assetsDir, filename)
	}
	return filepath.Join(b.OpenwikiDistDir, "visualize", filename)
}

// exportGraph calls node to run buildGraph() and writes the JSON output.
func (b *Builder) exportGraph(wikiDir, staticDir string, log *strings.Builder) error {
	graphJS := b.resolveVisualizerFile("graph.js")
	importTarget := "./dist/visualize/graph.js"
	if absGraphJS, err := filepath.Abs(graphJS); err == nil {
		if _, statErr := os.Stat(absGraphJS); statErr == nil {
			importTarget = absGraphJS
		}
	}

	script := fmt.Sprintf(`
		import(%q)
			.then(m => m.buildGraph(%q))
			.then(g => process.stdout.write(JSON.stringify(g)))
	`, importTarget, wikiDir)

	cmd := exec.Command("node", "--input-type=module", "-e", script)
	if b.OpenwikiDistDir != "" {
		if info, err := os.Stat(filepath.Dir(b.OpenwikiDistDir)); err == nil && info.IsDir() {
			cmd.Dir = filepath.Dir(b.OpenwikiDistDir)
		}
	}
	graphJSON, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("node buildGraph: %w", err)
	}

	// Write to staticDir/api/graph (legacy) AND staticDir/graph.json (v0.9.0 data-static-export)
	apiDir := filepath.Join(staticDir, "api")
	if err := os.MkdirAll(apiDir, 0755); err != nil {
		return err
	}
	_ = os.Chmod(apiDir, 0755)
	graphFile := filepath.Join(apiDir, "graph")
	if err := os.WriteFile(graphFile, graphJSON, 0644); err != nil {
		return err
	}
	_ = os.Chmod(graphFile, 0644)

	graphJSONFile := filepath.Join(staticDir, "graph.json")
	if err := os.WriteFile(graphJSONFile, graphJSON, 0644); err != nil {
		return err
	}
	_ = os.Chmod(graphJSONFile, 0644)
	return nil
}

// patchClientJS post-processes the visualizer client.js for static SPA export:
//  1. Rewrites fetch("/api/graph") and EventSource("/events") to relative URLs
//  2. Patches rewriteLinks to resolve absolute /openwiki/*.md links to graph node IDs
func patchClientJS(content string) string {
	content = strings.Replace(content, `fetch("/api/graph")`, `fetch(new URL("api/graph", window.location.href).href)`, 1)
	content = strings.Replace(content, `new EventSource("/events")`, `new EventSource(new URL("events", window.location.href).href)`, 1)
	// Patch rewriteLinks: absolute paths like /openwiki/architecture/foo.md should
	// resolve directly to node IDs (architecture/foo) without going through normalize().
	oldTarget := `const target = normalize(dir, clean).replace(/\.md$/, "");`
	newTarget := `const isAbs = clean.startsWith("/");` +
		`const cleanPath = clean.replace(/^\/?(?:openwiki\/)?/, "");` +
		`const target = isAbs ? cleanPath.replace(/\.md$/, "") : normalize(dir, cleanPath).replace(/\.md$/, "");`
	content = strings.Replace(content, oldTarget, newTarget, 1)
	return content
}

// copyVisualizerAssets copies the compiled client.js, client-lib.js from openwiki assets/dist.
func (b *Builder) copyVisualizerAssets(staticDir string, log *strings.Builder) error {
	if err := os.MkdirAll(staticDir, 0755); err != nil {
		return err
	}
	_ = os.Chmod(staticDir, 0755)

	clientSrc := b.resolveVisualizerFile("client.js")
	clientLibSrc := b.resolveVisualizerFile("client-lib.js")
	stylesSrc := b.resolveVisualizerFile("styles.css")

	assets := map[string]string{
		"client.js":     clientSrc,
		"client-lib.js": clientLibSrc,
		"styles.css":    stylesSrc,
	}

	for name, src := range assets {
		dst := filepath.Join(staticDir, name)
		if err := copyFile(src, dst); err != nil {
			log.WriteString(fmt.Sprintf("  skip %s: %v\n", name, err))
		} else {
			log.WriteString(fmt.Sprintf("  copied %s\n", name))
		}
	}

	// Post-process static client.js for exported static SPA
	clientDst := filepath.Join(staticDir, "client.js")
	if data, err := os.ReadFile(clientDst); err == nil {
		patched := patchClientJS(string(data))
		_ = os.WriteFile(clientDst, []byte(patched), 0644)
		_ = os.Chmod(clientDst, 0644)
	}

	// Always copy index.html template to static output directory and rewrite CDN scripts to local ./vendor/
	indexPath := filepath.Join(staticDir, "index.html")
	templatePath := b.resolveVisualizerFile("index.html")
	if err := copyFile(templatePath, indexPath); err != nil {
		log.WriteString(fmt.Sprintf("  skip index.html: %v\n", err))
	} else {
		if idxData, rErr := os.ReadFile(indexPath); rErr == nil {
			patchedIdx := patchIndexHTMLForLocalVendor(string(idxData))
			_ = os.WriteFile(indexPath, []byte(patchedIdx), 0644)
			_ = os.Chmod(indexPath, 0644)
		}
		log.WriteString("  copied index.html\n")
	}

	return nil
}

func patchIndexHTMLForLocalVendor(html string) string {
	replacements := []struct {
		cdnPrefix string
		localPath string
	}{
		{"https://cdn.jsdelivr.net/npm/force-graph", "./vendor/force-graph.min.js"},
		{"https://cdn.jsdelivr.net/npm/marked", "./vendor/marked.min.js"},
		{"https://cdn.jsdelivr.net/npm/dompurify", "./vendor/dompurify.min.js"},
		{"https://cdn.jsdelivr.net/npm/mermaid", "./vendor/mermaid.min.js"},
	}
	lines := strings.Split(html, "\n")
	for i, line := range lines {
		for _, r := range replacements {
			if strings.Contains(line, r.cdnPrefix) {
				lines[i] = fmt.Sprintf(`  src="%s"`, r.localPath)
				break
			}
		}
		if strings.Contains(lines[i], "integrity=") || strings.Contains(lines[i], `crossorigin="anonymous"`) {
			// Drop SRI/CORS attributes if the preceding/current tag was rewritten to local ./vendor/
			if i > 0 && strings.Contains(lines[i-1], "./vendor/") {
				lines[i] = ""
			} else if i > 1 && strings.Contains(lines[i-2], "./vendor/") {
				lines[i] = ""
			}
		}
	}
	return strings.Join(lines, "\n")
}

// copyVendorAssets copies pre-downloaded vendor/ JS libraries for intranet use.
func (b *Builder) copyVendorAssets(staticDir string, log *strings.Builder) error {
	vendorSrc := b.VendorAssetsDir
	vendorDst := filepath.Join(staticDir, "vendor")

	if _, err := os.Stat(vendorSrc); os.IsNotExist(err) {
		return fmt.Errorf("vendor assets dir not found: %s", vendorSrc)
	}

	if err := os.MkdirAll(vendorDst, 0755); err != nil {
		return err
	}
	_ = os.Chmod(vendorDst, 0755)

	entries, err := os.ReadDir(vendorSrc)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		src := filepath.Join(vendorSrc, entry.Name())
		dst := filepath.Join(vendorDst, entry.Name())
		if err := copyFile(src, dst); err != nil {
			log.WriteString(fmt.Sprintf("  skip vendor/%s: %v\n", entry.Name(), err))
		} else {
			log.WriteString(fmt.Sprintf("  copied vendor/%s\n", entry.Name()))
		}
	}

	return nil
}

// copyFile copies a single file from src to dst and explicitly sets 0644 permissions
// so Nginx worker processes (e.g. www-data/nginx) can always read it regardless of OS umask.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}

	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Chmod(dst, 0644)
}

// EnsureStaticPermissions forces 0755 on all directories (including ancestor directories up to
// StaticOutputDir and its parent) and 0644 on all regular files under targetDir, bypassing restrictive OS umasks (0027/0077).
func (b *Builder) EnsureStaticPermissions(targetDir string) {
	if b.StaticOutputDir != "" {
		parent := filepath.Dir(b.StaticOutputDir)
		if parent != "" && parent != "/" && parent != "." {
			_ = os.Chmod(parent, 0755)
		}
		_ = os.Chmod(b.StaticOutputDir, 0755)

		// Also chmod intermediate directories between StaticOutputDir and targetDir (e.g. org/group subdirs)
		if rel, err := filepath.Rel(b.StaticOutputDir, targetDir); err == nil && !strings.HasPrefix(rel, "..") {
			cur := b.StaticOutputDir
			for _, part := range strings.Split(rel, string(filepath.Separator)) {
				if part == "" || part == "." {
					continue
				}
				cur = filepath.Join(cur, part)
				_ = os.Chmod(cur, 0755)
			}
		}
	}

	_ = filepath.Walk(targetDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.IsDir() {
			_ = os.Chmod(p, 0755)
		} else {
			_ = os.Chmod(p, 0644)
		}
		return nil
	})
}

// RepairStaticOutputDir repairs permissions (0755 for dirs, 0644 for files) across the entire
// StaticOutputDir and backfills missing client-lib.js into any previously built static wiki directory.
func (b *Builder) RepairStaticOutputDir() {
	if b.StaticOutputDir == "" {
		return
	}
	if _, err := os.Stat(b.StaticOutputDir); os.IsNotExist(err) {
		return
	}

	clientLibSrc := b.resolveVisualizerFile("client-lib.js")
	hasClientLibSrc := false
	if info, err := os.Stat(clientLibSrc); err == nil && !info.IsDir() {
		hasClientLibSrc = true
	}
	stylesSrc := b.resolveVisualizerFile("styles.css")
	hasStylesSrc := false
	if info, err := os.Stat(stylesSrc); err == nil && !info.IsDir() {
		hasStylesSrc = true
	}

	_ = filepath.Walk(b.StaticOutputDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.IsDir() {
			_ = os.Chmod(p, 0755)
			clientJS := filepath.Join(p, "client.js")
			if _, cErr := os.Stat(clientJS); cErr == nil {
				if hasClientLibSrc {
					clientLibDst := filepath.Join(p, "client-lib.js")
					if _, err := os.Stat(clientLibDst); os.IsNotExist(err) {
						if err := copyFile(clientLibSrc, clientLibDst); err == nil {
							log.Printf("[builder] Backfilled missing client-lib.js into %s", p)
						}
					}
				}
				if hasStylesSrc {
					stylesDst := filepath.Join(p, "styles.css")
					if _, err := os.Stat(stylesDst); os.IsNotExist(err) {
						if err := copyFile(stylesSrc, stylesDst); err == nil {
							log.Printf("[builder] Backfilled missing styles.css into %s", p)
						}
					}
				}
				apiGraph := filepath.Join(p, "api", "graph")
				graphJSON := filepath.Join(p, "graph.json")
				if _, err := os.Stat(apiGraph); err == nil {
					if _, gErr := os.Stat(graphJSON); os.IsNotExist(gErr) {
						if err := copyFile(apiGraph, graphJSON); err == nil {
							log.Printf("[builder] Backfilled missing graph.json into %s", p)
						}
					}
				}
				idxPath := filepath.Join(p, "index.html")
				if idxBytes, rErr := os.ReadFile(idxPath); rErr == nil && strings.Contains(string(idxBytes), "https://cdn.jsdelivr.net/npm/") {
					if _, vErr := os.Stat(filepath.Join(p, "vendor", "marked.min.js")); vErr == nil {
						_ = os.WriteFile(idxPath, []byte(patchIndexHTMLForLocalVendor(string(idxBytes))), 0644)
						log.Printf("[builder] Patched index.html to use local ./vendor/ in %s", p)
					}
				}
			}
		} else {
			_ = os.Chmod(p, 0644)
		}
		return nil
	})

	parent := filepath.Dir(b.StaticOutputDir)
	if parent != "" && parent != "/" && parent != "." {
		_ = os.Chmod(parent, 0755)
	}
	_ = os.Chmod(b.StaticOutputDir, 0755)
}

// ingestKnowledge detects a knowledge directory (doc/knowledge, docs, wiki, or .openwikirc)
// and normalizes/copies its Markdown files and image assets into openwiki/knowledge/
// so the openwiki agent and graph builder can discover and reference them.
func (b *Builder) ingestKnowledge(repoID, repoPath string, logBuf *strings.Builder, onProgress ...func(string)) bool {
	srcDir := FindKnowledgeSourceDir(repoPath)
	if srcDir == "" {
		return false
	}

	knowledgeDstDir := filepath.Join(repoPath, "openwiki", "knowledge")
	count, err := IngestKnowledgeDocs(srcDir, knowledgeDstDir)
	if err != nil {
		b.logStep(repoID, fmt.Sprintf("ingest knowledge from %s failed: %v", srcDir, err), logBuf, onProgress...)
		return false
	}

	relSrc, _ := filepath.Rel(repoPath, srcDir)
	if relSrc == "" {
		relSrc = srcDir
	}
	b.logStep(repoID, fmt.Sprintf("Ingested %d knowledge docs from %s into openwiki/knowledge/", count, relSrc), logBuf, onProgress...)
	return count > 0
}

// copyKnowledgeAssets copies non-markdown static assets (images, svg, etc.) from openwiki/knowledge
// into the staging/static directory so that image links in user docs resolve in the browser.
func (b *Builder) copyKnowledgeAssets(wikiDir, staticDir string, log *strings.Builder) {
	knowledgeDir := filepath.Join(wikiDir, "knowledge")
	if info, err := os.Stat(knowledgeDir); err != nil || !info.IsDir() {
		return
	}

	_ = filepath.Walk(knowledgeDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if validAssetExts[ext] {
			rel, err := filepath.Rel(wikiDir, path)
			if err != nil {
				return nil
			}
			dst := filepath.Join(staticDir, rel)
			_ = os.MkdirAll(filepath.Dir(dst), 0755)
			if err := copyFile(path, dst); err == nil {
				log.WriteString(fmt.Sprintf("  copied knowledge asset %s\n", rel))
			}
			// If asset is inside knowledge/ subdirectory, also copy to staticDir root
			// so relative Markdown links like `_assets/foo.png` in docs resolve cleanly.
			relWithoutKnowledge := strings.TrimPrefix(rel, "knowledge"+string(filepath.Separator))
			if relWithoutKnowledge != rel {
				dstRoot := filepath.Join(staticDir, relWithoutKnowledge)
				_ = os.MkdirAll(filepath.Dir(dstRoot), 0755)
				_ = copyFile(path, dstRoot)
			}
		}
		return nil
	})
}

// requiredStaticFiles lists the static-site assets that must exist for a repo's
// visualizer page to render. Missing any one means the previous build never
// completed its static-export phase.
var requiredStaticFiles = []string{
	"index.html",
	"client.js",
	"client-lib.js",
	"api/graph",
	"vendor/force-graph.min.js",
	"vendor/marked.min.js",
	"vendor/dompurify.min.js",
	"vendor/mermaid.min.js",
}

// IsStaticOutputComplete reports whether the deployed static site for repoID has
// all required assets. It is used by the pipeline to decide whether a "no git
// updates" run may safely skip rebuilding, or whether a prior build left the
// static output missing/incomplete and must be regenerated.
func (b *Builder) IsStaticOutputComplete(repoID string) bool {
	staticDir := filepath.Join(b.StaticOutputDir, repoID)
	return IsStaticDirComplete(staticDir)
}

// IsStaticDirComplete checks that staticDir exists, contains every required
// asset file with non-zero size, and has valid api/graph JSON.
func IsStaticDirComplete(staticDir string) bool {
	if info, err := os.Stat(staticDir); err != nil || !info.IsDir() {
		InvalidateCompletenessCache(staticDir, "")
		return false
	}
	var graphInfo os.FileInfo
	for _, rel := range requiredStaticFiles {
		target := filepath.Join(staticDir, rel)
		fi, err := os.Stat(target)
		if err != nil || fi.IsDir() || fi.Size() == 0 {
			InvalidateCompletenessCache(staticDir, "")
			return false
		}
		if rel == "api/graph" {
			graphInfo = fi
		}
	}
	if graphInfo == nil {
		InvalidateCompletenessCache(staticDir, "")
		return false
	}
	modTime := graphInfo.ModTime().UnixNano()
	size := graphInfo.Size()
	if cached, ok := getCachedStaticComplete(staticDir, modTime, size); ok {
		return cached
	}

	// 验证 api/graph 具有合法非空的 JSON 结构
	valid := false
	graphBytes, err := os.ReadFile(filepath.Join(staticDir, "api", "graph"))
	if err == nil && len(graphBytes) >= 10 {
		var g struct {
			Nodes []interface{} `json:"nodes"`
			Links []interface{} `json:"links"`
		}
		if err := json.Unmarshal(graphBytes, &g); err == nil {
			valid = true
		}
	}
	setCachedStaticComplete(staticDir, modTime, size, valid)
	return valid
}

func isStaticDirComplete(staticDir string) bool {
	return IsStaticDirComplete(staticDir)
}

// IsWikiComplete reports whether the wiki directory for a repo contains at least
// one Markdown document, indicating that a prior openwiki init/update produced
// real wiki content rather than leaving the directory empty/absent.
func (b *Builder) IsWikiComplete(wikiDir string) bool {
	return IsWikiDirComplete(wikiDir)
}

// IsWikiDirComplete returns true when wikiDir exists and contains either
// .last-update.json or substantial markdown documentation (> 100 bytes).
func IsWikiDirComplete(wikiDir string) bool {
	if wikiDir == "" {
		return false
	}
	if cached, ok := getCachedWikiComplete(wikiDir); ok {
		return cached
	}

	info, err := os.Stat(wikiDir)
	if err != nil || !info.IsDir() {
		setCachedWikiComplete(wikiDir, false)
		return false
	}

	// 1. 若存在 OpenWiki 官方完成标记戳，直接判定完整
	lastUpdateFile := filepath.Join(wikiDir, ".last-update.json")
	if fi, err := os.Stat(lastUpdateFile); err == nil && !fi.IsDir() && fi.Size() > 0 {
		setCachedWikiComplete(wikiDir, true)
		return true
	}

	// 2. 检查是否有有效的大于 100 字节的实质性文档
	hasSubstantialDoc := false
	_ = filepath.Walk(wikiDir, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi == nil || fi.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".md") && fi.Size() > 100 {
			hasSubstantialDoc = true
			return filepath.SkipDir
		}
		return nil
	})
	setCachedWikiComplete(wikiDir, hasSubstantialDoc)
	return hasSubstantialDoc
}

func isWikiDirComplete(wikiDir string) bool {
	return IsWikiDirComplete(wikiDir)
}

// ExportActiveGraph re-exports api/graph for the currently active deployed version of a repo (used after QA creates/updates wiki docs).
func (b *Builder) ExportActiveGraph(repoID, wikiDir string) error {
	staticDir := filepath.Join(b.StaticOutputDir, repoID)
	defer InvalidateCompletenessCache(staticDir, wikiDir)
	var logBuf strings.Builder
	return b.exportGraph(wikiDir, staticDir, &logBuf)
}

func (b *Builder) resolveRunSoftBudgetSec() int {
	if raw := strings.TrimSpace(os.Getenv("OPENWIKI_RUN_SOFT_BUDGET_SEC")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec >= 0 {
			return sec
		}
	}
	hardCap := b.GetBuildTimeoutSec()
	if hardCap <= 0 {
		return 0
	}
	return int(float64(hardCap) * 0.75)
}

// HasSalvageableWikiDocs reports whether wikiDir already contains substantial
// framework markdown docs (> 100 bytes) that can be exported to the static visualizer
// even if later detail subpages failed or timed out.
func HasSalvageableWikiDocs(wikiDir string) bool {
	if wikiDir == "" {
		return false
	}
	found := false
	_ = filepath.Walk(wikiDir, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi == nil || fi.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".md") && fi.Size() > 100 {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// IsWikiEnrichmentPending reports whether wikiDir has not reached a clean "complete"
// metadata status (e.g. .last-update.json is missing or has status="interrupted"),
// signaling that nightly incremental builds must NOT skip this repository even when
// Git HEAD has no new commits.
func IsWikiEnrichmentPending(wikiDir string) bool {
	if wikiDir == "" {
		return true
	}
	raw, err := os.ReadFile(filepath.Join(wikiDir, ".last-update.json"))
	if err != nil || len(raw) == 0 {
		return true
	}
	var meta struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return true
	}
	return strings.ToLower(strings.TrimSpace(meta.Status)) != "complete"
}

// HasInterruptedInitRun reports whether openwiki/.run.json exists on disk with mode=="init",
// meaning a prior init process crashed/OOMed before finishRepositoryRun cleaned up .run.json.
// In v0.9.0, such a repo must resume with --init rather than --update to avoid a mode conflict error.
func HasInterruptedInitRun(wikiDir string) bool {
	if wikiDir == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(wikiDir, ".run.json"))
	if err != nil || len(raw) == 0 {
		return false
	}
	var state struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(state.Mode), "init")
}

// IsWikiEnrichmentPending delegates to the package-level enrichment-pending check.
func (b *Builder) IsWikiEnrichmentPending(wikiDir string) bool {
	return IsWikiEnrichmentPending(wikiDir)
}

func ensureInterruptedMarker(wikiDir string) {
	metaPath := filepath.Join(wikiDir, ".last-update.json")
	if !IsWikiEnrichmentPending(wikiDir) {
		_ = os.WriteFile(metaPath, []byte(`{"status":"interrupted","mode":"init","partial_salvaged":true}`), 0o644)
		return
	}
	if _, err := os.Stat(metaPath); os.IsNotExist(err) {
		_ = os.WriteFile(metaPath, []byte(`{"status":"interrupted","mode":"init","partial_salvaged":true}`), 0o644)
	}
}
