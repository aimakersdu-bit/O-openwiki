# Plan 2: 控制面主备高可用 + Portal 双活 + 分布式 Build/QA Worker 池 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在不依赖低性能 NAS/NFS、保留块存储本地高 IOPS 的前提下，将 OpenWiki 拆分为无单点高可用架构：**Portal 双活（`2c4g × 2`）+ Orchestrator 控制面 MySQL Lease 主备（`2c4g × 2`，零 Node.js、无大块盘）+ 分布式 Build/QA Worker 池（`4c8g/8c16g × N`，各自挂本地块盘）+ 可插拔产物中心（S3/MinIO 或 MySQL 零中间件模式）**，彻底淘汰单点 24c48g 大单机。

**Architecture:**
1. 通过 `--mode=standalone|control|worker` 保留既有单机模式 100% 向后兼容；
2. 控制面采用 MySQL Lease Active-Standby 避免 MCP SSE 会话分裂、Cron 重复触发、Batch 内存态分裂与 LLMProxy 全局限流失真；
3. 构建与 QA（含单仓与虚拟项目）统一由分布式 Worker 在本地高速块盘执行，构建完成后将小体积 `static/` 与 `openwiki/*.md` 打包上传至 `ArtifactStore`；
4. 控制面 MCP `list/read_repository_doc` 与 Portal 静态服务直接读取从 `ArtifactStore` 同步的本地轻量缓存，MCP/Portal 问答通过 `qa.RemoteRouter` 按会话与仓库缓存粘性路由到目标 Worker 并透传 SSE（冷启动 Worker 自动 `git clone/fetch` + 拉取最新 `openwiki/` 包）。

**Tech Stack:** Go (`deploy/unit1-orchestrator`, `deploy/unit2-portal`), MySQL 5.7+/8.0+, Nginx, Docker Compose, 可选 S3/MinIO, `go test`.

**前置依赖:** 建议先完成 [`Plan 1: QA 守护进程内存护栏与单机安全缩容`](./2026-12-05-plan1-qa-memory-guardrails-and-downsizing.md)（Worker 侧本地 `qa.Manager` 直接复用 Plan 1 的 V8 堆上限与 LRU 淘汰能力）。  
**关联设计文档:** [`docs/superpowers/specs/2026-12-05-memory-downsizing-and-ha-architecture-design.md`](../specs/2026-12-05-memory-downsizing-and-ha-architecture-design.md)

---

## 文件改造清单

| 路径 | 动作 | 职责 |
|---|---|---|
| `deploy/schema.sql` | Modify | 新增 `cluster_leases`、`worker_nodes`、`worker_repo_cache`、`build_dispatch_queue`、`wiki_artifacts` 5 张分布式协同表 |
| `deploy/unit1-orchestrator/internal/db/cluster.go` | Create | 租约抢占/续约、Worker 心跳与筛选、构建任务原子认领、仓库缓存表与产物元数据/Blob CRUD |
| `deploy/unit1-orchestrator/internal/db/cluster_test.go` | Create | MySQL 租约抢占、超时切主、原子认领防并发冲突单测 |
| `deploy/unit1-orchestrator/internal/cluster/leader.go` | Create | Active-Standby 选主循环（3s 续约 / 10s 租约过期）、主备状态回调、HTTP Standby 拦截中间件 |
| `deploy/unit1-orchestrator/internal/cluster/leader_test.go` | Create | 选主接管、续约失败降级、`/api/health?role=active` 返回 200/503 单测 |
| `deploy/unit1-orchestrator/internal/artifact/store.go` | Create | `ArtifactStore` 接口定义（`UploadRepoBundle` / `DownloadStatic` / `DownloadWikiDocs` / `LatestVersion`） |
| `deploy/unit1-orchestrator/internal/artifact/bundle.go` | Create | 安全 tar.gz 打包与防路径穿越解包工具 |
| `deploy/unit1-orchestrator/internal/artifact/mysql_store.go` | Create | 零中间件 MySQL 产物后端（读写 `wiki_artifacts` 表 + 本地版本缓存） |
| `deploy/unit1-orchestrator/internal/artifact/s3_store.go` | Create | S3/MinIO 兼容对象存储后端（AWS SigV4 HTTP PUT/GET，无重型依赖） |
| `deploy/unit1-orchestrator/internal/artifact/store_test.go` | Create | 打包/解包安全校验、版本缓存与双后端单测 |
| `deploy/unit1-orchestrator/internal/mcp/server.go` | Modify | 注入 `QAService` 与 `ArtifactStore`；`list_repository_docs` / `read_repository_doc` 在无本地 `repos/` 时从产物缓存读取 |
| `deploy/unit1-orchestrator/internal/qa/service.go` | Create | 抽象 `QAService` 接口（`StreamChat` / `StreamProjectChat` / `Evict` / `Close`） |
| `deploy/unit1-orchestrator/internal/qa/remote_router.go` | Create | 控制面远程 QA 粘性路由器（session 亲和 → `worker_repo_cache` 亲和 → 最大空闲内存兜底 + HMAC 鉴权 + SSE 透传） |
| `deploy/unit1-orchestrator/internal/qa/remote_router_test.go` | Create | 粘性命中、故障切换兜底、SSE 透传单测 |
| `deploy/unit1-orchestrator/internal/worker/qa_handler.go` | Create | Worker 侧 `/internal/worker/qa/stream` 与 `/internal/worker/qa/project-stream` 处理器（自动冷启动 `git clone/fetch` + 拉取 `openwiki/` 包 + 建项目软链） |
| `deploy/unit1-orchestrator/internal/worker/disk_lru.go` | Create | Worker 本地高速块盘水位检测与安全 LRU 清理（跳过在建/在问仓库） |
| `deploy/unit1-orchestrator/internal/worker/runner.go` | Create | Worker 主循环：心跳上报、抢占 `build_dispatch_queue`、调现有 `Builder`、经控制面 LLMProxy 限流、上传产物包 |
| `deploy/unit1-orchestrator/internal/worker/runner_test.go` | Create | Worker 构建抢占、产物上传与磁盘 LRU 单测 |
| `deploy/unit1-orchestrator/internal/config/config.go` & `main.go` | Modify | 新增 `--mode=standalone\|control\|worker`、控制面 URL、Worker 标识、产物存储配置并完成模式装配 |
| `deploy/unit2-portal/internal/artifact/syncer.go` & `main.go` | Create/Modify | Portal 多活静态产物同步器（按 `artifact_version` 增量同步 `static/<repoID>` 到本地） |
| `deploy/docker-compose.ha.yml` & `deploy/nginx-ha.conf` | Create | 完整高可用部署编排（Portal × 2 + Control × 2 主备 + Worker × 2）与 SLB/Nginx 健康检查切主配置 |

---

### Task 1: MySQL 分布式协同表结构与数据访问层

**Files:**
- Modify: `deploy/schema.sql` (末尾追加 5 张表)
- Create: `deploy/unit1-orchestrator/internal/db/cluster.go`
- Create: `deploy/unit1-orchestrator/internal/db/cluster_test.go`

