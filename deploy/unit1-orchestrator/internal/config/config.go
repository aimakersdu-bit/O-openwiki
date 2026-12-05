package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config holds all orchestrator configuration.
type Config struct {
	// Server settings
	ListenAddr string `json:"listen_addr"` // e.g. ":3000"

	// Paths
	OpenwikiCLI     string `json:"openwiki_cli"`      // path to openwiki binary/script
	OpenwikiDistDir string `json:"openwiki_dist_dir"`  // path to openwiki dist/ directory
	StaticOutputDir string `json:"static_output_dir"`  // e.g. "/var/www/openwiki-static"
	VendorAssetsDir string `json:"vendor_assets_dir"`  // path to pre-downloaded vendor/ assets
	ReposBaseDir    string `json:"repos_base_dir"`     // base directory for cloned repositories
	ProjectsBaseDir string `json:"projects_base_dir"`  // base directory for virtual project workspaces
	LogBaseDir      string `json:"log_base_dir"`       // base directory for logs (e.g. /data/disk_log)
	DBPath          string `json:"db_path"`             // legacy SQLite path (unused with MySQL)
	DBDSN           string `json:"db_dsn"`              // MySQL DSN, e.g. "openwiki:pass@tcp(127.0.0.1:3306)/openwiki?parseTime=true"
	DBAutoMigrate   bool   `json:"db_auto_migrate"`     // Run schema DDL on startup (default true; set DB_AUTO_MIGRATE=false in restricted bank prod)

	// OpenWiki provider settings
	OpenwikiProvider   string `json:"openwiki_provider"`     // e.g. "openai", "gemini"
	OpenwikiModel      string `json:"openwiki_model"`        // e.g. "gpt-4o"
	OpenwikiAPIKey     string `json:"openwiki_api_key"`      // LLM API key
	OpenAIUpstreamURL  string `json:"openai_upstream_url"`   // Upstream OpenAI-compatible API base URL (e.g. "https://api.openai.com/v1")
	LLMTimeoutSec      int    `json:"llm_timeout_sec"`       // Upstream first-header & CLI LLM request timeout in seconds (default 600 = 10 min)
	LLMProxyMaxRetries int    `json:"llm_proxy_max_retries"` // Max retry attempts in LLMProxy on 429/502/503/504/timeout (default 6)

	// QA settings
	MaxConcurrentQA     int    `json:"max_concurrent_qa"`        // max concurrent chat processes
	QATimeoutSec        int    `json:"qa_timeout_sec"`           // timeout per chat request in seconds
	QADaemonScript      string `json:"qa_daemon_script"`         // path to qa-daemon.js
	QASocketDir         string `json:"qa_socket_dir"`            // directory for Unix Domain Sockets
	QAIdleTimeoutSec    int    `json:"qa_idle_timeout_sec"`      // idle timeout before worker auto-exits (default 1800)
	QAMaxActiveWorkers  int    `json:"qa_max_active_workers"`    // max resident qa-daemon processes (0 = unlimited, default 4)
	QANodeMaxOldSpaceMB int    `json:"qa_node_max_old_space_mb"` // V8 --max-old-space-size in MB for qa-daemon (0 = unlimited, default 1024)

	// Language settings
	DefaultLanguage string `json:"default_language"` // default language tag for init/update/chat (e.g. "zh-CN")

	// Git Global HTTP Credentials
	GitHTTPUsername string `json:"git_http_username"`
	GitHTTPPassword string `json:"git_http_password"`
	GitHTTPToken    string `json:"git_http_token"`

	// Inter-service HMAC Authentication & Multi-repo Governance
	HMACSecret           string `json:"hmac_secret"`
	RequireHMAC          bool   `json:"require_hmac"`
	MCPAuthRequired      bool   `json:"mcp_auth_required"`
	ProjectWorkspaceMode string `json:"project_workspace_mode"`
	OpenwikiHomeDir      string `json:"openwiki_home_dir"`
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() *Config {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "/tmp"
	}
	return &Config{
		ListenAddr:       ":3000",
		OpenwikiCLI:      "openwiki",
		OpenwikiDistDir:  "",
		StaticOutputDir:  filepath.Join(home, ".openwiki", "static"),
		VendorAssetsDir:  "assets/vendor",
		ReposBaseDir:     filepath.Join(home, ".openwiki", "repos"),
		ProjectsBaseDir:  filepath.Join(home, ".openwiki", "projects"),
		LogBaseDir:       filepath.Join(home, ".openwiki", "disk_log"),
		DBPath:             "orchestrator.db",
		DBDSN:              "",
		DBAutoMigrate:      true,
		LLMTimeoutSec:      600,
		LLMProxyMaxRetries: 6,
		MaxConcurrentQA:     5,
		QATimeoutSec:        600,
		QADaemonScript:      "scripts/qa-daemon.js",
		QASocketDir:         os.TempDir(),
		QAIdleTimeoutSec:    1800,
		QAMaxActiveWorkers:  4,
		QANodeMaxOldSpaceMB: 1024,
		DefaultLanguage:      "zh-CN",
		HMACSecret:           "openwiki-hmac-shared-secret",
		ProjectWorkspaceMode: "digest",
		OpenwikiHomeDir:      filepath.Join(home, ".openwiki"),
	}
}

