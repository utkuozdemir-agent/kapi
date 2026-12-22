package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
)

func loadYAMLConfig(t *testing.T, content string) (config.Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	return config.Load([]string{p}, nil)
}

func TestGroupsValidationAndResolution(t *testing.T) {
	t.Run("valid multi-group config with model pin", func(t *testing.T) {
		cfg, err := loadYAMLConfig(t, `
groups:
  host_a:
    name: Host A
    max_concurrent_requests: 2
    memory: 104GB
  host_b:
    name: Host B
    max_concurrent_requests: 4
    turn_duration: 45s
upstreams:
  a_llm:
    url: http://127.0.0.1:8001
    group: host_a
  a_img:
    url: http://127.0.0.1:8002
    group: host_a
  b_ollama:
    url: http://127.0.0.1:11434
    group: host_b
models:
  shared-model:
    upstream: b_ollama
    memory: 57.5GiB
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: secret-alice
`)
		if err != nil {
			t.Fatalf("expected valid config, got %v", err)
		}
		if !cfg.IsMultiGroup() {
			t.Fatalf("expected IsMultiGroup=true")
		}
		if got := cfg.Models["shared-model"].Memory; got != 115<<29 { // 57.5 GiB
			t.Fatalf("unexpected model memory %d", got)
		}
		groups := cfg.ResolvedGroups()
		if len(groups) != 2 {
			t.Fatalf("expected 2 groups, got %d", len(groups))
		}
		if groups[0].ID != "host_a" || groups[0].MaxConcurrentRequests != 2 || groups[0].Memory != 104_000_000_000 ||
			groups[0].TurnDuration != 30*time.Second || groups[0].QueueTimeout != 4*time.Minute ||
			len(groups[0].Upstreams) != 2 {
			t.Fatalf("unexpected group[0]: %+v", groups[0])
		}
		if groups[1].ID != "host_b" || groups[1].MaxConcurrentRequests != 4 || groups[1].Memory != 0 ||
			groups[1].TurnDuration != 45*time.Second ||
			len(groups[1].Upstreams) != 1 {
			t.Fatalf("unexpected group[1]: %+v", groups[1])
		}
	})

	t.Run("undeclared non-default group fails", func(t *testing.T) {
		_, err := loadYAMLConfig(t, `
upstreams:
  a:
    url: http://127.0.0.1:8001
    group: missing_group
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: secret-alice
`)
		if err == nil {
			t.Fatal("expected error for undeclared group")
		}
	})

	t.Run("unused declared group fails", func(t *testing.T) {
		_, err := loadYAMLConfig(t, `
groups:
  unused:
    name: Unused
upstream:
  url: http://127.0.0.1:8001
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: secret-alice
`)
		if err == nil {
			t.Fatal("expected error for unused group")
		}
	})

	t.Run("unknown model upstream pin fails", func(t *testing.T) {
		_, err := loadYAMLConfig(t, `
upstream:
  url: http://127.0.0.1:8001
models:
  foo:
    upstream: nonexistent
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: secret-alice
`)
		if err == nil {
			t.Fatal("expected error for unknown model upstream pin")
		}
	})
}