- [ ] **Step 1: 在 `deploy/schema.sql` 末尾追加 5 张分布式协同表**

```sql
-- ============================================================================
-- Unit 1 Distributed Control Plane & Worker Pool Tables (Plan 2)
-- ============================================================================

CREATE TABLE IF NOT EXISTS cluster_leases (
    lease_name       VARCHAR(128) PRIMARY KEY,
    holder_id        VARCHAR(255) NOT NULL,
    holder_endpoint  VARCHAR(512) NOT NULL DEFAULT '',
    expires_at       DATETIME NOT NULL,
    updated_at       DATETIME DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS worker_nodes (
    worker_id        VARCHAR(128) PRIMARY KEY,
    endpoint         VARCHAR(512) NOT NULL,
    status           VARCHAR(32) NOT NULL DEFAULT 'online',
    max_builds       INT NOT NULL DEFAULT 2,
    active_builds    INT NOT NULL DEFAULT 0,
    max_qa           INT NOT NULL DEFAULT 4,
    active_qa        INT NOT NULL DEFAULT 0,
    free_mem_mb      BIGINT NOT NULL DEFAULT 0,
    free_disk_mb     BIGINT NOT NULL DEFAULT 0,
    last_heartbeat   DATETIME NOT NULL,
    updated_at       DATETIME DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    INDEX idx_worker_heartbeat (status, last_heartbeat)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS worker_repo_cache (
    worker_id        VARCHAR(128) NOT NULL,
    repo_id          VARCHAR(255) NOT NULL,
    git_head         VARCHAR(128) NOT NULL DEFAULT '',
    artifact_version BIGINT NOT NULL DEFAULT 0,
    size_bytes       BIGINT NOT NULL DEFAULT 0,
    last_used_at     DATETIME NOT NULL,
    PRIMARY KEY (worker_id, repo_id),
    INDEX idx_repo_cache_lookup (repo_id, last_used_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS build_dispatch_queue (
    id               BIGINT AUTO_INCREMENT PRIMARY KEY,
    build_id         BIGINT NOT NULL,
    repo_id          VARCHAR(255) NOT NULL,
    build_mode       VARCHAR(64) NOT NULL DEFAULT 'full',
    status           VARCHAR(32) NOT NULL DEFAULT 'queued',
    worker_id        VARCHAR(128) NOT NULL DEFAULT '',
    lease_expires_at DATETIME NULL,
    attempts         INT NOT NULL DEFAULT 0,
    last_error       TEXT,
    created_at       DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at       DATETIME DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    INDEX idx_dispatch_claim (status, lease_expires_at, id),
    INDEX idx_dispatch_repo (repo_id, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS wiki_artifacts (
    repo_id          VARCHAR(255) NOT NULL,
    artifact_type    VARCHAR(32) NOT NULL, -- 'static' | 'wiki_docs'
    version          BIGINT NOT NULL,
    sha256           VARCHAR(64) NOT NULL,
    size_bytes       BIGINT NOT NULL,
    storage_backend  VARCHAR(32) NOT NULL DEFAULT 'mysql', -- 'mysql' | 's3'
    object_key       VARCHAR(512) NOT NULL DEFAULT '',
    payload          LONGBLOB NULL,
    updated_at       DATETIME DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    PRIMARY KEY (repo_id, artifact_type),
    INDEX idx_artifacts_updated (updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
```

- [ ] **Step 2: 编写 MySQL 租约抢占与任务原子认领的失败单测**

创建 `deploy/unit1-orchestrator/internal/db/cluster_test.go`：

```go
package db

import (
	"os"
	"testing"
	"time"
)

func initClusterTestDB(t *testing.T) *DB {
	t.Helper()
	dsn := os.Getenv("TEST_DB_DSN")
	if dsn == "" {
		t.Skip("skipping MySQL cluster DB test: TEST_DB_DSN not set")
	}
	if err := InitDBWithOptions(dsn, true); err != nil {
		t.Fatalf("InitDBWithOptions failed: %v", err)
	}
	return GetDB()
}

func TestLeaseAcquireRenewAndFailover(t *testing.T) {
	database := initClusterTestDB(t)
	defer CloseDB()

	leaseName := "test-control-lease-" + time.Now().Format("150405.000")
	ok, err := database.AcquireOrRenewLease(leaseName, "ctrl-1", "http://10.0.0.1:3000", 2*time.Second)
	if err != nil || !ok {
		t.Fatalf("expected ctrl-1 to acquire lease, ok=%v err=%v", ok, err)
	}

	ok2, err := database.AcquireOrRenewLease(leaseName, "ctrl-2", "http://10.0.0.2:3000", 2*time.Second)
	if err != nil || ok2 {
		t.Fatalf("expected ctrl-2 NOT to steal active lease, ok=%v err=%v", ok2, err)
	}

	time.Sleep(2500 * time.Millisecond)
	ok3, err := database.AcquireOrRenewLease(leaseName, "ctrl-2", "http://10.0.0.2:3000", 5*time.Second)
	if err != nil || !ok3 {
		t.Fatalf("expected ctrl-2 to take over expired lease, ok=%v err=%v", ok3, err)
	}
}
```

- [ ] **Step 3: 运行单测确认编译失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/db -run TestLeaseAcquireRenewAndFailover -v`  
Expected: FAIL，提示 `database.AcquireOrRenewLease undefined`。

- [ ] **Step 4: 实现 `deploy/unit1-orchestrator/internal/db/cluster.go`**

```go
package db

import (
	"database/sql"
	"fmt"
	"time"
)

type WorkerNode struct {
	WorkerID      string    `json:"worker_id"`
	Endpoint      string    `json:"endpoint"`
	Status        string    `json:"status"`
	MaxBuilds     int       `json:"max_builds"`
	ActiveBuilds  int       `json:"active_builds"`
	MaxQA         int       `json:"max_qa"`
	ActiveQA      int       `json:"active_qa"`
	FreeMemMB     int64     `json:"free_mem_mb"`
	FreeDiskMB    int64     `json:"free_disk_mb"`
	LastHeartbeat time.Time `json:"last_heartbeat"`
}