// Load reads configuration from a JSON file, falling back to defaults.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	defer overrideEnv(cfg)

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	// Resolve relative paths against the config file's directory.
	dir := filepath.Dir(path)
	if cfg.DBPath != "" && !filepath.IsAbs(cfg.DBPath) {
		cfg.DBPath = filepath.Join(dir, cfg.DBPath)
	}
	if cfg.VendorAssetsDir != "" && !filepath.IsAbs(cfg.VendorAssetsDir) {
		cfg.VendorAssetsDir = filepath.Join(dir, cfg.VendorAssetsDir)
	}

	return cfg, nil
}

func overrideEnv(cfg *Config) {
	if envAddr := os.Getenv("LISTEN_ADDR"); envAddr != "" {
		cfg.ListenAddr = envAddr
	}
	if envDB := os.Getenv("DB_PATH"); envDB != "" {
		cfg.DBPath = envDB
	}
	if envDSN := os.Getenv("DB_DSN"); envDSN != "" {
		cfg.DBDSN = envDSN
	}
	if envAutoMigrate := os.Getenv("DB_AUTO_MIGRATE"); envAutoMigrate != "" {
		cfg.DBAutoMigrate = envAutoMigrate != "false" && envAutoMigrate != "0"
	}
	if envStatic := os.Getenv("STATIC_OUTPUT_DIR"); envStatic != "" {
		cfg.StaticOutputDir = envStatic
	}
	if envVendor := os.Getenv("VENDOR_ASSETS_DIR"); envVendor != "" {
		cfg.VendorAssetsDir = envVendor
	}
	if envRepos := os.Getenv("REPOS_BASE_DIR"); envRepos != "" {
		cfg.ReposBaseDir = envRepos
	}
	if envLog := os.Getenv("LOG_BASE_DIR"); envLog != "" {
		cfg.LogBaseDir = envLog
	}

	// Git HTTP Credentials Overrides
	if envUser := os.Getenv("GIT_HTTP_USERNAME"); envUser != "" {
		cfg.GitHTTPUsername = envUser
	} else if envUser := os.Getenv("GIT_USERNAME"); envUser != "" {
		cfg.GitHTTPUsername = envUser
	}

	if envPass := os.Getenv("GIT_HTTP_PASSWORD"); envPass != "" {
		cfg.GitHTTPPassword = envPass
	} else if envPass := os.Getenv("GIT_PASSWORD"); envPass != "" {
		cfg.GitHTTPPassword = envPass
	}

	if envToken := os.Getenv("GIT_HTTP_TOKEN"); envToken != "" {
		cfg.GitHTTPToken = envToken
	} else if envToken := os.Getenv("GIT_TOKEN"); envToken != "" {
		cfg.GitHTTPToken = envToken
	}

	if envUpstream := os.Getenv("OPENAI_UPSTREAM_URL"); envUpstream != "" {
		cfg.OpenAIUpstreamURL = envUpstream
	} else if envBase := os.Getenv("OPENAI_BASE_URL"); envBase != "" {
		cfg.OpenAIUpstreamURL = envBase
	} else if envCompatBase := os.Getenv("OPENAI_COMPATIBLE_BASE_URL"); envCompatBase != "" {
		cfg.OpenAIUpstreamURL = envCompatBase
	}
	if cfg.OpenwikiAPIKey == "" {
		if envKey := os.Getenv("OPENAI_API_KEY"); envKey != "" {
			cfg.OpenwikiAPIKey = envKey
		} else if envCompatKey := os.Getenv("OPENAI_COMPATIBLE_API_KEY"); envCompatKey != "" {
			cfg.OpenwikiAPIKey = envCompatKey
		} else if envOwKey := os.Getenv("OPENWIKI_API_KEY"); envOwKey != "" {
			cfg.OpenwikiAPIKey = envOwKey
		}
	}
	if envSecret := os.Getenv("OPENWIKI_HMAC_SECRET"); envSecret != "" {
		cfg.HMACSecret = envSecret
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("ORCHESTRATOR_REQUIRE_HMAC"))); v == "1" || v == "true" {
		cfg.RequireHMAC = true
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("MCP_AUTH_REQUIRED"))); v == "1" || v == "true" {
		cfg.MCPAuthRequired = true
	}
	if v := strings.TrimSpace(os.Getenv("OPENWIKI_PROJECT_WORKSPACE_MODE")); v != "" {
		cfg.ProjectWorkspaceMode = v
	}
	if v := strings.TrimSpace(os.Getenv("OPENWIKI_CONFIG_DIR")); v != "" {
		cfg.OpenwikiHomeDir = v
	} else if v := strings.TrimSpace(os.Getenv("OPENWIKI_HOME")); v != "" {
		cfg.OpenwikiHomeDir = v
	}
	if envTimeout := os.Getenv("LLM_TIMEOUT_SEC"); envTimeout != "" {
		if sec, err := strconv.Atoi(envTimeout); err == nil && sec > 0 {
			cfg.LLMTimeoutSec = sec
		}
	} else if envOwTimeout := os.Getenv("OPENWIKI_LLM_TIMEOUT_SEC"); envOwTimeout != "" {
		if sec, err := strconv.Atoi(envOwTimeout); err == nil && sec > 0 {
			cfg.LLMTimeoutSec = sec
		}
	}
	if envRetries := os.Getenv("LLM_PROXY_MAX_RETRIES"); envRetries != "" {
		if n, err := strconv.Atoi(envRetries); err == nil && n >= 0 {
			cfg.LLMProxyMaxRetries = n
		}
	}
	if envIdle := os.Getenv("QA_IDLE_TIMEOUT_SEC"); envIdle != "" {
		if sec, err := strconv.Atoi(envIdle); err == nil && sec > 0 {
			cfg.QAIdleTimeoutSec = sec
		}
	}
	if envMaxWorkers := os.Getenv("QA_MAX_ACTIVE_WORKERS"); envMaxWorkers != "" {
		if n, err := strconv.Atoi(envMaxWorkers); err == nil && n >= 0 {
			cfg.QAMaxActiveWorkers = n
		}
	}
	if envMaxMem := os.Getenv("QA_NODE_MAX_OLD_SPACE_MB"); envMaxMem != "" {
		if mb, err := strconv.Atoi(envMaxMem); err == nil && mb >= 0 {
			cfg.QANodeMaxOldSpaceMB = mb
		}
	}

	readDotEnvFallback(cfg)
}

