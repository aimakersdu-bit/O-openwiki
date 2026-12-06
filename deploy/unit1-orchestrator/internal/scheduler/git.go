package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// GitStatus describes whether a repo has upstream changes.
type GitStatus struct {
	HasUpdates bool
	LocalHead  string
	RemoteHead string
}

// GitCredentials defines the unified HTTP(S) Git authentication configuration.
type GitCredentials struct {
	Enabled        bool   `json:"enabled"`
	AuthType       string `json:"auth_type"` // "token" or "password"
	Host           string `json:"host"`      // Optional host filter; empty applies to all HTTP(S) repos
	Username       string `json:"username"`
	Password       string `json:"password,omitempty"`
	Token          string `json:"token,omitempty"`
	OverrideInline bool   `json:"override_inline"`
	SSLNoVerify    bool   `json:"ssl_no_verify"`
	Source         string `json:"source,omitempty"` // "database", "config", "env", "none"
}

var (
	gitCredsMu       sync.RWMutex
	gitCredsProvider func() GitCredentials
	staticGitCreds   *GitCredentials
	urlUserInfoRegex = regexp.MustCompile(`(https?://)([^/@\s]+@)`)
)

// SetGitCredentialsProvider registers a dynamic provider (e.g. reading live from SQLite)
// used by GitClone, GitFetchAndDiff, and GitPull. Pass nil to clear.
func SetGitCredentialsProvider(fn func() GitCredentials) {
	gitCredsMu.Lock()
	defer gitCredsMu.Unlock()
	gitCredsProvider = fn
}

// SetGitCredentials overrides static credentials in memory (primarily for tests/startup).
func SetGitCredentials(creds *GitCredentials) {
	gitCredsMu.Lock()
	defer gitCredsMu.Unlock()
	if creds == nil {
		staticGitCreds = nil
		return
	}
	copyVal := *creds
	staticGitCreds = &copyVal
}

// ResolveGitCredentials returns the currently active unified Git credentials.
func ResolveGitCredentials() GitCredentials {
	gitCredsMu.RLock()
	provider := gitCredsProvider
	staticVal := staticGitCreds
	gitCredsMu.RUnlock()

	if provider != nil {
		return provider()
	}
	if staticVal != nil {
		return *staticVal
	}
	return GitCredentialsFromEnv()
}

// GitCredentialsFromEnv reads fallback unified Git credentials from environment variables.
func GitCredentialsFromEnv() GitCredentials {
	user := firstNonEmpty(os.Getenv("GIT_HTTP_USERNAME"), os.Getenv("GIT_USERNAME"))
	pass := firstNonEmpty(os.Getenv("GIT_HTTP_PASSWORD"), os.Getenv("GIT_PASSWORD"))
	token := firstNonEmpty(os.Getenv("GIT_HTTP_TOKEN"), os.Getenv("GIT_TOKEN"))
	host := NormalizeGitHost(os.Getenv("GIT_HTTP_HOST"))
	sslNoVerify := strings.EqualFold(strings.TrimSpace(os.Getenv("GIT_SSL_NO_VERIFY")), "true")

	authType := "token"
	if token == "" && pass != "" {
		authType = "password"
	}
	enabled := token != "" || pass != ""
	source := "none"
	if enabled || sslNoVerify {
		source = "env"
	}

	return GitCredentials{
		Enabled:        enabled,
		AuthType:       authType,
		Host:           host,
		Username:       user,
		Password:       pass,
		Token:          token,
		OverrideInline: true,
		SSLNoVerify:    sslNoVerify,
		Source:         source,
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// NormalizeGitHost strips scheme/path/trailing slashes from a host filter string.
func NormalizeGitHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			s = u.Host
		}
	}
	if idx := strings.Index(s, "/"); idx != -1 {
		s = s[:idx]
	}
	return strings.TrimSuffix(s, "/")
}

// EffectiveGitSecret resolves the username & password/token pair that should be used for auth.
func EffectiveGitSecret(creds GitCredentials) (username, secret string, ok bool) {
	if !creds.Enabled {
		return "", "", false
	}
	user := strings.TrimSpace(creds.Username)
	authType := strings.ToLower(strings.TrimSpace(creds.AuthType))

	switch authType {
	case "password":
		if creds.Password == "" || user == "" {
			return "", "", false
		}
		return user, creds.Password, true
	case "token":
		if creds.Token == "" {
			return "", "", false
		}
		if user == "" {
			user = "oauth2"
		}
		return user, creds.Token, true
	default:
		if creds.Token != "" {
			if user == "" {
				user = "oauth2"
			}
			return user, creds.Token, true
		}
		if user != "" && creds.Password != "" {
			return user, creds.Password, true
		}
		return "", "", false
	}
}