type BuildDispatchItem struct {
	ID             int64     `json:"id"`
	BuildID        int64     `json:"build_id"`
	RepoID         string    `json:"repo_id"`
	BuildMode      string    `json:"build_mode"`
	Status         string    `json:"status"`
	WorkerID       string    `json:"worker_id"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	Attempts       int       `json:"attempts"`
}

type WikiArtifactMeta struct {
	RepoID         string    `json:"repo_id"`
	ArtifactType   string    `json:"artifact_type"`
	Version        int64     `json:"version"`
	SHA256         string    `json:"sha256"`
	SizeBytes      int64     `json:"size_bytes"`
	StorageBackend string    `json:"storage_backend"`
	ObjectKey      string    `json:"object_key"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// AcquireOrRenewLease atomically acquires an expired/absent lease or renews one held by holderID.
func (d *DB) AcquireOrRenewLease(leaseName, holderID, endpoint string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	expiresAt := now.Add(ttl)

	res, err := d.conn.Exec(`
		INSERT INTO cluster_leases (lease_name, holder_id, holder_endpoint, expires_at)
		VALUES (?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			holder_endpoint = IF(holder_id = VALUES(holder_id) OR expires_at < ?, VALUES(holder_endpoint), holder_endpoint),
			expires_at      = IF(holder_id = VALUES(holder_id) OR expires_at < ?, VALUES(expires_at), expires_at),
			holder_id       = IF(holder_id = VALUES(holder_id) OR expires_at < ?, VALUES(holder_id), holder_id)
	`, leaseName, holderID, endpoint, expiresAt, now, now, now)
	if err != nil {
		return false, fmt.Errorf("upsert lease %s: %w", leaseName, err)
	}
	_ = res

	var currentHolder string
	var currentExpires time.Time
	err = d.conn.QueryRow(`SELECT holder_id, expires_at FROM cluster_leases WHERE lease_name = ?`, leaseName).
		Scan(&currentHolder, &currentExpires)
	if err != nil {
		return false, fmt.Errorf("verify lease %s: %w", leaseName, err)
	}
	return currentHolder == holderID && currentExpires.After(now), nil
}

// GetActiveLeaseEndpoint returns the active control-plane endpoint for the given lease.
func (d *DB) GetActiveLeaseEndpoint(leaseName string) (holderID, endpoint string, ok bool, err error) {
	var expiresAt time.Time
	err = d.conn.QueryRow(
		`SELECT holder_id, holder_endpoint, expires_at FROM cluster_leases WHERE lease_name = ?`,
		leaseName,
	).Scan(&holderID, &endpoint, &expiresAt)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return holderID, endpoint, expiresAt.After(time.Now().UTC()), nil
}

// UpsertWorkerHeartbeat registers or refreshes a worker node's liveness and capacity metrics.
func (d *DB) UpsertWorkerHeartbeat(w WorkerNode) error {
	_, err := d.conn.Exec(`
		INSERT INTO worker_nodes (worker_id, endpoint, status, max_builds, active_builds, max_qa, active_qa, free_mem_mb, free_disk_mb, last_heartbeat)
		VALUES (?, ?, 'online', ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			endpoint = VALUES(endpoint),
			status = 'online',
			max_builds = VALUES(max_builds),
			active_builds = VALUES(active_builds),
			max_qa = VALUES(max_qa),
			active_qa = VALUES(active_qa),
			free_mem_mb = VALUES(free_mem_mb),
			free_disk_mb = VALUES(free_disk_mb),
			last_heartbeat = VALUES(last_heartbeat)
	`, w.WorkerID, w.Endpoint, w.MaxBuilds, w.ActiveBuilds, w.MaxQA, w.ActiveQA, w.FreeMemMB, w.FreeDiskMB, time.Now().UTC())
	return err
}

// ListHealthyWorkers returns workers whose heartbeat is within maxAge.
func (d *DB) ListHealthyWorkers(maxAge time.Duration) ([]WorkerNode, error) {
	cutoff := time.Now().UTC().Add(-maxAge)
	rows, err := d.conn.Query(`
		SELECT worker_id, endpoint, status, max_builds, active_builds, max_qa, active_qa, free_mem_mb, free_disk_mb, last_heartbeat
		FROM worker_nodes
		WHERE status = 'online' AND last_heartbeat >= ?
		ORDER BY free_mem_mb DESC
	`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WorkerNode
	for rows.Next() {
		var w WorkerNode
		if err := rows.Scan(&w.WorkerID, &w.Endpoint, &w.Status, &w.MaxBuilds, &w.ActiveBuilds, &w.MaxQA, &w.ActiveQA, &w.FreeMemMB, &w.FreeDiskMB, &w.LastHeartbeat); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// UpsertWorkerRepoCache records that workerID holds a warm copy of repoID on its local block disk.
func (d *DB) UpsertWorkerRepoCache(workerID, repoID, gitHead string, artifactVersion, sizeBytes int64) error {
	_, err := d.conn.Exec(`
		INSERT INTO worker_repo_cache (worker_id, repo_id, git_head, artifact_version, size_bytes, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			git_head = VALUES(git_head),
			artifact_version = VALUES(artifact_version),
			size_bytes = VALUES(size_bytes),
			last_used_at = VALUES(last_used_at)
	`, workerID, repoID, gitHead, artifactVersion, sizeBytes, time.Now().UTC())
	return err
}

// ListWorkersHoldingRepo returns healthy worker IDs that currently cache repoID, ordered by recency.
func (d *DB) ListWorkersHoldingRepo(repoID string, heartbeatMaxAge time.Duration) ([]WorkerNode, error) {
	cutoff := time.Now().UTC().Add(-heartbeatMaxAge)
	rows, err := d.conn.Query(`
		SELECT w.worker_id, w.endpoint, w.status, w.max_builds, w.active_builds, w.max_qa, w.active_qa, w.free_mem_mb, w.free_disk_mb, w.last_heartbeat
		FROM worker_repo_cache c
		JOIN worker_nodes w ON w.worker_id = c.worker_id
		WHERE c.repo_id = ? AND w.status = 'online' AND w.last_heartbeat >= ?
		ORDER BY c.last_used_at DESC, w.free_mem_mb DESC
	`, repoID, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WorkerNode
	for rows.Next() {
		var w WorkerNode
		if err := rows.Scan(&w.WorkerID, &w.Endpoint, &w.Status, &w.MaxBuilds, &w.ActiveBuilds, &w.MaxQA, &w.ActiveQA, &w.FreeMemMB, &w.FreeDiskMB, &w.LastHeartbeat); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// EnqueueBuildDispatch appends a build task for distributed workers to claim.
func (d *DB) EnqueueBuildDispatch(buildID int64, repoID, buildMode string) (int64, error) {
	if buildMode == "" {
		buildMode = "full"
	}
	res, err := d.conn.Exec(`
		INSERT INTO build_dispatch_queue (build_id, repo_id, build_mode, status)
		VALUES (?, ?, ?, 'queued')
	`, buildID, repoID, buildMode)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ClaimNextBuildTask atomically claims one queued (or lease-expired) build task for workerID.
// Uses optimistic UPDATE so it works identically on both MySQL 5.7 and MySQL 8.0.
func (d *DB) ClaimNextBuildTask(workerID string, leaseTTL time.Duration) (*BuildDispatchItem, error) {
	now := time.Now().UTC()
	expiresAt := now.Add(leaseTTL)

	rows, err := d.conn.Query(`
		SELECT id, build_id, repo_id, build_mode, status, worker_id, attempts
		FROM build_dispatch_queue
		WHERE status = 'queued' OR (status = 'running' AND lease_expires_at < ?)
		ORDER BY id ASC
		LIMIT 5
	`, now)
	if err != nil {
		return nil, err
	}
	var candidates []BuildDispatchItem
	for rows.Next() {
		var item BuildDispatchItem
		if err := rows.Scan(&item.ID, &item.BuildID, &item.RepoID, &item.BuildMode, &item.Status, &item.WorkerID, &item.Attempts); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, item)
	}
	rows.Close()

	for _, c := range candidates {
		res, err := d.conn.Exec(`
			UPDATE build_dispatch_queue
			SET status = 'running', worker_id = ?, lease_expires_at = ?, attempts = attempts + 1
			WHERE id = ? AND (status = 'queued' OR (status = 'running' AND lease_expires_at < ?))
		`, workerID, expiresAt, c.ID, now)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			c.Status = "running"
			c.WorkerID = workerID
			c.LeaseExpiresAt = expiresAt
			c.Attempts++
			return &c, nil
		}
	}
	return nil, nil
}

// RenewBuildDispatchLease extends lease_expires_at for a long-running build task.
func (d *DB) RenewBuildDispatchLease(taskID int64, workerID string, leaseTTL time.Duration) error {
	_, err := d.conn.Exec(`
		UPDATE build_dispatch_queue
		SET lease_expires_at = ?
		WHERE id = ? AND worker_id = ? AND status = 'running'
	`, time.Now().UTC().Add(leaseTTL), taskID, workerID)
	return err
}

// CompleteBuildDispatch marks a claimed task as succeeded or failed.
func (d *DB) CompleteBuildDispatch(taskID int64, workerID, status, errMsg string) error {
	_, err := d.conn.Exec(`
		UPDATE build_dispatch_queue
		SET status = ?, last_error = ?, lease_expires_at = NULL
		WHERE id = ? AND worker_id = ?
	`, status, errMsg, taskID, workerID)
	return err
}

// SaveWikiArtifact stores metadata and optional blob payload for static or wiki_docs bundle.
func (d *DB) SaveWikiArtifact(meta WikiArtifactMeta, payload []byte) error {
	_, err := d.conn.Exec(`
		INSERT INTO wiki_artifacts (repo_id, artifact_type, version, sha256, size_bytes, storage_backend, object_key, payload)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			version = VALUES(version),
			sha256 = VALUES(sha256),
			size_bytes = VALUES(size_bytes),
			storage_backend = VALUES(storage_backend),
			object_key = VALUES(object_key),
			payload = VALUES(payload)
	`, meta.RepoID, meta.ArtifactType, meta.Version, meta.SHA256, meta.SizeBytes, meta.StorageBackend, meta.ObjectKey, payload)
	return err
}

// GetWikiArtifact fetches metadata and optional blob payload.
func (d *DB) GetWikiArtifact(repoID, artifactType string, includePayload bool) (*WikiArtifactMeta, []byte, error) {
	var meta WikiArtifactMeta
	var payload []byte
	var err error
	if includePayload {
		err = d.conn.QueryRow(`
			SELECT repo_id, artifact_type, version, sha256, size_bytes, storage_backend, object_key, updated_at, payload
			FROM wiki_artifacts
			WHERE repo_id = ? AND artifact_type = ?
		`, repoID, artifactType).Scan(&meta.RepoID, &meta.ArtifactType, &meta.Version, &meta.SHA256, &meta.SizeBytes, &meta.StorageBackend, &meta.ObjectKey, &meta.UpdatedAt, &payload)
	} else {
		err = d.conn.QueryRow(`
			SELECT repo_id, artifact_type, version, sha256, size_bytes, storage_backend, object_key, updated_at
			FROM wiki_artifacts
			WHERE repo_id = ? AND artifact_type = ?
		`, repoID, artifactType).Scan(&meta.RepoID, &meta.ArtifactType, &meta.Version, &meta.SHA256, &meta.SizeBytes, &meta.StorageBackend, &meta.ObjectKey, &meta.UpdatedAt)
	}
	if err == sql.ErrNoRows {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return &meta, payload, nil
}
```

- [ ] **Step 5: 在 `internal/db/sqlite.go` 的 `migrateSchema()` 中同步追加上述 5 张 `CREATE TABLE IF NOT EXISTS` 语句（保持 `DB_AUTO_MIGRATE=true` 一致性），并运行单测**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/db -v`  
Expected: PASS（无 `TEST_DB_DSN` 时干净 SKIP，有 MySQL 时全绿）。

- [ ] **Step 6: 提交 Task 1**

```bash
git add deploy/schema.sql deploy/unit1-orchestrator/internal/db/cluster.go deploy/unit1-orchestrator/internal/db/cluster_test.go deploy/unit1-orchestrator/internal/db/sqlite.go
git commit -m "feat(db): add MySQL tables and DAO for HA leases, workers, dispatch queue, and artifacts"
```

---

### Task 2: 控制面 Active-Standby 选主器与 Standby 流量拦截

**Files:**
- Create: `deploy/unit1-orchestrator/internal/cluster/leader.go`
- Create: `deploy/unit1-orchestrator/internal/cluster/leader_test.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`

- [ ] **Step 1: 编写选主切换与 Standby 拦截单测**

创建 `deploy/unit1-orchestrator/internal/cluster/leader_test.go`：

```go
package cluster

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type fakeLeaseStore struct {
	allow atomic.Bool
}

func (f *fakeLeaseStore) AcquireOrRenewLease(leaseName, holderID, endpoint string, ttl time.Duration) (bool, error) {
	return f.allow.Load(), nil
}

func TestLeaderElectorTransitionsAndMiddleware(t *testing.T) {
	store := &fakeLeaseStore{}
	var becameLeader, lostLeader atomic.Int32

	el := NewLeaderElector(store, "control-plane", "ctrl-1", "http://10.0.0.1:3000", 200*time.Millisecond, 50*time.Millisecond)
	el.OnBecomeLeader = func() { becameLeader.Add(1) }
	el.OnLoseLeader = func() { lostLeader.Add(1) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go el.Run(ctx)

	time.Sleep(80 * time.Millisecond)
	if el.IsLeader() {
		t.Fatalf("expected standby while store denies lease")
	}

	// Standby middleware rejects business requests with 503
	handler := el.ActiveOnlyMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/repos", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on standby, got %d", rec.Code)
	}

	// Grant lease -> becomes leader
	store.allow.Store(true)
	time.Sleep(120 * time.Millisecond)
	if !el.IsLeader() || becameLeader.Load() != 1 {
		t.Fatalf("expected active leader, isLeader=%v became=%d", el.IsLeader(), becameLeader.Load())
	}

	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/repos", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on active leader, got %d", rec2.Code)
	}

	// Revoke lease -> steps down cleanly
	store.allow.Store(false)
	time.Sleep(120 * time.Millisecond)
	if el.IsLeader() || lostLeader.Load() != 1 {
		t.Fatalf("expected step-down, isLeader=%v lost=%d", el.IsLeader(), lostLeader.Load())
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/cluster -v`  
Expected: FAIL，包尚不存在。

- [ ] **Step 3: 实现 `deploy/unit1-orchestrator/internal/cluster/leader.go`**

```go
package cluster

import (
	"context"
	"log"
	"net/http"
	"sync/atomic"
	"time"
)

type LeaseStore interface {
	AcquireOrRenewLease(leaseName, holderID, endpoint string, ttl time.Duration) (bool, error)
}

type LeaderElector struct {
	store          LeaseStore
	leaseName      string
	holderID       string
	endpoint       string
	leaseTTL       time.Duration
	renewInterval  time.Duration
	isLeader       atomic.Bool
	OnBecomeLeader func()
	OnLoseLeader   func()
}

func NewLeaderElector(store LeaseStore, leaseName, holderID, endpoint string, leaseTTL, renewInterval time.Duration) *LeaderElector {
	if leaseTTL <= 0 {
		leaseTTL = 10 * time.Second
	}
	if renewInterval <= 0 {
		renewInterval = 3 * time.Second
	}
	return &LeaderElector{
		store:         store,
		leaseName:     leaseName,
		holderID:      holderID,
		endpoint:      endpoint,
		leaseTTL:      leaseTTL,
		renewInterval: renewInterval,
	}
}

func (e *LeaderElector) IsLeader() bool {
	return e.isLeader.Load()
}

func (e *LeaderElector) Run(ctx context.Context) {
	e.tick()
	ticker := time.NewTicker(e.renewInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			if e.isLeader.Swap(false) && e.OnLoseLeader != nil {
				e.OnLoseLeader()
			}
			return
		case <-ticker.C:
			e.tick()
		}
	}
}

func (e *LeaderElector) tick() {
	ok, err := e.store.AcquireOrRenewLease(e.leaseName, e.holderID, e.endpoint, e.leaseTTL)
	if err != nil {
		log.Printf("[Cluster][Leader] lease renew error (stepping down defensively): %v", err)
		ok = false
	}
	prev := e.isLeader.Swap(ok)
	if !prev && ok {
		log.Printf("[Cluster][Leader] node %s promoted to ACTIVE (%s)", e.holderID, e.endpoint)
		if e.OnBecomeLeader != nil {
			e.OnBecomeLeader()
		}
	} else if prev && !ok {
		log.Printf("[Cluster][Leader] node %s demoted to STANDBY", e.holderID)
		if e.OnLoseLeader != nil {
			e.OnLoseLeader()
		}
	}
}

// ActiveOnlyMiddleware rejects non-health traffic with 503 when this control-plane node is Standby.
func (e *LeaderElector) ActiveOnlyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" || r.URL.Path == "/api/version" {
			next.ServeHTTP(w, r)
			return
		}
		if !e.IsLeader() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"orchestrator node is standby","role":"standby"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}
```

- [ ] **Step 4: 在 `internal/api/router.go` 支持 `SetLeaderElector(el)` 与 `/api/health?role=active`**

当 `r.URL.Query().Get("role") == "active"` 且 `s.leaderElector != nil && !s.leaderElector.IsLeader()` 时，`/api/health` 返回 HTTP `503` 及 `{"status":"standby","role":"standby"}`，否则返回 `200` 及 `{"status":"ok","role":"active"}`（`standalone` 模式始终为 `active`）。

- [ ] **Step 5: 运行单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/cluster ./internal/api -v`  
Expected: PASS。

- [ ] **Step 6: 提交 Task 2**

```bash
git add deploy/unit1-orchestrator/internal/cluster deploy/unit1-orchestrator/internal/api/router.go
git commit -m "feat(cluster): add MySQL lease Active-Standby leader elector and /api/health?role=active probe"
```

---

### Task 3: 可插拔产物中心 `ArtifactStore`（S3/MinIO + MySQL 零中间件双后端）与 MCP 文档读取解耦

**Files:**
- Create: `deploy/unit1-orchestrator/internal/artifact/store.go`
- Create: `deploy/unit1-orchestrator/internal/artifact/bundle.go`
- Create: `deploy/unit1-orchestrator/internal/artifact/mysql_store.go`
- Create: `deploy/unit1-orchestrator/internal/artifact/s3_store.go`
- Create: `deploy/unit1-orchestrator/internal/artifact/store_test.go`
- Modify: `deploy/unit1-orchestrator/internal/mcp/server.go:604-745`

- [ ] **Step 1: 编写打包/防穿越解包与产物同步缓存的失败单测**

创建 `deploy/unit1-orchestrator/internal/artifact/store_test.go`：

```go
package artifact

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPackAndExtractDirRoundTrip(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcDir, "architecture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "quickstart.md"), []byte("# Quickstart\nhello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "architecture", "overview.md"), []byte("# Arch"), 0o644); err != nil {
		t.Fatal(err)
	}

	tarBytes, sum, err := PackDirTarGz(srcDir)
	if err != nil {
		t.Fatalf("PackDirTarGz failed: %v", err)
	}
	if len(tarBytes) == 0 || len(sum) != 64 {
		t.Fatalf("unexpected bundle output len=%d sha=%q", len(tarBytes), sum)
	}

	dstDir := filepath.Join(t.TempDir(), "extracted")
	if err := ExtractTarGzAtomic(tarBytes, dstDir); err != nil {
		t.Fatalf("ExtractTarGzAtomic failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dstDir, "architecture", "overview.md"))
	if err != nil || string(got) != "# Arch" {
		t.Fatalf("expected extracted content '# Arch', got %q err=%v", string(got), err)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/artifact -v`  
Expected: FAIL，包尚不存在。

- [ ] **Step 3: 实现 `store.go`、`bundle.go`、`mysql_store.go`、`s3_store.go`**

1. `deploy/unit1-orchestrator/internal/artifact/store.go`：

```go
package artifact

import "context"

const (
	TypeStatic   = "static"
	TypeWikiDocs = "wiki_docs"
)

// Store abstracts versioned storage and local materialization of static/ and openwiki/ bundles.
type Store interface {
	UploadDir(ctx context.Context, repoID, artifactType, srcDir string, version int64) error
	// EnsureLocal syncs the latest bundle for (repoID, artifactType) into targetDir if local version is stale.
	EnsureLocal(ctx context.Context, repoID, artifactType, targetDir string) (version int64, err error)
}
```

2. `deploy/unit1-orchestrator/internal/artifact/bundle.go`：

```go
package artifact

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func PackDirTarGz(srcDir string) ([]byte, string, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	err := filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil // never pack symlinks into portable artifact bundles
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	if err := gz.Close(); err != nil {
		return nil, "", err
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]), nil
}

// ExtractTarGzAtomic extracts archive into a temp sibling directory and atomically swaps it into dstDir.
func ExtractTarGzAtomic(data []byte, dstDir string) error {
	parent := filepath.Dir(dstDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, ".extract-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		clean := filepath.Clean(hdr.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return fmt.Errorf("illegal archive path: %q", hdr.Name)
		}
		target := filepath.Join(tmpDir, clean)
		rel, err := filepath.Rel(tmpDir, target)
		if err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("archive path escapes target dir: %q", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
	}

	backup := dstDir + ".old"
	_ = os.RemoveAll(backup)
	if _, err := os.Stat(dstDir); err == nil {
		if err := os.Rename(dstDir, backup); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpDir, dstDir); err != nil {
		_ = os.Rename(backup, dstDir)
		return err
	}
	_ = os.RemoveAll(backup)
	return nil
}
```

3. `deploy/unit1-orchestrator/internal/artifact/mysql_store.go`：实现 `MySQLStore`，调用 `db.SaveWikiArtifact` / `db.GetWikiArtifact`，并在 `targetDir/.artifact_version` 记录本地已同步版本号，版本一致时直接跳过下载，版本落后时拉取并调用 `ExtractTarGzAtomic` 落盘。
4. `deploy/unit1-orchestrator/internal/artifact/s3_store.go`：实现 `S3Store`（通过 AWS SigV4 上传/下载 `<prefix>/<repoID>/<artifactType>-v<version>.tar.gz`，并同步写元数据行到 `wiki_artifacts` 表中 `storage_backend='s3', payload=NULL`）。

- [ ] **Step 4: 更新 `internal/mcp/server.go` 让 `list_repository_docs` / `read_repository_doc` 支持无本地 `repos/` 读取**

在 `Server` 结构体增加 `artifactStore artifact.Store` 与 `wikiCacheDir string`（由控制面配置传入，如 `/data/openwiki/cache/wiki_docs`）：
- 在 `handleListRepositoryDocs` 和 `handleReadRepositoryDoc` 中提取 `resolveRepoWikiDir(ctx, targetRepo)`：
  - 若 `s.artifactStore != nil` 且本地 `targetRepo.LocalPath/openwiki` 不存在（控制面无大块盘模式），调用 `s.artifactStore.EnsureLocal(ctx, targetRepo.ID, artifact.TypeWikiDocs, filepath.Join(s.wikiCacheDir, sanitizeID(targetRepo.ID)))`，直接从同步后的缓存目录读取 `.md`！
  - `standalone` 模式若本地 `targetRepo.LocalPath/openwiki` 存在，沿用原路径零改动。

- [ ] **Step 5: 运行单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/artifact ./internal/mcp -v`  
Expected: PASS。

- [ ] **Step 6: 提交 Task 3**

```bash
git add deploy/unit1-orchestrator/internal/artifact deploy/unit1-orchestrator/internal/mcp/server.go
git commit -m "feat(artifact,mcp): add pluggable ArtifactStore (MySQL/S3) and decouple MCP docs from local repos disk"
```

---

### Task 4: `QAService` 接口、控制面远程 QA 粘性路由与 Worker 侧 QA Handler

**Files:**
- Create: `deploy/unit1-orchestrator/internal/qa/service.go`
- Create: `deploy/unit1-orchestrator/internal/qa/remote_router.go`
- Create: `deploy/unit1-orchestrator/internal/qa/remote_router_test.go`
- Create: `deploy/unit1-orchestrator/internal/worker/qa_handler.go`
- Modify: `deploy/unit1-orchestrator/internal/api/router.go`, `deploy/unit1-orchestrator/internal/api/chat.go`, `deploy/unit1-orchestrator/internal/mcp/server.go`

- [ ] **Step 1: 定义 `QAService` 接口与编写 `RemoteRouter` 粘性选择/故障转移单测**

创建 `deploy/unit1-orchestrator/internal/qa/service.go`：

```go
package qa

import (
	"context"
	"io"

	"github.com/openwiki/orchestrator/internal/db"
)

// QAService is satisfied by both local *qa.Manager (standalone/worker) and *qa.RemoteRouter (control plane).
type QAService interface {
	StreamChat(ctx context.Context, repo *db.Repo, userID, sessionID, question string, outWriter io.Writer) error
	StreamProjectChat(ctx context.Context, proj *db.Project, userID, sessionID, question string, outWriter io.Writer) error
	Evict(repoID string)
	Close()
}
```

创建 `deploy/unit1-orchestrator/internal/qa/remote_router_test.go`：

```go
package qa

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openwiki/orchestrator/internal/db"
)

type fakeWorkerLookup struct {
	cached  []db.WorkerNode
	healthy []db.WorkerNode
}

func (f *fakeWorkerLookup) ListWorkersHoldingRepo(repoID string, maxAge time.Duration) ([]db.WorkerNode, error) {
	return f.cached, nil
}
func (f *fakeWorkerLookup) ListHealthyWorkers(maxAge time.Duration) ([]db.WorkerNode, error) {
	return f.healthy, nil
}

func TestRemoteRouterPrefersCachedWorkerAndStreamsSSE(t *testing.T) {
	var hitWorker string
	wCached := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitWorker = "w-cached"
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: delta\ndata: {\"text\":\"from-cached\"}\n\nevent: done\ndata: {\"fullAnswer\":\"from-cached\"}\n\n"))
	}))
	defer wCached.Close()

	wIdle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitWorker = "w-idle"
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: done\ndata: {\"fullAnswer\":\"from-idle\"}\n\n"))
	}))
	defer wIdle.Close()

	lookup := &fakeWorkerLookup{
		cached:  []db.WorkerNode{{WorkerID: "w-cached", Endpoint: wCached.URL, FreeMemMB: 2048, MaxQA: 4, ActiveQA: 1}},
		healthy: []db.WorkerNode{{WorkerID: "w-idle", Endpoint: wIdle.URL, FreeMemMB: 8192, MaxQA: 4, ActiveQA: 0}},
	}

	router := NewRemoteRouter(lookup, "test-secret")
	var out bytes.Buffer
	err := router.StreamChat(context.Background(), &db.Repo{ID: "repo-a"}, "u1", "sess-1", "hi", &out)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if hitWorker != "w-cached" || !strings.Contains(out.String(), "from-cached") {
		t.Fatalf("expected cached worker to serve request, hit=%s out=%s", hitWorker, out.String())
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/qa -run TestRemoteRouter -v`  
Expected: FAIL，提示 `NewRemoteRouter undefined`。

- [ ] **Step 3: 实现 `remote_router.go`（含 session 粘性表、缓存优先选路、HMAC-SHA256 签名头、SSE 逐行透传）与 `worker/qa_handler.go`**

1. `deploy/unit1-orchestrator/internal/qa/remote_router.go`：
   - 维护 `sessionAffinity map[string]string`（`sessionID -> workerID`，带 TTL 清理），同一多轮会话优先命中同一 Worker，保住 `.qa_homes` SQLite checkpoint 上下文。
   - 若无 session 亲和或目标 Worker 不健康，查 `ListWorkersHoldingRepo(repo.ID, 30*time.Second)` 选有可用 QA 槽位且最近命中的 Worker；若无缓存 Worker，从 `ListHealthyWorkers(30*time.Second)` 选空闲内存最多的 Worker。
   - 请求 `POST <workerEndpoint>/internal/worker/qa/stream`（或 `/project-stream`），附带 `X-OpenWiki-HMAC` 签名头，将 SSE 流实时 flush 回 `outWriter`。
   - `Evict(repoID)` 广播 `POST <workerEndpoint>/internal/worker/qa/evict` 到所有健康 Worker。

2. `deploy/unit1-orchestrator/internal/worker/qa_handler.go`：
   - 校验 `X-OpenWiki-HMAC`。
   - 收到单仓 QA 请求时：检查本地块盘是否已有 `repoID`；若缺失或 commit 落后，执行 `git clone/fetch` 到本地块盘工作目录，并调用 `artifactStore.EnsureLocal(ctx, repoID, artifact.TypeWikiDocs, filepath.Join(localRepoDir, "openwiki"))` 拉取最新 Wiki 文档，更新 `worker_repo_cache`，然后委托本地 `qa.Manager.StreamChat`（受 Plan 1 的 V8 堆上限与 LRU 保护）流式输出 SSE。
   - 收到虚拟项目 QA 请求时：查 `db.ListProjectRepos(proj.ID)`，并发补齐缺失的成员仓 + `openwiki/` 包，在本地创建/刷新软链工作区后调用本地 `qa.Manager.StreamProjectChat`。

3. 将 `api.Server` 和 `mcp.Server` 中对 `*qa.Manager` 的字段依赖改为 `qa.QAService` 接口（完全兼容原 `*qa.Manager`）。

- [ ] **Step 4: 运行单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/qa ./internal/mcp ./internal/api -v`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 4**

```bash
git add deploy/unit1-orchestrator/internal/qa deploy/unit1-orchestrator/internal/worker/qa_handler.go deploy/unit1-orchestrator/internal/api deploy/unit1-orchestrator/internal/mcp/server.go
git commit -m "feat(qa): introduce QAService interface, sticky RemoteRouter, and Worker QA cold-start handler"
```

---

### Task 5: 分布式 Worker 运行时、`--mode=standalone|control|worker` 拆分与本地块盘 LRU

**Files:**
- Create: `deploy/unit1-orchestrator/internal/worker/disk_lru.go`
- Create: `deploy/unit1-orchestrator/internal/worker/runner.go`
- Create: `deploy/unit1-orchestrator/internal/worker/runner_test.go`
- Modify: `deploy/unit1-orchestrator/internal/config/config.go`
- Modify: `deploy/unit1-orchestrator/main.go`

- [ ] **Step 1: 编写本地块盘 LRU 清理安全单测（验证绝不删除正在构建或活跃 QA 中的仓库）**

创建 `deploy/unit1-orchestrator/internal/worker/runner_test.go`：

```go
package worker

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiskLRUEvictsOldestUnpinnedRepos(t *testing.T) {
	base := t.TempDir()
	rOld := filepath.Join(base, "repo-old")
	rPinned := filepath.Join(base, "repo-pinned")
	rNew := filepath.Join(base, "repo-new")
	for _, d := range []string{rOld, rPinned, rNew} {
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "blob.bin"), make([]byte, 4096), 0o644)
	}
	now := time.Now()
	_ = os.Chtimes(rPinned, now.Add(-3*time.Hour), now.Add(-3*time.Hour))
	_ = os.Chtimes(rOld, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(rNew, now.Add(-5*time.Minute), now.Add(-5*time.Minute))

	evicted := EvictLocalReposLRU(base, map[string]bool{"repo-pinned": true}, 1)
	if len(evicted) != 1 || evicted[0] != "repo-old" {
		t.Fatalf("expected repo-old evicted while repo-pinned protected, got %v", evicted)
	}
	if _, err := os.Stat(rPinned); err != nil {
		t.Fatalf("pinned repo must not be removed")
	}
	if _, err := os.Stat(rOld); !os.IsNotExist(err) {
		t.Fatalf("expected repo-old to be removed")
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./internal/worker -v`  
Expected: FAIL，提示 `EvictLocalReposLRU undefined`。

- [ ] **Step 3: 实现 `disk_lru.go`、`runner.go` 与 `main.go` 三模式装配**

1. `deploy/unit1-orchestrator/internal/worker/disk_lru.go`：读取本地块盘使用率（`syscall.Statfs`），超过 `DiskHighWatermarkPct`（默认 80%）时按目录 `ModTime` 从旧到新驱逐非 pinned 仓库，直到回落至 `DiskLowWatermarkPct`（默认 65%）或达到单次上限；同时清理 `worker_repo_cache` 对应行。
2. `deploy/unit1-orchestrator/internal/worker/runner.go`：
   - **心跳协程（每 10s）**：上报 `worker_id`、`endpoint`、`active_builds`、`active_qa`、`free_mem_mb`（Linux `/proc/meminfo` `MemAvailable`）、`free_disk_mb` 到 `worker_nodes`。
   - **构建认领协程（并发度 `WORKER_MAX_BUILDS`，默认 2）**：
     - 调 `db.ClaimNextBuildTask(workerID, 15*time.Minute)` 抢占任务，并起租约续约协程（每 5 分钟续约，防大仓 3 小时构建被误判超时）。
     - 通过 `db.GetActiveLeaseEndpoint("control-plane")` 解析当前 Active 控制面地址，将 `Builder.SetLLMBaseURL(controlURL + "/internal/llm/v1")` 指向控制面统一限流代理。
     - 在本地块盘拉取代码并复用现有 `scheduler.Builder.BuildRepoWithContext` 执行构建。
     - 构建成功后调用 `artifactStore.UploadDir(ctx, repo.ID, artifact.TypeStatic, staticRepoDir, buildID)` 与 `artifactStore.UploadDir(ctx, repo.ID, artifact.TypeWikiDocs, wikiDir, buildID)` 上传产物，刷新 `worker_repo_cache`，并标记 `CompleteBuildDispatch(task.ID, workerID, "completed", "")`。
3. `deploy/unit1-orchestrator/main.go` 与 `config.go` 新增 `--mode` / `ORCHESTRATOR_MODE`：
   - `standalone`（默认）：100% 保持现有单机行为，零破坏性。
   - `control`：启动 `LeaderElector`，仅在 `OnBecomeLeader` 时启动 `Cron` / `BatchScheduler`（改为向 `build_dispatch_queue` 派发任务而非本地执行 CLI），`OnLoseLeader` 时停止调度；挂载 `ActiveOnlyMiddleware`、`qa.RemoteRouter` 与 `ArtifactStore`；**不启动本地 Node.js 进程**。
   - `worker`：不启动 Cron/MCP/LLMProxy；启动 `worker.Runner` 与内部 HTTP 服务（`/internal/worker/qa/*` + `/health`）。

- [ ] **Step 4: 运行全量单测确认通过**

Run: `cd /Users/bigc/openwiki/deploy/unit1-orchestrator && go test ./...`  
Expected: PASS。

- [ ] **Step 5: 提交 Task 5**

```bash
git add deploy/unit1-orchestrator/internal/worker deploy/unit1-orchestrator/internal/config/config.go deploy/unit1-orchestrator/main.go
git commit -m "feat(worker): add standalone/control/worker runtime modes, distributed build runner, and block-disk LRU"
```

---

### Task 6: Portal 双活静态产物同步器与完整 HA 部署编排

**Files:**
- Create: `deploy/unit2-portal/internal/artifact/syncer.go`
- Create: `deploy/unit2-portal/internal/artifact/syncer_test.go`
- Modify: `deploy/unit2-portal/main.go`
- Create: `deploy/docker-compose.ha.yml`
- Create: `deploy/nginx-ha.conf`

- [ ] **Step 1: 编写 Portal 静态产物增量同步单测**

创建 `deploy/unit2-portal/internal/artifact/syncer_test.go`：

```go
package artifact

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

type fakeArtifactFetcher struct {
	version int64
	fetches int
}

func (f *fakeArtifactFetcher) FetchStaticTarGz(ctx context.Context, repoID string) (int64, []byte, error) {
	f.fetches++
	return f.version, buildTestTarGz(repoID), nil
}

func (f *fakeArtifactFetcher) LatestStaticVersion(ctx context.Context, repoID string) (int64, error) {
	return f.version, nil
}

func TestSyncerSkipsWhenLocalVersionMatches(t *testing.T) {
	staticRoot := t.TempDir()
	fetcher := &fakeArtifactFetcher{version: 42}
	s := NewSyncer(staticRoot, fetcher)

	if err := s.SyncRepo(context.Background(), "demo-repo"); err != nil {
		t.Fatalf("first SyncRepo failed: %v", err)
	}
	if fetcher.fetches != 1 {
		t.Fatalf("expected 1 fetch on cold cache, got %d", fetcher.fetches)
	}
	if _, err := os.Stat(filepath.Join(staticRoot, "demo-repo", "index.html")); err != nil {
		t.Fatalf("expected index.html extracted: %v", err)
	}

	if err := s.SyncRepo(context.Background(), "demo-repo"); err != nil {
		t.Fatalf("second SyncRepo failed: %v", err)
	}
	if fetcher.fetches != 1 {
		t.Fatalf("expected cache hit with 0 additional fetches, got %d", fetcher.fetches)
	}
}
```

- [ ] **Step 2: 运行单测确认失败**

Run: `cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./internal/artifact -v`  
Expected: FAIL，包尚不存在。

- [ ] **Step 3: 实现 `deploy/unit2-portal/internal/artifact/syncer.go` 并在 `unit2-portal/main.go` 启动后台增量同步**

创建 `deploy/unit2-portal/internal/artifact/syncer.go`：

```go
package artifact

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type Fetcher interface {
	LatestStaticVersion(ctx context.Context, repoID string) (int64, error)
	FetchStaticTarGz(ctx context.Context, repoID string) (int64, []byte, error)
}

type Syncer struct {
	staticRoot string
	fetcher    Fetcher
	mu         sync.Mutex
}

func NewSyncer(staticRoot string, fetcher Fetcher) *Syncer {
	return &Syncer{staticRoot: staticRoot, fetcher: fetcher}
}

func (s *Syncer) SyncRepo(ctx context.Context, repoID string) error {
	latest, err := s.fetcher.LatestStaticVersion(ctx, repoID)
	if err != nil || latest <= 0 {
		return err
	}
	repoDir := filepath.Join(s.staticRoot, filepath.FromSlash(repoID))
	verFile := filepath.Join(repoDir, ".artifact_version")
	if raw, err := os.ReadFile(verFile); err == nil {
		if cur, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && cur >= latest {
			return nil
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	ver, tarBytes, err := s.fetcher.FetchStaticTarGz(ctx, repoID)
	if err != nil {
		return fmt.Errorf("fetch static bundle for %s: %w", repoID, err)
	}
	if err := extractTarGzAtomic(tarBytes, repoDir); err != nil {
		return fmt.Errorf("extract static bundle for %s: %w", repoID, err)
	}
	return os.WriteFile(verFile, []byte(strconv.FormatInt(ver, 10)), 0o644)
}
```

在 `deploy/unit2-portal/main.go` 启动时若配置了 `ARTIFACT_SYNC_ENABLED=true`，启动后台 goroutine 每 30 秒扫描 `wiki_artifacts` 表增量同步 `static/<repoID>`，同时在静态文件中间件命中 404 时触发单次 `SyncRepo` 按需拉取。

- [ ] **Step 4: 编写高可用部署模板 `deploy/docker-compose.ha.yml` 与 `deploy/nginx-ha.conf`**

`deploy/nginx-ha.conf` 关键配置（SLB/入口 Nginx 自动剔除 Standby 节点，10s 切主无感知）：

```nginx
upstream openwiki_portal_ha {
    server portal-1:8080 max_fails=2 fail_timeout=5s;
    server portal-2:8080 max_fails=2 fail_timeout=5s;
}

upstream openwiki_control_active {
    # Active 返回 200，Standby 返回 503，配合 proxy_next_upstream 自动将请求路由至当前 Active 节点
    server control-1:3000 max_fails=1 fail_timeout=3s;
    server control-2:3000 max_fails=1 fail_timeout=3s;
}

server {
    listen 80;

    location /mcp {
        proxy_pass http://openwiki_control_active;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_buffering off;
        proxy_read_timeout 3600s;
        proxy_next_upstream error timeout http_503;
    }

    location /api/ {
        proxy_pass http://openwiki_control_active;
        proxy_buffering off;
        proxy_read_timeout 600s;
        proxy_next_upstream error timeout http_503;
    }

    location / {
        proxy_pass http://openwiki_portal_ha;
    }
}
```

`deploy/docker-compose.ha.yml` 规划的最终目标节点规格：
- `portal-1` / `portal-2`：`2c4g × 2`（双活，本地仅 20GB 小盘缓存 `static/`）
- `control-1` / `control-2`：`2c4g × 2`（`ORCHESTRATOR_MODE=control`，MySQL Lease 主备，零 Node.js、仅 20GB 小盘缓存 `wiki_docs/`）
- `worker-1` / `worker-2`（可水平扩至 N 台）：`4c8g` 或 `8c16g × 2`（`ORCHESTRATOR_MODE=worker`，各自挂本地高速块盘，配置 `WORKER_MAX_BUILDS=2`、`QA_MAX_ACTIVE_WORKERS=4`、`OPENWIKI_NODE_MAX_OLD_SPACE_MB=2048`、`QA_NODE_MAX_OLD_SPACE_MB=1024`）

- [ ] **Step 5: 端到端 HA 故障演练验收清单**

1. **控制面切主测试**：停掉 `control-1` 容器，观察 `control-2` 日志在 ≤ 10 秒内打印 `promoted to ACTIVE`，`/api/health?role=active` 返回 `200`，MCP 与 Portal 问答自动恢复。
2. **Worker 宕机测试**：停掉正在缓存某仓库的 `worker-1`，向 MCP `ask_repository` 发起提问，验证控制面自动路由到 `worker-2`，`worker-2` 自动 `git clone` + 拉取 `openwiki/` 包并返回正确回答；构建队列中被 `worker-1` 认领但未完成的任务在租约过期后自动被 `worker-2` 接管重跑。
3. **Portal 单节点宕机测试**：停掉 `portal-1`，访问 Wiki 静态页与管理后台持续 `200 OK`。
4. **全量切换并下线原 24c48g 单机**。

- [ ] **Step 6: 运行 Portal 单测并提交 Task 6**

Run: `cd /Users/bigc/openwiki/deploy/unit2-portal && go test ./...`  
Expected: PASS。

```bash
git add deploy/unit2-portal/internal/artifact deploy/unit2-portal/main.go deploy/docker-compose.ha.yml deploy/nginx-ha.conf
git commit -m "feat(portal,deploy): add multi-active Portal artifact syncer and HA Active-Standby + Worker deployment configs"
```