func readDotEnvFallback(cfg *Config) {
	if cfg.OpenAIUpstreamURL != "" && cfg.OpenwikiAPIKey != "" {
		return
	}
	dotEnvPath := os.Getenv("OPENWIKI_HOME")
	if dotEnvPath != "" {
		dotEnvPath = filepath.Join(dotEnvPath, ".env")
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		dotEnvPath = filepath.Join(home, ".openwiki", ".env")
	}
	if dotEnvPath == "" {
		return
	}
	data, err := os.ReadFile(dotEnvPath)
	if err != nil {
		return
	}
	lines := strings.Split(string(data), "\n")
	envMap := make(map[string]string)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 {
			k := strings.TrimSpace(parts[0])
			v := strings.TrimSpace(parts[1])
			v = strings.Trim(v, `"'`)
			envMap[k] = v
		}
	}
	if cfg.OpenAIUpstreamURL == "" {
		if u := envMap["OPENAI_UPSTREAM_URL"]; u != "" {
			cfg.OpenAIUpstreamURL = u
		} else if u := envMap["OPENAI_COMPATIBLE_BASE_URL"]; u != "" {
			cfg.OpenAIUpstreamURL = u
		} else if u := envMap["OPENAI_BASE_URL"]; u != "" {
			cfg.OpenAIUpstreamURL = u
		}
	}
	if cfg.OpenwikiAPIKey == "" {
		if k := envMap["OPENAI_COMPATIBLE_API_KEY"]; k != "" {
			cfg.OpenwikiAPIKey = k
		} else if k := envMap["OPENAI_API_KEY"]; k != "" {
			cfg.OpenwikiAPIKey = k
		} else if k := envMap["OPENWIKI_API_KEY"]; k != "" {
			cfg.OpenwikiAPIKey = k
		}
	}
	if cfg.OpenwikiProvider == "" {
		if p := envMap["OPENWIKI_PROVIDER"]; p != "" {
			cfg.OpenwikiProvider = p
		}
	}
	if cfg.OpenwikiModel == "" {
		if m := envMap["OPENWIKI_MODEL_ID"]; m != "" {
			cfg.OpenwikiModel = m
		} else if m := envMap["OPENWIKI_MODEL"]; m != "" {
			cfg.OpenwikiModel = m
		}
	}
}
