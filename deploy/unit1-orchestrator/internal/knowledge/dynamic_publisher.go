package knowledge

import (
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
	"github.com/openwiki/orchestrator/internal/scheduler"
)

const (
	defaultDynamicDebounceWindow = 5 * time.Second
	dynamicEventBufferCap        = 256
	dynamicPushMaxRetries        = 3
)

// DynamicPublishEvent describes a completed dynamic wiki update to be published to the dynamic hub repo.
type DynamicPublishEvent struct {
	ScopeType    string
	ScopeID      string
	WikiDir      string
	CommitSHA    string
	ChangedFiles []string
	PagesUpdated int
}

// DynamicGitPublisher coalesces concurrent dynamic wiki updates in a single background goroutine
// and publishes them to the configured dynamic knowledge Git repository without push conflicts.
type DynamicGitPublisher struct {
	mu               sync.Mutex
	publishMu        sync.Mutex
	hubBase          string
	dynamicHubDir    string
	debounceWindow   time.Duration
	enabled          bool
	gitURL           string
	branch           string
	eventsCh         chan DynamicPublishEvent
	flushCh          chan chan error
	stopCh           chan struct{}
	doneCh           chan struct{}
	started          bool
	stopping         bool
	onBatchPublished func(events []DynamicPublishEvent, diffByScope map[string]string)
}

// NewDynamicGitPublisher constructs a DynamicGitPublisher rooted at hubBase.
// If debounceWindow <= 0, it defaults to 5 seconds.
func NewDynamicGitPublisher(hubBase string, debounceWindow time.Duration) *DynamicGitPublisher {
	if debounceWindow <= 0 {
		debounceWindow = defaultDynamicDebounceWindow
	}
	return &DynamicGitPublisher{
		hubBase:        hubBase,
		dynamicHubDir:  filepath.Join(hubBase, "dynamic-hub"),
		debounceWindow: debounceWindow,
		branch:         "main",
		eventsCh:       make(chan DynamicPublishEvent, dynamicEventBufferCap),
		flushCh:        make(chan chan error, 8),
	}
}

// Configure updates the publisher's remote Git settings.
func (p *DynamicGitPublisher) Configure(enabled bool, gitURL, branch string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enabled = enabled
	p.gitURL = strings.TrimSpace(gitURL)
	b := strings.TrimSpace(branch)
	if b == "" {
		b = "main"
	}
	p.branch = b
}

// SetOnBatchPublished registers a callback invoked after each successful batch publish.
func (p *DynamicGitPublisher) SetOnBatchPublished(fn func(events []DynamicPublishEvent, diffByScope map[string]string)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onBatchPublished = fn
}

// Start launches the background coalescing goroutine if it is not already running.
func (p *DynamicGitPublisher) Start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return
	}
	p.started = true
	p.stopping = false
	p.stopCh = make(chan struct{})
	p.doneCh = make(chan struct{})
	go p.loop(p.stopCh, p.doneCh)
}

// Stop flushes any pending events and stops the background goroutine.
func (p *DynamicGitPublisher) Stop() {
	p.mu.Lock()
	if !p.started {
		p.mu.Unlock()
		return
	}
	doneCh := p.doneCh
	if !p.stopping {
		p.stopping = true
		close(p.stopCh)
	}
	p.mu.Unlock()

	<-doneCh

	p.mu.Lock()
	p.started = false
	p.stopping = false
	p.mu.Unlock()
}

// Enqueue queues a dynamic publish event for coalesced publishing.
func (p *DynamicGitPublisher) Enqueue(ev DynamicPublishEvent) {
	select {
	case p.eventsCh <- ev:
	default:
		log.Printf("[dynamic-git-publisher] event buffer full (%d); dropping event for %s/%s",
			dynamicEventBufferCap, ev.ScopeType, ev.ScopeID)
	}
}

