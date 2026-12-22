package policy_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func multiGroupConfig() config.Config {
	return config.Config{
		Groups: map[string]config.GroupConfig{
			"host_a": {Name: "Host A", MaxConcurrentRequests: new(2)},
			"host_b": {Name: "Host B", MaxConcurrentRequests: new(1)},
		},
		Upstreams: map[string]config.NamedUpstreamConfig{
			"a_llm": {Name: "A LLM", URL: "http://127.0.0.1:8001", Group: "host_a"},
			"b_llm": {Name: "B LLM", URL: "http://127.0.0.1:8002", Group: "host_b"},
		},
		Policy: config.PolicyConfig{
			DefaultMemberAccess: config.MemberAccessAllow,
		},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin},
			"bob":   {Name: "Bob", Role: config.RoleMember},
		},
		Clients: map[string]config.ClientConfig{
			"alice_cli": {User: "alice", Key: "k1"},
			"bob_cli":   {User: "bob", Key: "k2"},
		},
	}
}

func TestMultiGroupAccessLevelIsolation(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	eng, err := policy.New(multiGroupConfig(), "", func() time.Time { return now })
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModelsWithRoutes(
		[]policy.DiscoveredModel{
			{ID: "model-a", Kind: "chat", Upstream: "a_llm"},
			{ID: "model-b", Kind: "chat", Upstream: "b_llm"},
			{ID: "embed-a", Kind: "embedding", Upstream: "a_llm"},
		},
		map[string][]string{
			"model-a": {"a_llm"},
			"model-b": {"b_llm"},
			"embed-a": {"a_llm"},
		},
	)

	// Missing group in multi-group mode returns ErrGroupRequired.
	if err = eng.SetAccessLevel("", "alice", policy.AccessLevelNormal, 0); !errors.Is(err, policy.ErrGroupRequired) {
		t.Fatalf("expected ErrGroupRequired, got %v", err)
	}
	if err = eng.SetAccessLevel(
		"nope",
		"alice",
		policy.AccessLevelNormal,
		0,
	); !errors.Is(
		err,
		policy.ErrGroupNotFound,
	) {
		t.Fatalf("expected ErrGroupNotFound, got %v", err)
	}
	if err = eng.ValidateGroup("nope"); !errors.Is(err, policy.ErrGroupNotFound) {
		t.Fatalf("expected ValidateGroup ErrGroupNotFound, got %v", err)
	}
	if err = eng.ValidateGroup("host_a"); err != nil {
		t.Fatalf("expected ValidateGroup nil, got %v", err)
	}

	// Alice has exclusive access to host_a, so bob can only use host_b.
	if err = eng.SetAccessLevel("host_a", "alice", policy.AccessLevelExclusive, 0); err != nil {
		t.Fatalf("SetAccessLevel: %v", err)
	}
	dec, _ := eng.Admit("bob", "bob_cli", "model-a", nil)
	if dec.Allowed || dec.Reason != "exclusive" {
		t.Fatalf("expected bob denied on host_a, got %+v", dec)
	}
	dec, lease := eng.Admit("bob", "bob_cli", "model-b", nil)
	if !dec.Allowed {
		t.Fatalf("expected bob allowed on host_b, got %+v", dec)
	}
	lease.Release()

	// Embeddings still count in TotalActiveInFlight even though exempt from concurrency cap.
	dec, leaseEmbCount := eng.AdmitWithOptions(
		"alice",
		"alice_cli",
		"embed-a",
		nil,
		policy.AdmitOptions{Group: "host_a", Upstream: "a_llm", ExemptConcurrency: true},
	)
	if !dec.Allowed {
		t.Fatalf("expected exempt embedding allowed, got %+v", dec)
	}
	snap := eng.Snapshot()
	if snap.Groups[0].TotalActiveInFlight != 1 || snap.Groups[0].CountedActiveInFlight != 0 {
		t.Fatalf("expected total=1 counted=0 for host_a, got %+v", snap.Groups[0])
	}
	leaseEmbCount.Release()
}

func FuzzPolicyGroupTransitions(f *testing.F) {
	f.Add("host_a", "alice", uint8(1))
	f.Add("host_b", "bob", uint8(2))
	f.Add("unknown", "alice", uint8(3))
	f.Fuzz(func(t *testing.T, group, user string, op uint8) {
		eng, err := policy.New(multiGroupConfig(), "", time.Now)
		if err != nil {
			t.Fatalf("policy.New: %v", err)
		}
		switch op % 3 {
		case 0:
			_ = eng.SetAccessLevel(group, user, policy.AccessLevelExclusive, 0)
			_ = eng.SetAccessLevel(group, user, policy.AccessLevelNormal, 0)
		case 1:
			_, lease := eng.AdmitWithOptions(
				user, user+"_cli", "model-a", nil, policy.AdmitOptions{Group: group},
			)
			lease.Release()
		case 2:
			_ = eng.ValidateGroup(group)
		}
		_ = eng.Snapshot()
	})
}

func TestCapacityOverrideFollowsConfigTimeout(t *testing.T) {
	sf := filepath.Join(t.TempDir(), "state.yaml")
	cfg := testConfig()
	eng, err := policy.New(cfg, sf, nil)
	require.NoError(t, err)
	require.NoError(t, eng.SetGroupCapacity("default", 3, nil)) // only the cap
	cfg.Upstream.QueueTimeout = 2 * time.Minute
	eng, err = policy.New(cfg, sf, nil)
	require.NoError(t, err)
	t.Log(eng.StartupWarnings())
	require.Equal(t, 2*time.Minute, eng.Snapshot().Groups[0].QueueTimeout)
}
