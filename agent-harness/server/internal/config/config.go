// Package config loads local-only configuration from .env and environment variables.
// Secrets never appear in YAML files or logs.
package config

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"gopkg.in/yaml.v3"
)

// Config is the effective runtime configuration.
type Config struct {
	Server struct {
		Addr            string `yaml:"addr"`
		LocalToken      string `yaml:"-"` // from HARNESS_LOCAL_TOKEN only
		ReadTimeoutSec  int    `yaml:"read_timeout_sec"`
		WriteTimeoutSec int    `yaml:"write_timeout_sec"`
	} `yaml:"server"`

	Model struct {
		Policy string `yaml:"policy"`
		Remote struct {
			BaseURL string `yaml:"base_url"`
			Model   string `yaml:"model"`
			APIKey  string `yaml:"-"`
		} `yaml:"remote"`
		Local struct {
			BaseURL string `yaml:"base_url"`
			Model   string `yaml:"model"`
			APIKey  string `yaml:"-"`
		} `yaml:"local"`
	} `yaml:"model"`

	Budget contract.BudgetSpec `yaml:"budget"`

	RateLimit struct {
		RPM                float64 `yaml:"rpm"`
		TPM                int     `yaml:"tpm"`
		MaxConcurrentTasks int     `yaml:"max_concurrent_tasks"`
	} `yaml:"ratelimit"`

	Storage struct {
		SQLitePath string `yaml:"sqlite_path"`
	} `yaml:"storage"`

	Ledger struct {
		TTLSec           int `yaml:"ttl_sec"`
		MaxTasks         int `yaml:"max_tasks"`
		SweepIntervalSec int `yaml:"sweep_interval_sec"`
	} `yaml:"ledger"`

	Pprof struct {
		Enabled bool   `yaml:"enabled"`
		Addr    string `yaml:"addr"`
	} `yaml:"pprof"`

	Cluster struct {
		Enabled          bool   `yaml:"enabled"`
		ReplicaID        string `yaml:"replica_id"`
		RedisAddr        string `yaml:"redis_addr"`
		PostgresDSN      string `yaml:"-"` // from HARNESS_POSTGRES_DSN only
		LeaseTTLSec      int    `yaml:"lease_ttl_sec"`
		RenewIntervalSec int    `yaml:"renew_interval_sec"`
		AutoTakeover     bool   `yaml:"auto_takeover"`
		MaxAttempts      int    `yaml:"max_attempts"`
	} `yaml:"cluster"`
}

// Load reads optional .env then optional YAML file, with environment variables taking precedence.
func Load(yamlPath string) (*Config, error) {
	_ = LoadDotEnv(".env")

	cfg := &Config{}
	defaults(cfg)

	if yamlPath != "" {
		if data, err := os.ReadFile(yamlPath); err == nil {
			if err := yaml.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("parse %s: %w", yamlPath, err)
			}
		}
	}

	// Environment overrides (secrets only ever come from here)
	overrideEnv(cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func defaults(c *Config) {
	c.Server.Addr = "127.0.0.1:8080"
	c.Server.ReadTimeoutSec = 30
	c.Server.WriteTimeoutSec = 3600
	c.Model.Policy = "hybrid"
	c.Model.Remote.BaseURL = "https://api.deepseek.com/v1"
	c.Model.Remote.Model = "deepseek-chat"
	c.Model.Local.BaseURL = "http://127.0.0.1:11434/v1"
	c.Model.Local.Model = "qwen2.5:3b-instruct"
	c.Model.Local.APIKey = "ollama"
	c.Budget = contract.DefaultBudget()
	c.RateLimit.RPM = 30
	c.RateLimit.TPM = 60000
	c.RateLimit.MaxConcurrentTasks = 4
	c.Storage.SQLitePath = "./data/harness.db"
	c.Ledger.TTLSec = int(budget.DefaultTaskTTL / time.Second)
	c.Ledger.MaxTasks = budget.DefaultMaxTasks
	c.Ledger.SweepIntervalSec = int(budget.DefaultSweepInterval / time.Second)
	c.Pprof.Enabled = true
	c.Pprof.Addr = "127.0.0.1:6060"
	c.Cluster.Enabled = false
	c.Cluster.RedisAddr = "127.0.0.1:6379"
	c.Cluster.LeaseTTLSec = 30
	c.Cluster.RenewIntervalSec = 10
	c.Cluster.AutoTakeover = true
	c.Cluster.MaxAttempts = 3
}

func overrideEnv(c *Config) {
	setStr(&c.Server.Addr, "HARNESS_ADDR")
	setStr(&c.Server.LocalToken, "HARNESS_LOCAL_TOKEN")
	setStr(&c.Model.Policy, "MODEL_POLICY")
	setStr(&c.Model.Remote.BaseURL, "REMOTE_BASE_URL")
	setStr(&c.Model.Remote.APIKey, "REMOTE_API_KEY")
	setStr(&c.Model.Remote.Model, "REMOTE_MODEL")
	setStr(&c.Model.Local.BaseURL, "LOCAL_BASE_URL")
	setStr(&c.Model.Local.APIKey, "LOCAL_API_KEY")
	setStr(&c.Model.Local.Model, "LOCAL_MODEL")
	setStr(&c.Storage.SQLitePath, "HARNESS_SQLITE_PATH")
	setInt(&c.Ledger.TTLSec, "HARNESS_LEDGER_TTL_SEC")
	setInt(&c.Ledger.MaxTasks, "HARNESS_LEDGER_MAX_TASKS")
	setInt(&c.Ledger.SweepIntervalSec, "HARNESS_LEDGER_SWEEP_INTERVAL_SEC")
	setStr(&c.Pprof.Addr, "HARNESS_PPROF_ADDR")
	setBool(&c.Pprof.Enabled, "HARNESS_PPROF_ENABLED")
	setBool(&c.Cluster.Enabled, "HARNESS_CLUSTER_ENABLED")
	setStr(&c.Cluster.ReplicaID, "HARNESS_REPLICA_ID")
	setStr(&c.Cluster.RedisAddr, "HARNESS_REDIS_ADDR")
	setStr(&c.Cluster.PostgresDSN, "HARNESS_POSTGRES_DSN")
	setInt(&c.Cluster.LeaseTTLSec, "HARNESS_LEASE_TTL_SEC")
	setInt(&c.Cluster.RenewIntervalSec, "HARNESS_LEASE_RENEW_INTERVAL_SEC")
	setBool(&c.Cluster.AutoTakeover, "HARNESS_CLUSTER_AUTO_TAKEOVER")
	setInt(&c.Cluster.MaxAttempts, "HARNESS_CLUSTER_MAX_ATTEMPTS")
	setInt(&c.Budget.MaxSteps, "MAX_STEPS")
	setInt(&c.Budget.MaxTokens, "MAX_TOKENS")
	setInt(&c.Budget.MaxWallClockSec, "MAX_WALL_CLOCK_SEC")
	setInt(&c.RateLimit.TPM, "TPM_LIMIT")
	setInt(&c.RateLimit.MaxConcurrentTasks, "MAX_CONCURRENT_TASKS")
	if v := os.Getenv("RPM_LIMIT"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			c.RateLimit.RPM = f
		}
	}
}

var replicaIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// IsLoopbackAddr reports whether addr binds to a local loopback interface.
func IsLoopbackAddr(addr string) bool {
	return strings.HasPrefix(addr, "127.0.0.1:") || strings.HasPrefix(addr, "localhost:")
}

// IsLoopbackHost reports whether host is a loopback hostname or IPv4 address.
func IsLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "localhost"
}

// Validate enforces local-only binding and a known routing policy.
func (c *Config) Validate() error {
	if !IsLoopbackAddr(c.Server.Addr) {
		return fmt.Errorf("server addr must bind loopback only, got %q", c.Server.Addr)
	}
	if c.Pprof.Enabled && !IsLoopbackAddr(c.Pprof.Addr) {
		return fmt.Errorf("pprof addr must bind loopback only, got %q", c.Pprof.Addr)
	}
	if c.Ledger.TTLSec <= 0 || c.Ledger.MaxTasks <= 0 || c.Ledger.SweepIntervalSec <= 0 {
		return fmt.Errorf("ledger ttl/max_tasks/sweep_interval must be positive")
	}
	if c.Cluster.Enabled {
		if c.Cluster.ReplicaID == "" || !replicaIDPattern.MatchString(c.Cluster.ReplicaID) {
			return fmt.Errorf("cluster replica_id must be set and match [A-Za-z0-9._-]")
		}
		if !IsLoopbackAddr(c.Cluster.RedisAddr) {
			return fmt.Errorf("cluster redis_addr must bind loopback only, got %q", c.Cluster.RedisAddr)
		}
		u, err := url.Parse(c.Cluster.PostgresDSN)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || !IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("cluster postgres_dsn must use a loopback postgres URL")
		}
		if c.Cluster.LeaseTTLSec <= 0 || c.Cluster.RenewIntervalSec <= 0 {
			return fmt.Errorf("cluster lease_ttl_sec/renew_interval_sec must be positive")
		}
		if c.Cluster.MaxAttempts < 1 {
			return fmt.Errorf("cluster max_attempts must be positive")
		}
	}
	switch c.Model.Policy {
	case "remote_only", "local_only", "hybrid":
	default:
		return fmt.Errorf("unknown MODEL_POLICY: %q", c.Model.Policy)
	}
	if c.Budget.MaxSteps <= 0 || c.Budget.MaxTokens <= 0 || c.Budget.MaxWallClockSec <= 0 {
		return fmt.Errorf("budget ceilings must be positive")
	}
	return nil
}

// LoadDotEnv parses KEY=VALUE lines without overriding existing env vars.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, v)
		}
	}
	return sc.Err()
}

func setStr(dst *string, key string) {
	if v := os.Getenv(key); v != "" {
		*dst = v
	}
}

func setInt(dst *int, key string) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}

func setBool(dst *bool, key string) {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
		}
	}
}