// FlushNow drains all currently queued events and publishes them synchronously.
func (p *DynamicGitPublisher) FlushNow() error {
	p.mu.Lock()
	started := p.started
	stopping := p.stopping
	stopCh := p.stopCh
	doneCh := p.doneCh
	p.mu.Unlock()

	if !started || stopping {
		if doneCh != nil {
			<-doneCh
		}
		pending := make(map[string]DynamicPublishEvent)
		p.drainEvents(pending)
		return p.publishBatch(pending)
	}

	reply := make(chan error, 1)
	select {
	case p.flushCh <- reply:
	case <-stopCh:
		<-doneCh
		return nil
	case <-doneCh:
		return nil
	}
	select {
	case err := <-reply:
		return err
	case <-doneCh:
		return nil
	}
}

func (p *DynamicGitPublisher) loop(stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)

	pending := make(map[string]DynamicPublishEvent)
	var timer *time.Timer
	var timerC <-chan time.Time

	resetTimer := func() {
		if timer == nil {
			timer = time.NewTimer(p.debounceWindow)
			timerC = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(p.debounceWindow)
		timerC = timer.C
	}

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerC = nil
		}
	}

	for {
		select {
		case ev := <-p.eventsCh:
			mergePendingEvent(pending, ev)
			p.drainEvents(pending)
			resetTimer()

		case <-timerC:
			timerC = nil
			p.drainEvents(pending)
			if len(pending) > 0 {
				if err := p.publishBatch(pending); err != nil {
					log.Printf("[dynamic-git-publisher] batch publish failed: %v", err)
				}
				pending = make(map[string]DynamicPublishEvent)
			}

		case reply := <-p.flushCh:
			stopTimer()
			p.drainEvents(pending)
			err := p.publishBatch(pending)
			pending = make(map[string]DynamicPublishEvent)
			reply <- err

		case <-stopCh:
			stopTimer()
			p.drainEvents(pending)
			if len(pending) > 0 {
				if err := p.publishBatch(pending); err != nil {
					log.Printf("[dynamic-git-publisher] batch publish failed: %v", err)
				}
			}
			return
		}
	}
}

func (p *DynamicGitPublisher) drainEvents(pending map[string]DynamicPublishEvent) {
	for {
		select {
		case ev := <-p.eventsCh:
			mergePendingEvent(pending, ev)
		default:
			return
		}
	}
}

func mergePendingEvent(pending map[string]DynamicPublishEvent, ev DynamicPublishEvent) {
	if strings.TrimSpace(ev.ScopeType) == "" {
		ev.ScopeType = "repo"
	}
	key := ev.ScopeType + "|" + ev.ScopeID
	existing, ok := pending[key]
	if !ok {
		pending[key] = ev
		return
	}
	if strings.TrimSpace(ev.WikiDir) != "" {
		existing.WikiDir = ev.WikiDir
	}
	if strings.TrimSpace(ev.CommitSHA) != "" {
		existing.CommitSHA = ev.CommitSHA
	}
	existing.PagesUpdated += ev.PagesUpdated
	existing.ChangedFiles = unionStrings(existing.ChangedFiles, ev.ChangedFiles)
	pending[key] = existing
}