func isHTTPGitURL(rawURL string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func matchesGitCredsHost(rawURL, hostFilter string) bool {
	if !isHTTPGitURL(rawURL) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	filter := NormalizeGitHost(hostFilter)
	if filter == "" {
		return true
	}
	if strings.Contains(filter, ":") {
		return strings.EqualFold(u.Host, filter)
	}
	return strings.EqualFold(u.Hostname(), filter)
}

func stripURLUserInfo(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return rawURL
	}
	u.User = nil
	return u.String()
}

func hasURLUserInfo(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	return u.User != nil && (u.User.Username() != "" || func() bool { _, has := u.User.Password(); return has }())
}

func buildGitAuthCommand(ctx context.Context, dir, targetURL string, creds GitCredentials, args ...string) *exec.Cmd {
	var finalArgs []string
	var extraEnv []string

	if creds.SSLNoVerify {
		finalArgs = append(finalArgs, "-c", "http.sslVerify=false")
	}

	if targetURL == "" && dir != "" {
		if originURL, err := rawGitOutput(ctx, dir, "remote", "get-url", "origin"); err == nil {
			targetURL = originURL
		}
	}

	if isHTTPGitURL(targetURL) && matchesGitCredsHost(targetURL, creds.Host) {
		if user, secret, ok := EffectiveGitSecret(creds); ok {
			// Skip overriding if the URL keeps inline credentials and OverrideInline is false.
			if creds.OverrideInline || !hasURLUserInfo(targetURL) {
				finalArgs = append(finalArgs,
					"-c", "credential.helper=",
					"-c", `credential.helper=!f() { test "$1" = "get" && printf 'username=%s\npassword=%s\n' "$OPENWIKI_GIT_USER" "$OPENWIKI_GIT_PASS"; }; f`,
				)
				extraEnv = append(extraEnv,
					"OPENWIKI_GIT_USER="+user,
					"OPENWIKI_GIT_PASS="+secret,
				)
			}
		}
	}

	finalArgs = append(finalArgs, args...)
	cmd := exec.CommandContext(ctx, "git", finalArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new",
		"GIT_OPTIONAL_LOCKS=0",
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	return cmd
}

func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	return buildGitAuthCommand(ctx, dir, "", ResolveGitCredentials(), args...)
}

// RedactGitSecrets scrubs any credentials from error messages and log output.
func RedactGitSecrets(text string, creds GitCredentials) string {
	out := urlUserInfoRegex.ReplaceAllString(text, "${1}***@")
	for _, s := range []string{creds.Password, creds.Token} {
		if s != "" {
			out = strings.ReplaceAll(out, s, "***")
			escaped := url.QueryEscape(s)
			if escaped != "" && escaped != s {
				out = strings.ReplaceAll(out, escaped, "***")
			}
		}
	}
	return out
}

