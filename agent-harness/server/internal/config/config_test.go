package config

import (
	"os"
	"testing"
)

func TestValidateRejectsPublicBind(t *testing.T) {
	c := &Config{}
	defaults(c)
	c.Server.Addr = "0.0.0.0:8080"
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for non-loopback bind")
	}
}

func TestValidateDefaults(t *testing.T) {
	c := &Config{}
	defaults(c)
	if err := c.Validate(); err != nil {
		t.Fatalf("defaults should be valid: %v", err)
	}
	if c.Model.Policy != "hybrid" || c.Budget.MaxSteps != 12 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestLoadDotEnvNoOverride(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/.env"
	if err := os.WriteFile(path, []byte("HARNESS_TEST_KEY=fromfile\n# comment\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HARNESS_TEST_KEY", "fromenv")
	if err := LoadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("HARNESS_TEST_KEY"); got != "fromenv" {
		t.Fatalf("existing env must win, got %q", got)
	}
}

func TestValidateLedgerAndPprofDefaults(t *testing.T) {
	c := &Config{}
	defaults(c)
	if err := c.Validate(); err != nil {
		t.Fatalf("defaults should be valid: %v", err)
	}
	if c.Ledger.TTLSec != 600 || c.Ledger.MaxTasks != 4096 || c.Ledger.SweepIntervalSec != 60 {
		t.Fatalf("unexpected ledger defaults: %+v", c.Ledger)
	}
	if !c.Pprof.Enabled || !IsLoopbackAddr(c.Pprof.Addr) {
		t.Fatalf("unexpected pprof defaults: %+v", c.Pprof)
	}

	c.Pprof.Addr = "0.0.0.0:6060"
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for public pprof bind")
	}
	c.Pprof.Addr = "127.0.0.1:6060"
	c.Ledger.TTLSec = 0
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for non-positive ledger TTL")
	}
}

func TestLoadEnvOverridesLedgerAndPprof(t *testing.T) {
	t.Setenv("HARNESS_LEDGER_TTL_SEC", "120")
	t.Setenv("HARNESS_LEDGER_MAX_TASKS", "64")
	t.Setenv("HARNESS_PPROF_ENABLED", "false")
	t.Setenv("HARNESS_PPROF_ADDR", "127.0.0.1:6061")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Ledger.TTLSec != 120 || c.Ledger.MaxTasks != 64 || c.Pprof.Enabled || c.Pprof.Addr != "127.0.0.1:6061" {
		t.Fatalf("env overrides not applied: ledger=%+v pprof=%+v", c.Ledger, c.Pprof)
	}
}

func TestValidateClusterRequiresLoopbackAndReplicaID(t *testing.T) {
	c := &Config{}
	defaults(c)
	if c.Cluster.Enabled {
		t.Fatal("cluster must be disabled by default")
	}
	c.Cluster.Enabled = true
	c.Cluster.ReplicaID = "replica-1"
	c.Cluster.PostgresDSN = "postgres://postgres@127.0.0.1:5433/postgres?sslmode=disable"
	if err := c.Validate(); err != nil {
		t.Fatalf("valid cluster config rejected: %v", err)
	}

	c.Cluster.RedisAddr = "192.168.1.10:6379"
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for non-loopback redis")
	}
	c.Cluster.RedisAddr = "127.0.0.1:6379"
	c.Cluster.PostgresDSN = "postgres://postgres@db.example.com:5432/postgres"
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for non-loopback postgres")
	}
	c.Cluster.PostgresDSN = "postgres://postgres@127.0.0.1:5433/postgres?sslmode=disable"
	c.Cluster.ReplicaID = ""
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for empty replica_id")
	}
	c.Cluster.ReplicaID = "replica-1"
	c.Cluster.MaxAttempts = 0
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for non-positive max_attempts")
	}
}

func TestClusterAutoTakeoverEnvOverrides(t *testing.T) {
	t.Setenv("HARNESS_CLUSTER_AUTO_TAKEOVER", "false")
	t.Setenv("HARNESS_CLUSTER_MAX_ATTEMPTS", "5")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Cluster.AutoTakeover || c.Cluster.MaxAttempts != 5 {
		t.Fatalf("unexpected takeover config: %+v", c.Cluster)
	}
}
