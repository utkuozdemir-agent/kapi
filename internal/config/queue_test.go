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
		cfg.Upstream.MaxQueuedRequests = 4
		cfg.Upstream.QueueTimeout = 15 * time.Second
		cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
		cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k-alice"}}
		require.NoError(t, cfg.Validate())

		groups := cfg.ResolvedGroups()
		require.Len(t, groups, 1)
		require.Equal(t, 4, groups[0].MaxQueuedRequests)
		require.Equal(t, 15*time.Second, groups[0].QueueTimeout)
	})

	t.Run("queue without concurrency cap fails", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "bad.yaml")
		require.NoError(t, os.WriteFile(p, []byte(`
upstream:
  url: http://127.0.0.1:8000
  max_concurrent_requests: 0
  max_queued_requests: 4
users:
  alice:
    name: Alice
    role: admin
`), 0o600))
		_, err := config.Load([]string{p}, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "max_queued_requests requires a positive max_concurrent_requests")
	})

	t.Run("negative queue values fail", func(t *testing.T) {
		cfg := config.Default()
		cfg.Upstream.URL = "http://127.0.0.1:8000"
		cfg.Upstream.MaxQueuedRequests = -1
		cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
		require.Error(t, cfg.Validate())

		cfg.Upstream.MaxQueuedRequests = 0
		cfg.Upstream.QueueTimeout = -1 * time.Second
		require.Error(t, cfg.Validate())
	})
}
