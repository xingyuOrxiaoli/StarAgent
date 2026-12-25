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
