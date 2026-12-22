package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestConfigQueueValidation(t *testing.T) {
	t.Run("valid group override inherits upstream defaults", func(t *testing.T) {
		cfg := config.Default()
		cfg.Upstream.URL = "http://127.0.0.1:8000"
		cfg.Upstream.MaxConcurrentRequests = 2
		cfg.Upstream.QueueTimeout = 15 * time.Second
		cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
		cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k-alice"}}
		require.NoError(t, cfg.Validate())

		groups := cfg.ResolvedGroups()
		require.Len(t, groups, 1)
		require.Equal(t, 15*time.Second, groups[0].QueueTimeout)
	})

	t.Run("queue works without concurrency cap", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(p, []byte(`
upstream:
  url: http://127.0.0.1:8000
  max_concurrent_requests: 0
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: k-alice
`), 0o600))
		cfg, err := config.Load([]string{p}, nil)
		require.NoError(t, err)
		require.Equal(t, 4*time.Minute, cfg.ResolvedGroups()[0].QueueTimeout)
		require.Equal(t, 30*time.Second, cfg.ResolvedGroups()[0].TurnDuration)
	})

	t.Run("turn duration must be positive", func(t *testing.T) {
		cfg := config.Default()
		cfg.Upstream.URL = "http://127.0.0.1:8000"
		cfg.Groups = map[string]config.GroupConfig{"default": {TurnDuration: new(time.Duration(0))}}
		cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
		require.ErrorContains(t, cfg.Validate(), "turn_duration")
	})

	t.Run("negative queue values fail", func(t *testing.T) {
		cfg := config.Default()
		cfg.Upstream.URL = "http://127.0.0.1:8000"
		cfg.Upstream.QueueTimeout = -1 * time.Second
		cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
		require.Error(t, cfg.Validate())
	})
}