func syncOriginRemoteURLIfOverridden(ctx context.Context, repoPath string, creds GitCredentials) string {
	originURL, err := rawGitOutput(ctx, repoPath, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	if _, _, ok := EffectiveGitSecret(creds); ok && creds.OverrideInline && hasURLUserInfo(originURL) && matchesGitCredsHost(originURL, creds.Host) {
		cleanURL := stripURLUserInfo(originURL)
		if cleanURL != originURL {
			_ = rawRunGit(ctx, repoPath, "remote", "set-url", "origin", cleanURL)
			return cleanURL
		}
	}
	return originURL
}

// GitFetchAndDiff performs a git fetch and compares the local HEAD with the
// remote tracking branch. Returns whether there are new commits to pull.
func GitFetchAndDiff(repoPath, branch string) (*GitStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	creds := ResolveGitCredentials()
	originURL := syncOriginRemoteURLIfOverridden(ctx, repoPath, creds)

	if err := runGitWith(ctx, repoPath, originURL, creds, "fetch", "origin"); err != nil {
		return nil, fmt.Errorf("git fetch: %w", err)
	}

	localHead, err := gitOutput(ctx, repoPath, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("git rev-parse HEAD: %w", err)
	}

	remote := fmt.Sprintf("origin/%s", branch)
	remoteHead, err := gitOutput(ctx, repoPath, "rev-parse", remote)
	if err != nil {
		return nil, fmt.Errorf("git rev-parse %s: %w", remote, err)
	}

	return &GitStatus{
		HasUpdates: localHead != remoteHead,
		LocalHead:  localHead,
		RemoteHead: remoteHead,
	}, nil
}

// GitPull performs a git pull on the given repo directory.
func GitPull(repoPath, branch string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	creds := ResolveGitCredentials()
	originURL := syncOriginRemoteURLIfOverridden(ctx, repoPath, creds)

	if branch != "" {
		return runGitWith(ctx, repoPath, originURL, creds, "pull", "origin", branch)
	}
	return runGitWith(ctx, repoPath, originURL, creds, "pull")
}

// GitClone clones a repository to the given local path.
func GitClone(gitURL, localPath, branch string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	creds := ResolveGitCredentials()
	targetURL := strings.TrimSpace(gitURL)
	if _, _, ok := EffectiveGitSecret(creds); ok && creds.OverrideInline && hasURLUserInfo(targetURL) && matchesGitCredsHost(targetURL, creds.Host) {
		targetURL = stripURLUserInfo(targetURL)
	}

	args := []string{"clone"}
	if branch != "" {
		args = append(args, "--branch", branch, "--single-branch")
	}
	args = append(args, targetURL, localPath)

	cmd := buildGitAuthCommand(ctx, "", targetURL, creds, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git clone: %s: %w", RedactGitSecrets(stderr.String(), creds), err)
	}
	return nil
}

// TestGitConnection verifies connectivity and credentials using git ls-remote --heads.
func TestGitConnection(ctx context.Context, gitURL string, creds GitCredentials) error {
	targetURL := strings.TrimSpace(gitURL)
	if targetURL == "" {
		return fmt.Errorf("git_url 不能为空")
	}
	if _, _, ok := EffectiveGitSecret(creds); ok && creds.OverrideInline && hasURLUserInfo(targetURL) && matchesGitCredsHost(targetURL, creds.Host) {
		targetURL = stripURLUserInfo(targetURL)
	}

	cmd := buildGitAuthCommand(ctx, "", targetURL, creds, "ls-remote", "--heads", targetURL)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(RedactGitSecrets(stderr.String(), creds))
		if msg == "" {
			msg = RedactGitSecrets(err.Error(), creds)
		}
		return fmt.Errorf("git ls-remote failed: %s", msg)
	}
	return nil
}

// SyncGitCredentialsFile best-effort updates the git-credentials store file if present or configured.
func SyncGitCredentialsFile(creds GitCredentials) error {
	credFile := strings.TrimSpace(os.Getenv("GIT_CREDENTIALS_FILE"))
	if credFile == "" {
		const defaultCredFile = "/root/.git-credentials"
		if _, err := os.Stat(defaultCredFile); err == nil {
			credFile = defaultCredFile
		}
	}
	if credFile == "" {
		return nil
	}

	user, secret, ok := EffectiveGitSecret(creds)
	if !ok || creds.Host == "" {
		return os.WriteFile(credFile, []byte(""), 0600)
	}

	host := NormalizeGitHost(creds.Host)
	u := &url.URL{
		Scheme: "https",
		User:   url.UserPassword(user, secret),
		Host:   host,
	}
	uHTTP := &url.URL{
		Scheme: "http",
		User:   url.UserPassword(user, secret),
		Host:   host,
	}
	if dir := filepath.Dir(credFile); dir != "" {
		_ = os.MkdirAll(dir, 0700)
	}
	content := u.String() + "\n" + uHTTP.String() + "\n"
	return os.WriteFile(credFile, []byte(content), 0600)
}

func injectGitCredentials(rawURL string) string {
	return injectGitCredentialsWith(rawURL, ResolveGitCredentials())
}

