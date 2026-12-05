package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

// NeedsHeavyBaselineMigration reports whether a repository will trigger a heavy
// v0.9.0 fullReview or --init rebuild (missing .page-manifest.json AND missing a
// complete .last-update.json with a readable gitHead commit).
// Legacy repos with complete .last-update.json + readable gitHead are auto-seeded
// by v0.9.0's seedRepositoryPageManifest and do NOT need heavy migration quota.
func NeedsHeavyBaselineMigration(repoPath, wikiDir string) bool {
	if strings.TrimSpace(wikiDir) == "" && strings.TrimSpace(repoPath) != "" {
		wikiDir = filepath.Join(repoPath, "openwiki")
	}
	if strings.TrimSpace(wikiDir) == "" {
		return true
	}
	manifestPath := filepath.Join(wikiDir, ".page-manifest.json")
	if fi, err := os.Stat(manifestPath); err == nil && !fi.IsDir() && fi.Size() > 2 {
		return false
	}

	raw, err := os.ReadFile(filepath.Join(wikiDir, ".last-update.json"))
	if err != nil {
		return true
	}
	var meta struct {
		Status  string `json:"status"`
		GitHead string `json:"gitHead"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return true
	}
	if meta.Status != "complete" || strings.TrimSpace(meta.GitHead) == "" {
		return true
	}
	if strings.TrimSpace(repoPath) != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := rawRunGit(ctx, repoPath, "cat-file", "-e", meta.GitHead+"^{commit}"); err != nil {
			return true
		}
	}
	return false
}

// BaselineMigrationQuota enforces a per-calendar-day cap on heavy baseline migrations,
// shared across cron and batch_scheduler and optionally persisted to system_settings.
type BaselineMigrationQuota struct {
	mu      sync.Mutex
	cap     int
	day     string
	used    int
	store   *db.DB
}

// NewBaselineMigrationQuota creates a quota guard. cap <= 0 means unlimited.
func NewBaselineMigrationQuota(dailyCap int, store *db.DB) *BaselineMigrationQuota {
	if dailyCap < 0 {
		dailyCap = 0
	}
	return &BaselineMigrationQuota{
		cap:   dailyCap,
		store: store,
	}
}

// SetCap hot-updates the daily migration cap (0 = unlimited).
func (q *BaselineMigrationQuota) SetCap(dailyCap int) {
	if dailyCap < 0 {
		dailyCap = 0
	}
	q.mu.Lock()
	q.cap = dailyCap
	q.mu.Unlock()
}

// GetCap returns the active daily migration cap.
func (q *BaselineMigrationQuota) GetCap() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.cap
}

// TryConsume attempts to consume one heavy migration slot for the calendar day of `now`.
// Returns true if allowed (or cap == 0), false if today's quota is exhausted.
func (q *BaselineMigrationQuota) TryConsume(now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cap <= 0 {
		return true
	}
	dayKey := now.UTC().Format("2006-01-02")
	if q.day != dayKey {
		q.day = dayKey
		q.used = 0
		if q.store != nil {
			if val, err := q.store.GetSetting("baseline_migration_used_"+dayKey, "0"); err == nil {
				if n, err := strconv.Atoi(val); err == nil && n > 0 {
					q.used = n
				}
			}
		}
	}
	if q.used >= q.cap {
		return false
	}
	q.used++
	if q.store != nil {
		_ = q.store.SetSetting("baseline_migration_used_"+dayKey, strconv.Itoa(q.used))
	}
	return true
}

