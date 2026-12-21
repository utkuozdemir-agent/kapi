package policy_test

import (
	"errors"
	"os"
	"path/filepath"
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
			DefaultMemberAccess:          config.MemberAccessAllow,
			AutoReserveCooldown:          10 * time.Minute,
			MemberReservationMaxDuration: 2 * time.Hour,
		},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin, SelfReserve: true},
			"bob":   {Name: "Bob", Role: config.RoleMember, SelfReserve: true},
		},
		Clients: map[string]config.ClientConfig{
			"alice_cli": {User: "alice", Key: "k1", AutoReserve: true},
			"bob_cli":   {User: "bob", Key: "k2", AutoReserve: true},
		},
	}
}

func TestMultiGroupReservationsAndIsolation(t *testing.T) {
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
	if err = eng.SetReservation("alice", time.Hour); !errors.Is(err, policy.ErrGroupRequired) {
		t.Fatalf("expected ErrGroupRequired, got %v", err)
	}
	if err = eng.SetReservationForGroup("nope", "alice", time.Hour, ""); !errors.Is(err, policy.ErrGroupNotFound) {
		t.Fatalf("expected ErrGroupNotFound, got %v", err)
	}
	if err = eng.ValidateGroup("nope"); !errors.Is(err, policy.ErrGroupNotFound) {
		t.Fatalf("expected ValidateGroup ErrGroupNotFound, got %v", err)
	}
	if err = eng.ValidateGroup("host_a"); err != nil {
		t.Fatalf("expected ValidateGroup nil, got %v", err)
	}

	// Reserve host_a for Alice; Bob is denied on host_a but allowed on host_b.
	if err = eng.SetReservationForGroup("host_a", "alice", time.Hour, "bench"); err != nil {
		t.Fatalf("SetReservationForGroup: %v", err)
	}
	dec, _ := eng.AdmitWithOptions(
		"bob",
		"bob_cli",
		"model-a",
		nil,
		policy.AdmitOptions{Group: "host_a", Upstream: "a_llm"},
	)
	if dec.Allowed || dec.Reason != "reservation" {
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
	if err = eng.CancelReservationForGroup("host_a"); err != nil {
		t.Fatalf("CancelReservationForGroup: %v", err)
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

	// Bob holds a manual reservation on host_a while paused.
	if err = eng.SetUserPause("bob", time.Hour, "1h"); err != nil {
		t.Fatalf("SetUserPause: %v", err)
	}
	if err = eng.SetReservationForGroup("host_a", "bob", 30*time.Minute, "override"); err != nil {
		t.Fatalf("SetReservationForGroup bob: %v", err)
	}
	// Pause exemption applies only to host_a, not host_b.
	dec, leaseA := eng.AdmitWithOptions(
		"bob",
		"bob_cli",
		"model-a",
		nil,
		policy.AdmitOptions{Group: "host_a", Upstream: "a_llm"},
	)
	if !dec.Allowed {
		t.Fatalf("expected paused bob exempt on reserved host_a, got %+v", dec)
	}
	leaseA.Release()
	dec, _ = eng.AdmitWithOptions(
		"bob",
		"bob_cli",
		"model-b",
		nil,
		policy.AdmitOptions{Group: "host_b", Upstream: "b_llm"},
	)
	if dec.Allowed || dec.Reason != "paused" {
		t.Fatalf("expected paused bob denied on host_b, got %+v", dec)
	}
}

func TestMultiGroupSelfReservationAndNoModels(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	eng, err := policy.New(multiGroupConfig(), "", func() time.Time { return now })
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModelsWithRoutes(
		[]policy.DiscoveredModel{
			{ID: "model-a", Kind: "chat", Upstream: "a_llm"},
			{ID: "model-b", Kind: "chat", Upstream: "b_llm"},
		},
		map[string][]string{
			"model-a": {"a_llm"},
			"model-b": {"b_llm"},
		},
	)
	if err = eng.SetModelMemberEnabled("model-b", false); err != nil {
		t.Fatalf("disable model-b: %v", err)
	}

	// Member cannot self-reserve group with zero enabled models.
	if err = eng.SetSelfReservationForGroup(
		"host_b",
		"bob",
		30*time.Minute,
		"",
	); !errors.Is(
		err,
		policy.ErrSelfReserveNoModels,
	) {
		t.Fatalf("expected ErrSelfReserveNoModels, got %v", err)
	}

	// Member can self-reserve host_a, then cannot place a second self-reservation on host_b either.
	if err = eng.SetSelfReservationForGroup("host_a", "bob", 30*time.Minute, "focus"); err != nil {
		t.Fatalf("SetSelfReservationForGroup: %v", err)
	}
	if err = eng.SetModelMemberEnabled("model-b", true); err != nil {
		t.Fatalf("re-enable model-b: %v", err)
	}
	if err = eng.SetSelfReservationForGroup(
		"host_b",
		"bob",
		30*time.Minute,
		"dup",
	); !errors.Is(
		err,
		policy.ErrSelfReserveAlreadyHeld,
	) {
		t.Fatalf("expected ErrSelfReserveAlreadyHeld across groups, got %v", err)
	}

	// Cancel with empty group cancels the caller's sole active self-reservation.
	if err = eng.CancelSelfReservationForGroup("", "bob"); err != nil {
		t.Fatalf("CancelSelfReservationForGroup: %v", err)
	}
}

func TestMultiGroupUnknownPersistedReservationWarning(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.yaml")
	if err := os.WriteFile(stateFile, []byte(`
reservations:
  ghost:
    user_id: alice
    start_at: 2026-12-21T09:00:00Z
`), 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
	eng, err := policy.New(multiGroupConfig(), stateFile, time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	if len(eng.StartupWarnings()) == 0 {
		t.Fatalf("expected startup warning for unknown group reservation")
	}
}

func TestLegacySingularSelfReservationDroppedOnMultiGroupNonDefault(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.yaml")
	if err := os.WriteFile(stateFile, []byte(`
reservation:
  user_id: bob
  start_at: 2026-12-21T09:00:00Z
  self_reserved: true
`), 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
	eng, err := policy.New(multiGroupConfig(), stateFile, time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	if len(eng.StartupWarnings()) == 0 {
		t.Fatalf("expected startup warning for dropped legacy reservation")
	}
	snap := eng.Snapshot()
	for _, g := range snap.Groups {
		if g.ReservationState != policy.ReservationOpen {
			t.Fatalf(
				"expected group %s open after dropping ambiguous legacy reservation, got %v",
				g.ID,
				g.ReservationState,
			)
		}
	}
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
		switch op % 4 {
		case 0:
			_ = eng.SetReservationForGroup(group, user, time.Minute, "fuzz")
		case 1:
			_ = eng.CancelReservationForGroup(group)
		case 2:
			_ = eng.SetSelfReservationForGroup(group, user, time.Minute, "fuzz")
		case 3:
			_ = eng.ValidateGroup(group)
		}
		_ = eng.Snapshot()
	})
}

func TestDuplicateModelMakesSecondaryGroupEligibleForSelfReserve(t *testing.T) {
	cfg := multiGroupConfig()
	cfg.Policy.MemberReservationMaxDuration = time.Hour
	cfg.Users["bob"] = config.UserConfig{Name: "Bob", Role: config.RoleMember, SelfReserve: true}

	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModelsWithRoutes(
		[]policy.DiscoveredModel{{ID: "shared-llm", Kind: "chat", Upstream: "a_llm"}},
		map[string][]string{"shared-llm": {"a_llm", "b_llm"}},
	)
	if err := eng.SetModelMemberEnabled("shared-llm", true); err != nil {
		t.Fatalf("SetModelMemberEnabled: %v", err)
	}

	if err := eng.SetSelfReservationForGroup("host_b", "bob", 15*time.Minute, "work"); err != nil {
		t.Fatalf("SetSelfReservationForGroup: %v", err)
	}
	snap := eng.Snapshot()
	for _, g := range snap.Groups {
		if g.ID == "host_b" {
			if g.ReservationHolderID != "bob" {
				t.Fatalf("expected bob holding host_b, got %q", g.ReservationHolderID)
			}
			if !g.ReservationSelfReserved {
				t.Fatalf("expected host_b ReservationSelfReserved=true")
			}
		}
	}
}

func TestResetSelfReservationOverrides(t *testing.T) {
	cfg := multiGroupConfig()
	cfg.Policy.MemberReservationMaxDuration = 30 * time.Minute
	cfg.Users["bob"] = config.UserConfig{Name: "Bob", Role: config.RoleMember, SelfReserve: true}

	stateFile := t.TempDir() + "/state.yaml"
	eng, err := policy.New(cfg, stateFile, time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}

	if err := eng.SetMemberReservationMaxDuration(2 * time.Hour); err != nil {
		t.Fatalf("SetMemberReservationMaxDuration: %v", err)
	}
	if got := eng.Snapshot().MemberReservationMaxDuration; got != 2*time.Hour {
		t.Fatalf("expected 2h, got %s", got)
	}
	if err := eng.ResetMemberReservationMaxDuration(); err != nil {
		t.Fatalf("ResetMemberReservationMaxDuration: %v", err)
	}
	if got := eng.Snapshot().MemberReservationMaxDuration; got != 30*time.Minute {
		t.Fatalf("expected 30m after reset, got %s", got)
	}

	if err := eng.SetUserSelfReserve("bob", false); err != nil {
		t.Fatalf("SetUserSelfReserve: %v", err)
	}
	if err := eng.ResetUserSelfReserve("bob"); err != nil {
		t.Fatalf("ResetUserSelfReserve: %v", err)
	}
	eng2, err := policy.New(cfg, stateFile, time.Now)
	if err != nil {
		t.Fatalf("policy.New reload: %v", err)
	}
	for _, u := range eng2.Snapshot().Users {
		if u.ID == "bob" && !u.SelfReserveEnabled {
			t.Fatalf("expected bob SelfReserveEnabled=true after reset")
		}
	}
}
