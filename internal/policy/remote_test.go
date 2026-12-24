package policy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestRemoteUpstreamNeverContendsForMemory(t *testing.T) {
	now := time.Now()
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = 10
	cfg.Upstream.QueueTimeout = 4 * time.Minute
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k-a"},
		"bob_cli":   {User: "bob", Key: "k-b"},
	}
	cfg.Upstreams = map[string]config.NamedUpstreamConfig{
		"local":  {Name: "Local", URL: "http://127.0.0.1:8000"},
		"remote": {Name: "Remote", URL: "https://api.example.com/v1", Remote: true},
	}
	cfg.Models = map[string]config.ModelConfig{
		"big_local": {Memory: config.ByteSize(10 << 30)},
	}
	cfg.Groups = map[string]config.GroupConfig{
		"default": {Memory: config.ByteSize(10 << 30)},
	}

	eng, err := New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModelsWithRoutes(
		[]DiscoveredModel{
			{ID: "big_local", Upstream: "local"},
			{ID: "remote_model", Upstream: "remote"},
		},
		map[string][]string{
			"big_local":    {"local"},
			"remote_model": {"remote"},
		},
	)
	eng.mu.Lock()
	eng.modelSizes[modelRef{upstream: "local", model: "big_local"}] = 10 << 30
	eng.modelSizes[modelRef{upstream: "remote", model: "remote_model"}] = 10 << 30
	eng.mu.Unlock()

	// A local model that fills the group starts.
	dec, lease := eng.AdmitWait(t.Context(), "alice", "alice_cli", "big_local", func() {}, AdmitOptions{Upstream: "local"})
	require.True(t, dec.Allowed)
	defer lease.Release()

	// A remote model fits beside it, even though the group is full of
	// local memory, because remote upstreams never contend for memory.
	dec2, lease2 := eng.AdmitWait(t.Context(), "bob", "bob_cli", "remote_model", func() {}, AdmitOptions{Upstream: "remote"})
	require.True(t, dec2.Allowed)
	defer lease2.Release()
}

func TestRemoteMirrorLocalFitsBesideRemote(t *testing.T) {
	now := time.Now()
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = 10
	cfg.Upstream.QueueTimeout = 4 * time.Minute
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k-a"},
		"bob_cli":   {User: "bob", Key: "k-b"},
	}
	cfg.Upstreams = map[string]config.NamedUpstreamConfig{
		"local":  {Name: "Local", URL: "http://127.0.0.1:8000"},
		"remote": {Name: "Remote", URL: "https://api.example.com/v1", Remote: true},
	}
	cfg.Models = map[string]config.ModelConfig{
		"big_local": {Memory: config.ByteSize(10 << 30)},
	}
	cfg.Groups = map[string]config.GroupConfig{
		"default": {Memory: config.ByteSize(10 << 30)},
	}

	eng, err := New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModelsWithRoutes(
		[]DiscoveredModel{
			{ID: "big_local", Upstream: "local"},
			{ID: "remote_model", Upstream: "remote"},
		},
		map[string][]string{
			"big_local":    {"local"},
			"remote_model": {"remote"},
		},
	)
	eng.mu.Lock()
	eng.modelSizes[modelRef{upstream: "local", model: "big_local"}] = 10 << 30
	eng.modelSizes[modelRef{upstream: "remote", model: "remote_model"}] = 10 << 30
	eng.mu.Unlock()

	dec, lease := eng.AdmitWait(t.Context(), "alice", "alice_cli", "remote_model", func() {}, AdmitOptions{Upstream: "remote"})
	require.True(t, dec.Allowed)
	defer lease.Release()

	dec2, lease2 := eng.AdmitWait(t.Context(), "bob", "bob_cli", "big_local", func() {}, AdmitOptions{Upstream: "local"})
	require.True(t, dec2.Allowed, "local model must fit beside a running remote model")
	defer lease2.Release()
}
