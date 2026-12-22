package config_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const minimalUsers = `
users:
  alice: {name: Alice, role: admin}
clients:
  alice_cli: {user: alice, key: k}
`

func TestDurationNeedsUnit(t *testing.T) {
	for _, y := range []string{
		"upstream: {url: 'http://x', queue_timeout: 240}",
		"upstream: {url: 'http://x', header_timeout: 1.5}",
		"upstream: {url: 'http://x'}\nstorage: {retention: 30}",
		"upstream: {url: 'http://x'}\npolicy: {budgets: {d: {window: 24h, max_active_time: 3600}}}",
	} {
		_, err := loadYAMLConfig(t, y+minimalUsers)
		require.ErrorContains(t, err, "has no unit", y)
	}

	cfg, err := loadYAMLConfig(t, "upstream: {url: 'http://x', queue_timeout: 0}"+minimalUsers)
	require.NoError(t, err)
	require.Zero(t, cfg.Upstream.QueueTimeout)
}

func TestEmptyKeysKeepDefaults(t *testing.T) {
	cfg, err := loadYAMLConfig(t, `
upstream:
  url: http://x
  queue_timeout:
  retry_on_status:
  inject_stream_usage:
storage:
  # retention: 30d
policy:
models:
  m1:
`+minimalUsers)
	require.NoError(t, err)
	require.Equal(t, 4*time.Minute, cfg.Upstream.QueueTimeout)
	require.Equal(t, []int{507}, cfg.Upstream.RetryOnStatus)
	require.True(t, cfg.Upstream.InjectStreamUsage)
	require.Equal(t, 30*24*time.Hour, cfg.Storage.Retention)
	require.Contains(t, cfg.Models, "m1")
}