func unionStrings(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range b {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (p *DynamicGitPublisher) publishBatch(pending map[string]DynamicPublishEvent) error {
	if len(pending) == 0 {
		return nil
	}

	p.publishMu.Lock()
	defer p.publishMu.Unlock()

	p.mu.Lock()
	enabled := p.enabled
	gitURL := p.gitURL
	branch := p.branch
	callback := p.onBatchPublished
	p.mu.Unlock()

	if !enabled || gitURL == "" {
		return nil
	}

	events := make([]DynamicPublishEvent, 0, len(pending))
	for _, ev := range pending {
		events = append(events, ev)
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].ScopeType != events[j].ScopeType {
			return events[i].ScopeType < events[j].ScopeType
		}
		return events[i].ScopeID < events[j].ScopeID
	})

	if err := scheduler.EnsureGitRepoInitialized(gitURL, p.dynamicHubDir, branch); err != nil {
		return fmt.Errorf("init dynamic-hub: %w", err)
	}
	if err := scheduler.GitPullRebase(p.dynamicHubDir, branch); err != nil {
		return fmt.Errorf("pull dynamic-hub: %w", err)
	}

	beforeSHA, _ := scheduler.GitCurrentHead(p.dynamicHubDir)

	scopeRels := make([]string, 0, len(events))
	scopeLabels := make([]string, 0, len(events))
	for _, ev := range events {
		scopeRel, err := ScopeRootRel(ev.ScopeType, ev.ScopeID)
		if err != nil {
			return fmt.Errorf("invalid scope (%s/%s): %w", ev.ScopeType, ev.ScopeID, err)
		}
		targetDir := filepath.Join(p.dynamicHubDir, filepath.FromSlash(scopeRel))
		if err := syncDynamicWikiDir(ev.WikiDir, targetDir); err != nil {
			return fmt.Errorf("sync dynamic wiki for %s: %w", scopeRel, err)
		}
		scopeRels = append(scopeRels, scopeRel)
		scopeLabels = append(scopeLabels, ev.ScopeID)
	}

	commitMsg := fmt.Sprintf("docs(dynamic): update %s", strings.Join(scopeLabels, ", "))
	afterSHA, err := commitAndPushWithRetry(p.dynamicHubDir, branch, commitMsg, dynamicPushMaxRetries)
	if err != nil {
		return err
	}

	diffByScope := make(map[string]string)
	if afterSHA != "" && afterSHA != beforeSHA {
		if patch, diffErr := scheduler.GitDiffPatch(p.dynamicHubDir, beforeSHA, afterSHA); diffErr == nil && patch != "" {
			if len(scopeRels) == 1 {
				diffByScope[scopeRels[0]] = db.TruncateDiffExcerpt(patch, db.MaxDiffExcerptBytes)
			} else {
				for _, scopeRel := range scopeRels {
					if scoped := filterDiffByPrefix(patch, scopeRel+"/"); scoped != "" {
						diffByScope[scopeRel] = db.TruncateDiffExcerpt(scoped, db.MaxDiffExcerptBytes)
					}
				}
			}
		}
	}

	if callback != nil {
		callback(events, diffByScope)
	}
	return nil
}

func commitAndPushWithRetry(repoPath, branch, commitMsg string, maxRetries int) (string, error) {
	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			_ = scheduler.GitPullRebase(repoPath, branch)
			time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
		}
		sha, err := scheduler.GitCommitAndPush(repoPath, branch, "openwiki-bot", "openwiki@local", commitMsg)
		if err == nil {
			return sha, nil
		}
		lastErr = err
	}
	return "", fmt.Errorf("git commit and push failed after %d attempts: %w", maxRetries, lastErr)
}

func syncDynamicWikiDir(srcWikiDir, dstScopeDir string) error {
	if strings.TrimSpace(srcWikiDir) == "" {
		return nil
	}
	info, err := os.Stat(srcWikiDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("wiki dir %q is not a directory", srcWikiDir)
	}

	if err := os.RemoveAll(dstScopeDir); err != nil {
		return err
	}
	if err := os.MkdirAll(dstScopeDir, 0o755); err != nil {
		return err
	}

	return filepath.WalkDir(srcWikiDir, func(srcPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcWikiDir, srcPath)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "knowledge" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".md") && name != ".last-update.json" {
			return nil
		}
		dstPath := filepath.Join(dstScopeDir, rel)
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}
		return copyFileContents(srcPath, dstPath)
	})
}

func copyFileContents(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func filterDiffByPrefix(unifiedDiff, prefix string) string {
	lines := strings.Split(unifiedDiff, "\n")
	var b strings.Builder
	include := false
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			include = strings.Contains(line, " a/"+prefix) || strings.Contains(line, " b/"+prefix)
		}
		if include {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}