func injectGitCredentialsWith(rawURL string, creds GitCredentials) string {
	rawURL = strings.TrimSpace(rawURL)
	if !isHTTPGitURL(rawURL) || !matchesGitCredsHost(rawURL, creds.Host) {
		return rawURL
	}
	user, secret, ok := EffectiveGitSecret(creds)
	if !ok {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	if u.User != nil && !creds.OverrideInline {
		return rawURL
	}
	u.User = url.UserPassword(user, secret)
	return u.String()
}

// GitCurrentHead returns the current HEAD commit hash.
func GitCurrentHead(repoPath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return gitOutput(ctx, repoPath, "rev-parse", "HEAD")
}

// ErrGitRebaseConflict is returned when git pull --rebase encounters a merge/rebase conflict.
var ErrGitRebaseConflict = errors.New("git rebase conflict")

func stripGitTargetURL(gitURL string, creds GitCredentials) string {
	targetURL := strings.TrimSpace(gitURL)
	if _, _, ok := EffectiveGitSecret(creds); ok && creds.OverrideInline && hasURLUserInfo(targetURL) && matchesGitCredsHost(targetURL, creds.Host) {
		targetURL = stripURLUserInfo(targetURL)
	}
	return targetURL
}

func gitOutputWith(ctx context.Context, dir, targetURL string, creds GitCredentials, args ...string) (string, error) {
	cmd := buildGitAuthCommand(ctx, dir, targetURL, creds, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(RedactGitSecrets(stderr.String(), creds))
		if msg == "" {
			msg = RedactGitSecrets(err.Error(), creds)
		}
		return "", fmt.Errorf("%s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(string(out)), nil
}

// GitPullRebase runs git pull --rebase origin <branch>. If the remote branch does not exist yet
// (e.g. an empty bare repository), it returns nil. On rebase conflict, it aborts the rebase
// so the working tree remains clean and returns ErrGitRebaseConflict.
func GitPullRebase(repoPath, branch string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	creds := ResolveGitCredentials()
	originURL := syncOriginRemoteURLIfOverridden(ctx, repoPath, creds)

	if branch != "" {
		heads, err := gitOutputWith(ctx, repoPath, originURL, creds, "ls-remote", "--heads", "origin", branch)
		if err == nil && strings.TrimSpace(heads) == "" {
			return nil
		}
	}

	args := []string{"pull", "--rebase"}
	if branch != "" {
		args = append(args, "origin", branch)
	}
	if err := runGitWith(ctx, repoPath, originURL, creds, args...); err != nil {
		rebaseMerge := filepath.Join(repoPath, ".git", "rebase-merge")
		rebaseApply := filepath.Join(repoPath, ".git", "rebase-apply")
		_, errMerge := os.Stat(rebaseMerge)
		_, errApply := os.Stat(rebaseApply)
		errLower := strings.ToLower(err.Error())
		if errMerge == nil || errApply == nil || strings.Contains(errLower, "conflict") || strings.Contains(errLower, "could not apply") {
			_ = rawRunGit(ctx, repoPath, "rebase", "--abort")
			return fmt.Errorf("%w: %v", ErrGitRebaseConflict, err)
		}
		return err
	}
	return nil
}

// GitCommitAndPush stages all changes, commits with the given author and message,
// pushes to origin/<branch>, and returns the new HEAD commit SHA.
// If there are no staged/unstaged changes, it returns the current HEAD SHA without committing.
func GitCommitAndPush(repoPath, branch, authorName, authorEmail, commitMsg string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := rawRunGit(ctx, repoPath, "add", "-A"); err != nil {
		return "", fmt.Errorf("git add -A: %w", err)
	}

	status, err := rawGitOutput(ctx, repoPath, "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("git status: %w", err)
	}
	if strings.TrimSpace(status) == "" {
		return GitCurrentHead(repoPath)
	}

	name := strings.TrimSpace(authorName)
	if name == "" {
		name = "openwiki-bot"
	}
	email := strings.TrimSpace(authorEmail)
	if email == "" {
		email = "openwiki@local"
	}
	msg := strings.TrimSpace(commitMsg)
	if msg == "" {
		msg = "docs: update static knowledge"
	}

	if err := rawRunGit(ctx, repoPath,
		"-c", "user.name="+name,
		"-c", "user.email="+email,
		"commit", "-m", msg,
	); err != nil {
		return "", fmt.Errorf("git commit: %w", err)
	}

	creds := ResolveGitCredentials()
	originURL := syncOriginRemoteURLIfOverridden(ctx, repoPath, creds)
	pushTarget := branch
	if pushTarget == "" {
		pushTarget = "HEAD"
	}
	if err := runGitWith(ctx, repoPath, originURL, creds, "push", "-u", "origin", pushTarget); err != nil {
		return "", fmt.Errorf("git push: %w", err)
	}

	return GitCurrentHead(repoPath)
}

// EnsureGitRepoInitialized ensures localPath is an initialized git repository pointing at gitURL.
// If localPath/.git already exists, it syncs the origin remote URL if needed.
// Otherwise it clones gitURL (branch), falling back to git init -b <branch> + remote add origin
// when the remote repository is empty (0 commits / remote branch not found).
func EnsureGitRepoInitialized(gitURL, localPath, branch string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	creds := ResolveGitCredentials()
	targetURL := stripGitTargetURL(gitURL, creds)

	if _, err := os.Stat(filepath.Join(localPath, ".git")); err == nil {
		originURL, getErr := rawGitOutput(ctx, localPath, "remote", "get-url", "origin")
		if getErr != nil {
			if targetURL != "" {
				if err := rawRunGit(ctx, localPath, "remote", "add", "origin", targetURL); err != nil {
					return fmt.Errorf("git remote add origin: %w", err)
				}
			}
		} else if targetURL != "" && originURL != targetURL {
			if err := rawRunGit(ctx, localPath, "remote", "set-url", "origin", targetURL); err != nil {
				return fmt.Errorf("git remote set-url origin: %w", err)
			}
		}
		syncOriginRemoteURLIfOverridden(ctx, localPath, creds)
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return fmt.Errorf("mkdir parent: %w", err)
	}

	cloneErr := GitClone(gitURL, localPath, branch)
	if cloneErr == nil {
		return nil
	}

	// Check if remote is empty or lacks the requested branch yet.
	heads, lsErr := gitOutputWith(ctx, "", targetURL, creds, "ls-remote", "--heads", targetURL)
	errLower := strings.ToLower(cloneErr.Error())
	isEmptyRemote := (lsErr == nil && strings.TrimSpace(heads) == "") ||
		strings.Contains(errLower, "empty repository") ||
		strings.Contains(errLower, "not found in upstream origin") ||
		strings.Contains(errLower, "couldn't find remote ref")
	if !isEmptyRemote {
		return cloneErr
	}

	_ = os.RemoveAll(localPath)
	if err := os.MkdirAll(localPath, 0o755); err != nil {
		return fmt.Errorf("mkdir localPath: %w", err)
	}
	initBranch := strings.TrimSpace(branch)
	if initBranch == "" {
		initBranch = "main"
	}
	if err := rawRunGit(ctx, localPath, "init", "-b", initBranch); err != nil {
		return fmt.Errorf("git init: %w", err)
	}
	if targetURL != "" {
		if err := rawRunGit(ctx, localPath, "remote", "add", "origin", targetURL); err != nil {
			return fmt.Errorf("git remote add origin: %w", err)
		}
	}
	return nil
}

// GitDiffNameOnly returns the list of file paths changed between fromSHA and toSHA.
func GitDiffNameOnly(repoPath, fromSHA, toSHA string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var out string
	var err error
	if fromSHA == "" || strings.Trim(fromSHA, "0") == "" {
		out, err = rawGitOutput(ctx, repoPath, "diff-tree", "--no-commit-id", "--name-only", "-r", toSHA)
	} else {
		out, err = rawGitOutput(ctx, repoPath, "diff", "--name-only", fromSHA, toSHA)
	}
	if err != nil {
		return nil, fmt.Errorf("git diff --name-only: %w", err)
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			files = append(files, trimmed)
		}
	}
	return files, nil
}

// GitDiffPatch returns the unified diff patch between fromSHA and toSHA.
func GitDiffPatch(repoPath, fromSHA, toSHA string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var out string
	var err error
	if fromSHA == "" || strings.Trim(fromSHA, "0") == "" {
		out, err = rawGitOutput(ctx, repoPath, "show", "--format=", "--patch", toSHA)
	} else {
		out, err = rawGitOutput(ctx, repoPath, "diff", fromSHA, toSHA)
	}
	if err != nil {
		return "", fmt.Errorf("git diff: %w", err)
	}
	return out, nil
}

// IsGitTrackedFile reports whether relPath (e.g. "openwiki/INSTRUCTIONS.md") is tracked in the Git index.
func IsGitTrackedFile(repoPath, relPath string) bool {
	if strings.TrimSpace(repoPath) == "" || strings.TrimSpace(relPath) == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return rawRunGit(ctx, repoPath, "ls-files", "--error-unmatch", relPath) == nil
}

// RestoreTrackedInstructionsBeforePull discards local portal-synced edits to openwiki/INSTRUCTIONS.md
// when the file is tracked by Git, preventing dirty-worktree conflicts during git pull.
func RestoreTrackedInstructionsBeforePull(repoPath string) {
	if IsGitTrackedFile(repoPath, "openwiki/INSTRUCTIONS.md") {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rawRunGit(ctx, repoPath, "checkout", "--", "openwiki/INSTRUCTIONS.md")
	}
}

func runGit(ctx context.Context, dir string, args ...string) error {
	creds := ResolveGitCredentials()
	return runGitWith(ctx, dir, "", creds, args...)
}

func runGitWith(ctx context.Context, dir, targetURL string, creds GitCredentials, args ...string) error {
	cmd := buildGitAuthCommand(ctx, dir, targetURL, creds, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(RedactGitSecrets(stderr.String(), creds))
		if msg == "" {
			msg = RedactGitSecrets(err.Error(), creds)
		}
		return fmt.Errorf("%s: %s", strings.Join(args, " "), msg)
	}
	return nil
}

func rawRunGit(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", strings.Join(args, " "), msg)
	}
	return nil
}

func rawGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitCmd(ctx, dir, args...)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

