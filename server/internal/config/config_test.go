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
