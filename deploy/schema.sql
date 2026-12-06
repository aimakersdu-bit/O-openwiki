-- OpenWiki MySQL 5.7+ / 8.0+ Baseline Schema (Unit 1 Orchestrator + Unit 2 Portal)
-- Usage:
--   1. In bank production where app DB users only have DML privileges, ask DBA to execute this file once,
--      then set DB_AUTO_MIGRATE=false for both orchestrator and portal.
--   2. Ensure DSN includes parseTime=true (e.g. user:pass@tcp(host:3306)/openwiki?parseTime=true&charset=utf8mb4).

-- ============================================================================
-- Unit 1: Orchestrator Tables
-- ============================================================================

CREATE TABLE IF NOT EXISTS repos (
    id              VARCHAR(255) PRIMARY KEY,
    name            VARCHAR(255) NOT NULL,
    git_url         VARCHAR(512) NOT NULL,
    branch          VARCHAR(255) NOT NULL DEFAULT 'main',
    local_path      VARCHAR(512) NOT NULL,
    wiki_dir        VARCHAR(512),
    static_dir      VARCHAR(512),
    schedule        VARCHAR(255) NOT NULL DEFAULT '0 2 * * *',
    status          VARCHAR(255) NOT NULL DEFAULT 'active',
    tier            VARCHAR(64) NOT NULL DEFAULT 'B',
    business_domain VARCHAR(255) NOT NULL DEFAULT '',
    last_release_at DATETIME NULL,
    volume_id           VARCHAR(255) NOT NULL DEFAULT '',
    size_bytes          BIGINT NOT NULL DEFAULT 0,
    custom_instructions MEDIUMTEXT NULL,
    knowledge_git_url   VARCHAR(512) NOT NULL DEFAULT '',
    knowledge_branch    VARCHAR(128) NOT NULL DEFAULT 'main',
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS builds (
    id                   INT AUTO_INCREMENT PRIMARY KEY,
    repo_id              VARCHAR(255) NOT NULL,
    git_head             VARCHAR(255),
    status               VARCHAR(255) NOT NULL DEFAULT 'pending',
    build_kind           VARCHAR(32) NOT NULL DEFAULT 'incremental',
    pages_updated        INT NOT NULL DEFAULT 0,
    pages_deferred       INT NOT NULL DEFAULT 0,
    started_at           DATETIME NULL,
    finished_at          DATETIME NULL,
    log                  LONGTEXT,
    error                TEXT,
    rate_limited_retries INT DEFAULT 0,
    prompt_tokens        BIGINT DEFAULT 0,
    completion_tokens    BIGINT DEFAULT 0,
    total_tokens         BIGINT DEFAULT 0,
    saved_tokens         BIGINT DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS repo_custom_pages (
    id                INT AUTO_INCREMENT PRIMARY KEY,
    repo_id           VARCHAR(191) NOT NULL,
    doc_path          VARCHAR(191) NOT NULL,
    title             VARCHAR(255) NOT NULL,
    kind              VARCHAR(32)  NOT NULL DEFAULT 'ai_dynamic',
    seed_paths        TEXT         NULL,
    prompt            MEDIUMTEXT   NULL,
    static_content    MEDIUMTEXT   NULL,
    owner             VARCHAR(128) NOT NULL DEFAULT '',
    reviewed_at       DATETIME     NULL,
    review_cycle_days INT          NOT NULL DEFAULT 90,
    last_generated_at DATETIME     NULL,
    created_at        DATETIME     DEFAULT CURRENT_TIMESTAMP,
    updated_at        DATETIME     DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    UNIQUE KEY uk_repo_custom_page (repo_id, doc_path)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS qa_sessions (
    id         INT AUTO_INCREMENT PRIMARY KEY,
    session_id VARCHAR(255),
    repo_id    VARCHAR(255) NOT NULL,
    user_id    VARCHAR(255) NOT NULL,
    question   TEXT NOT NULL,
    answer     MEDIUMTEXT,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS projects (
    id                VARCHAR(255) PRIMARY KEY,
    name              VARCHAR(255) NOT NULL,
    tri_code          VARCHAR(255) NOT NULL DEFAULT '',
    description       TEXT,
    business_domain   VARCHAR(255) NOT NULL DEFAULT '',
    architecture_md   MEDIUMTEXT,
    local_path        VARCHAR(512) NOT NULL,
    status            VARCHAR(255) NOT NULL DEFAULT 'active',
    workspace_mode    VARCHAR(32)  NOT NULL DEFAULT '',
    visibility        VARCHAR(32)  NOT NULL DEFAULT 'public',
    knowledge_git_url VARCHAR(512) NOT NULL DEFAULT '',
    knowledge_branch  VARCHAR(128) NOT NULL DEFAULT 'main',
    custom_prompt     MEDIUMTEXT   NULL,
    last_digest_hash  VARCHAR(64)  NOT NULL DEFAULT '',
    digest_dirty      TINYINT(1)   NOT NULL DEFAULT 0,
    created_at        DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at        DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS project_custom_docs (
    id                INT AUTO_INCREMENT PRIMARY KEY,
    project_id        VARCHAR(191) NOT NULL,
    doc_path          VARCHAR(191) NOT NULL,
    title             VARCHAR(255) NOT NULL DEFAULT '',
    content           MEDIUMTEXT   NOT NULL,
    owner             VARCHAR(128) NOT NULL DEFAULT '',
    reviewed_at       DATETIME     NULL,
    review_cycle_days INT          NOT NULL DEFAULT 90,
    updated_by        VARCHAR(128) NOT NULL DEFAULT '',
    created_at        DATETIME     DEFAULT CURRENT_TIMESTAMP,
    updated_at        DATETIME     DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    UNIQUE KEY uk_project_doc (project_id, doc_path)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS mcp_tokens (
    id                 INT AUTO_INCREMENT PRIMARY KEY,
    token_hash         VARCHAR(64)  NOT NULL UNIQUE,
    token_prefix       VARCHAR(16)  NOT NULL DEFAULT '',
    name               VARCHAR(128) NOT NULL DEFAULT '',
    user_id            VARCHAR(128) NOT NULL,
    role               VARCHAR(64)  NOT NULL DEFAULT 'viewer',
    authorized_domains TEXT         NOT NULL,
    revoked_at         DATETIME     NULL,
    expires_at         DATETIME     NULL,
    created_at         DATETIME     DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS project_repos (
    id         INT AUTO_INCREMENT PRIMARY KEY,
    project_id VARCHAR(255) NOT NULL,
    repo_id    VARCHAR(255) NOT NULL,
    alias_name VARCHAR(255) NOT NULL,
    role       VARCHAR(255) DEFAULT 'service',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    UNIQUE KEY uk_project_repo (project_id, repo_id),
    UNIQUE KEY uk_project_alias (project_id, alias_name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS project_qa_sessions (
    id         INT AUTO_INCREMENT PRIMARY KEY,
    session_id VARCHAR(255),
    project_id VARCHAR(255) NOT NULL,
    user_id    VARCHAR(255) NOT NULL,
    question   TEXT NOT NULL,
    answer     MEDIUMTEXT,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS batch_runs (
    id              VARCHAR(255) PRIMARY KEY,
    name            VARCHAR(255) NOT NULL,
    total_count     INT DEFAULT 0,
    processed_count INT DEFAULT 0,
    success_count   INT DEFAULT 0,
    skipped_count   INT DEFAULT 0,
    failed_count    INT DEFAULT 0,
    status          VARCHAR(255) NOT NULL DEFAULT 'pending',
    max_concurrency INT DEFAULT 2,
    night_mode_only TINYINT(1) DEFAULT 0,
    started_at      DATETIME NULL,
    finished_at     DATETIME NULL,
    created_at      DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS batch_tasks (
    id                INT AUTO_INCREMENT PRIMARY KEY,
    batch_id          VARCHAR(255) NOT NULL,
    repo_id           VARCHAR(255) NOT NULL,
    status            VARCHAR(255) NOT NULL DEFAULT 'pending',
    duration_sec      INT DEFAULT 0,
    prompt_tokens     BIGINT DEFAULT 0,
    completion_tokens BIGINT DEFAULT 0,
    total_tokens      BIGINT DEFAULT 0,
    summary           TEXT,
    error             TEXT,
    started_at        DATETIME NULL,
    finished_at       DATETIME NULL,
    UNIQUE KEY uk_batch_repo (batch_id, repo_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS daily_token_usage (
    date               VARCHAR(64) NOT NULL,
    business_domain    VARCHAR(191) NOT NULL DEFAULT '',
    prompt_tokens      BIGINT DEFAULT 0,
    completion_tokens  BIGINT DEFAULT 0,
    total_tokens       BIGINT DEFAULT 0,
    saved_tokens       BIGINT DEFAULT 0,
    build_count        INT DEFAULT 0,
    skipped_count      INT DEFAULT 0,
    throttled_count    INT DEFAULT 0,
    total_duration_sec BIGINT DEFAULT 0,
    updated_at         DATETIME DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (date, business_domain)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS system_settings (
    `key`      VARCHAR(255) PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS volumes (
    id          VARCHAR(255) PRIMARY KEY,
    mount_point VARCHAR(512) NOT NULL,
    total_bytes BIGINT NOT NULL DEFAULT 0,
    used_bytes  BIGINT NOT NULL DEFAULT 0,
    status      VARCHAR(64) NOT NULL DEFAULT 'active',
    created_at  DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at  DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS volume_migrations (
    id             INT AUTO_INCREMENT PRIMARY KEY,
    repo_id        VARCHAR(255) NOT NULL,
    from_volume_id VARCHAR(255) NOT NULL,
    to_volume_id   VARCHAR(255) NOT NULL,
    status         VARCHAR(64) NOT NULL DEFAULT 'planned',
    error          TEXT,
    started_at     DATETIME NULL,
    finished_at    DATETIME NULL,
    created_at     DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at     DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE INDEX idx_builds_repo ON builds(repo_id);
CREATE INDEX idx_qa_repo_user ON qa_sessions(repo_id, user_id);
CREATE INDEX idx_qa_session_id ON qa_sessions(session_id);
CREATE INDEX idx_project_repos_proj ON project_repos(project_id);
CREATE INDEX idx_project_qa_proj ON project_qa_sessions(project_id);
CREATE INDEX idx_project_qa_sess ON project_qa_sessions(session_id);
CREATE INDEX idx_batch_tasks_batch ON batch_tasks(batch_id);
CREATE INDEX idx_batch_tasks_status ON batch_tasks(batch_id, status);

INSERT IGNORE INTO system_settings (`key`, value) VALUES
    ('max_tpm', '0'),
    ('max_rpm', '0'),
    ('day_max_concurrency', '2'),
    ('night_max_concurrency', '4'),
    ('llm_timeout_sec', '600'),
    ('llm_proxy_max_retries', '6');

-- ============================================================================
-- Unit 2: Portal Tables
-- ============================================================================

CREATE TABLE IF NOT EXISTS sessions (
    token        VARCHAR(255) PRIMARY KEY,
    user_id      VARCHAR(255) NOT NULL,
    display_name TEXT,
    role         VARCHAR(255) DEFAULT 'user',
    created_at   DATETIME DEFAULT CURRENT_TIMESTAMP,
    expires_at   DATETIME NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS users (
    username     VARCHAR(255) PRIMARY KEY,
    display_name TEXT,
    role         VARCHAR(255) NOT NULL DEFAULT 'user',
    created_at   DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at   DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS user_domain_grants (
    username        VARCHAR(255) NOT NULL,
    business_domain VARCHAR(255) NOT NULL,
    granted_by      VARCHAR(255) NOT NULL,
    created_at      DATETIME DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (username, business_domain)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS audit_logs (
    id          INT AUTO_INCREMENT PRIMARY KEY,
    operator    VARCHAR(255) NOT NULL,
    action      VARCHAR(255) NOT NULL,
    target_type VARCHAR(255) NOT NULL,
    target_id   VARCHAR(255) NOT NULL,
    details     TEXT,
    created_at  DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS business_domains (
    id          INT AUTO_INCREMENT PRIMARY KEY,
    name        VARCHAR(255) NOT NULL UNIQUE,
    code        VARCHAR(255) DEFAULT '',
    description TEXT,
    sort_order  INT DEFAULT 0,
    status      VARCHAR(255) NOT NULL DEFAULT 'active',
    created_at  DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at  DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE INDEX idx_sessions_user ON sessions(user_id);
CREATE INDEX idx_grants_user ON user_domain_grants(username);
CREATE INDEX idx_audit_created ON audit_logs(created_at);
CREATE INDEX idx_business_domains_name ON business_domains(name);

-- ============================================================================
-- Dual-State Knowledge Governance Tables
-- ============================================================================

CREATE TABLE IF NOT EXISTS static_knowledge_docs (
    id                     VARCHAR(128) PRIMARY KEY,
    scope_type             VARCHAR(64) NOT NULL,
    scope_id               VARCHAR(255) NOT NULL DEFAULT '',
    rel_path               VARCHAR(512) NOT NULL,
    title                  VARCHAR(512) NOT NULL DEFAULT '',
    owner                  VARCHAR(255) NOT NULL DEFAULT '',
    status                 VARCHAR(64) NOT NULL DEFAULT 'active',
    review_cycle_days      INT NOT NULL DEFAULT 90,
    last_reviewed_at       DATETIME NULL,
    watch_mode             VARCHAR(64) NOT NULL DEFAULT 'none',
    watch_repos_json       TEXT,
    watch_paths_json       TEXT,
    watch_dynamic_docs_json TEXT,
    git_commit_sha         VARCHAR(128) NOT NULL DEFAULT '',
    updated_at             DATETIME DEFAULT CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS static_review_tasks (
    id                   INT AUTO_INCREMENT PRIMARY KEY,
    doc_id               VARCHAR(128) NOT NULL,
    trigger_type         VARCHAR(64) NOT NULL,
    trigger_repo_id      VARCHAR(255) NOT NULL DEFAULT '',
    trigger_commit       VARCHAR(128) NOT NULL DEFAULT '',
    changed_files_json   TEXT,
    dynamic_diff_excerpt MEDIUMTEXT,
    state                VARCHAR(64) NOT NULL DEFAULT 'open',
    resolved_by          VARCHAR(255) NOT NULL DEFAULT '',
    created_at           DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at           DATETIME DEFAULT CURRENT_TIMESTAMP,
    resolved_at          DATETIME NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS static_change_requests (
    id                   INT AUTO_INCREMENT PRIMARY KEY,
    scope_type           VARCHAR(64) NOT NULL,
    scope_id             VARCHAR(255) NOT NULL DEFAULT '',
    title                VARCHAR(512) NOT NULL DEFAULT '',
    submitter            VARCHAR(255) NOT NULL DEFAULT '',
    files_json           MEDIUMTEXT NOT NULL,
    commit_message       VARCHAR(512) NOT NULL DEFAULT '',
    status               VARCHAR(64) NOT NULL DEFAULT 'pending',
    reviewer             VARCHAR(255) NOT NULL DEFAULT '',
    review_comment       TEXT,
    published_commit_sha VARCHAR(128) NOT NULL DEFAULT '',
    created_at           DATETIME DEFAULT CURRENT_TIMESTAMP,
    reviewed_at          DATETIME NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE INDEX idx_static_docs_scope ON static_knowledge_docs(scope_type, scope_id);
CREATE INDEX idx_static_docs_status ON static_knowledge_docs(status);
CREATE INDEX idx_review_tasks_doc_state ON static_review_tasks(doc_id, state);
CREATE INDEX idx_review_tasks_state ON static_review_tasks(state);
CREATE INDEX idx_change_req_status ON static_change_requests(status);
CREATE INDEX idx_change_req_scope ON static_change_requests(scope_type, scope_id);

INSERT IGNORE INTO system_settings (`key`, value) VALUES
    ('static_knowledge_git_url', ''),
    ('static_knowledge_git_branch', 'main'),
    ('static_knowledge_sync_interval_min', '10'),
    ('static_knowledge_webhook_secret', ''),
    ('dynamic_knowledge_git_enabled', 'false'),
    ('dynamic_knowledge_git_url', ''),
    ('dynamic_knowledge_git_branch', 'main');

