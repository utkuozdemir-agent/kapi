package policy_test

import (
	"errors"
	"testing"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func multiGroupConfig() config.Config {
	return config.Config{
		Groups: map[string]config.GroupConfig{
			"host_a": {Name: "Host A", MaxConcurrentRequests: new(2), AutoReserve: new(true)},
			"host_b": {Name: "Host B", MaxConcurrentRequests: new(1), AutoReserve: new(false)},
		},
		Upstreams: map[string]config.NamedUpstreamConfig{
			"a_llm": {Name: "A LLM", URL: "http://127.0.0.1:8001", Group: "host_a"},
			"b_llm": {Name: "B LLM", URL: "http://127.0.0.1:8002", Group: "host_b"},
		},
		Policy: config.PolicyConfig{
			DefaultMemberAccess: config.MemberAccessAllow,
			AutoReserveCooldown: 10 * time.Minute,
		},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin},
			"bob":   {Name: "Bob", Role: config.RoleMember},
		},
		Clients: map[string]config.ClientConfig{
			"alice_cli": {User: "alice", Key: "k1", AutoReserve: true},
			"bob_cli":   {User: "bob", Key: "k2", AutoReserve: true},
		},
	}
}

func TestMultiGroupAutoReserveIsolation(t *testing.T) {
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
	if err = eng.ReleaseAutoReserve("", ""); !errors.Is(err, policy.ErrGroupRequired) {
		t.Fatalf("expected ErrGroupRequired, got %v", err)
	}
	if err = eng.ReleaseAutoReserve("nope", ""); !errors.Is(err, policy.ErrGroupNotFound) {
		t.Fatalf("expected ErrGroupNotFound, got %v", err)
	}
	if err = eng.ValidateGroup("nope"); !errors.Is(err, policy.ErrGroupNotFound) {
		t.Fatalf("expected ValidateGroup ErrGroupNotFound, got %v", err)
	}
	if err = eng.ValidateGroup("host_a"); err != nil {
		t.Fatalf("expected ValidateGroup nil, got %v", err)
	}

	// Alice auto-reserves host_a; Bob is denied on host_a but allowed on host_b.
	dec, leaseAlice := eng.AdmitWithOptions(
		"alice",
		"alice_cli",
		"model-a",
		nil,
		policy.AdmitOptions{Group: "host_a", Upstream: "a_llm"},
	)
	if !dec.Allowed || !leaseAlice.AutoReserved() {
		t.Fatalf("expected alice to auto-reserve host_a, got %+v", dec)
	}
	leaseAlice.Release()
	dec, _ = eng.AdmitWithOptions(
		"bob",
		"bob_cli",
		"model-a",
		nil,
		policy.AdmitOptions{Group: "host_a", Upstream: "a_llm"},
	)
	if dec.Allowed || dec.Reason != "auto_reserve" {
		t.Fatalf("expected bob denied on host_a, got %+v", dec)
	}
	dec, leaseB := eng.AdmitWithOptions(
		"bob",
		"bob_cli",
		"model-b",
		nil,
		policy.AdmitOptions{Group: "host_b", Upstream: "b_llm"},
	)
	if !dec.Allowed {
		t.Fatalf("expected bob allowed on host_b, got %+v", dec)
	}
	// host_b has auto_reserve: false, so lease must not acquire Auto-Reserve.
	if leaseB.AutoReserved() {
		t.Fatalf("expected no auto-reserve on host_b")
	}
	leaseB.Release()

	// Utility kind (embedding) must not acquire Auto-Reserve even when host_a is open.
	if err = eng.ReleaseAutoReserve("host_a", "alice"); err != nil {
		t.Fatalf("ReleaseAutoReserve: %v", err)
	}
	dec, leaseEmb := eng.AdmitWithOptions(
		"alice",
		"alice_cli",
		"embed-a",
		nil,
		policy.AdmitOptions{Group: "host_a", Upstream: "a_llm"},
	)
	if !dec.Allowed || leaseEmb.AutoReserved() {
		t.Fatalf("expected embedding allowed without auto-reserve, got dec=%+v auto=%v", dec, leaseEmb.AutoReserved())
	}
	leaseEmb.Release()

	// Route kind (rerank) must not acquire Auto-Reserve even when model kind is unknown.
	dec, leaseRerank := eng.AdmitWithOptions(
		"alice",
		"alice_cli",
		"unknown-rerank",
		nil,
		policy.AdmitOptions{Group: "host_a", Upstream: "a_llm", Kind: "rerank"},
	)
	if !dec.Allowed || leaseRerank.AutoReserved() {
		t.Fatalf("expected rerank allowed without auto-reserve, got dec=%+v auto=%v", dec, leaseRerank.AutoReserved())
	}
	leaseRerank.Release()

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
			_ = eng.ReleaseAutoReserve(group, user)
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
