package policy_test

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func testConfig() config.Config {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
		"carol": {Name: "Carol", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli":   {User: "alice", Key: "k-alice-cli", AutoReserve: true},
		"alice_webui": {User: "alice", Key: "k-alice-web", AutoReserve: false},
		"bob_cli":     {User: "bob", Key: "k-bob", AutoReserve: true},
		"carol_cli":   {User: "carol", Key: "k-carol", AutoReserve: false},
	}

	return cfg
}

func TestPolicyPrecedenceAndAutoReserve(t *testing.T) {
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "state.yaml")

	eng, err := policy.New(testConfig(), statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1", "m2"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Blocked member with auto_reserve: true must NOT arm Auto-Reserve on a denied request.
	require.NoError(t, eng.SetUserAccess("bob", policy.BaselineBlocked, 0))
	dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)
	require.Nil(t, lease)
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)

	// Manual reservation for blocked Bob overrides Bob's block, and blocks admin Alice.
	require.NoError(t, eng.SetReservation("bob", 2*time.Hour))
	dec, lease = eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lease.Release()

	// Member holding a reservation is still subject to model toggles (m2 disabled -> 403).
	dec, _ = eng.Admit("bob", "bob_cli", "m2", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusForbidden, dec.HTTPStatus)

	// Admin Alice is blocked while Bob holds the manual reservation.
	dec, _ = eng.Admit("alice", "alice_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)

	// Cancel reservation restores Bob's blocked baseline and opens the box.
	require.NoError(t, eng.CancelReservation())
	dec, _ = eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed)

	// Alice CLI acquires Auto-Reserve; sibling alice_webui must NOT extend cooldown.
	dec, lease = eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lease.Release()
	require.Equal(t, policy.ReservationAutoReserve, eng.Snapshot().ReservationState)

	// Advance 9m: alice_webui runs a background call (must NOT reset 10m cooldown).
	now = now.Add(9 * time.Minute)
	dec, webLease := eng.Admit("alice", "alice_webui", "m1", nil)
	require.True(t, dec.Allowed)
	webLease.Release()

	// Advance 2m more (total 11m since alice_cli finished): Auto-Reserve must have expired.
	now = now.Add(2 * time.Minute)
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)
}

func TestWaitForDrainAndAbort(t *testing.T) {
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	eng, err := policy.New(testConfig(), "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	ctx, cancel := context.WithCancel(context.Background())
	dec, lease := eng.Admit("carol", "carol_cli", "m1", cancel)
	require.True(t, dec.Allowed)
	require.True(t, eng.HasOtherActiveRequests("alice"))

	aborted := eng.AbortActiveStreams("alice")
	require.Equal(t, 1, aborted)
	require.Error(t, ctx.Err())

	lease.Release()
	require.True(t, eng.WaitForDrain(context.Background(), "alice", time.Second))
}

func FuzzPolicyActions(f *testing.F) {
	f.Add(uint8(0), int64(3600))
	f.Add(uint8(1), int64(0))
	f.Add(uint8(2), int64(-1))

	f.Fuzz(func(t *testing.T, action uint8, secs int64) {
		now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
		eng, err := policy.New(testConfig(), "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"m1"})

		dur := time.Duration(secs%86400) * time.Second
		switch action % 5 {
		case 0:
			_ = eng.SetReservation("alice", dur)
		case 1:
			_ = eng.CancelReservation()
		case 2:
			_ = eng.SetUserAccess("bob", policy.BaselineBlocked, dur)
		case 3:
			_ = eng.SetModelMemberEnabled("m1", secs%2 == 0)
		case 4:
			dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
			if dec.Allowed {
				lease.Release()
			}
		}

		_ = eng.Snapshot()
	})
}

func TestDefaultMemberAccessOnlyAffectsNewlyDiscoveredModels(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Policy.DefaultMemberAccess = config.MemberAccessDeny
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-a"},
		"bob_cli":   {User: "bob", Key: "sk-b"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	eng.UpdateDiscoveredModels([]string{"m1"})
	require.False(t, eng.IsModelAllowedForUser("bob", "m1"))

	require.NoError(t, eng.SetDefaultMemberAccess(config.MemberAccessAllow))
	require.False(t, eng.IsModelAllowedForUser("bob", "m1"), "existing model m1 must keep its stamped deny state")

	eng.UpdateDiscoveredModels([]string{"m1", "m2"})
	require.False(t, eng.IsModelAllowedForUser("bob", "m1"))
	require.True(t, eng.IsModelAllowedForUser("bob", "m2"), "newly discovered model m2 should inherit allow default")
}
