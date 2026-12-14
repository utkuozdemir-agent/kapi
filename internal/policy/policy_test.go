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
	require.NoError(t, eng.SetUserPause("bob", 0, "indef"))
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
		switch action % 9 {
		case 0:
			_ = eng.SetReservationWithReason("alice", dur, "fuzz\nnote")
		case 1:
			_ = eng.CancelReservation()
		case 2:
			_ = eng.SetUserPauseWithReason("bob", dur, "2h", "pause note")
		case 3:
			_ = eng.SetModelMemberEnabled("m1", secs%2 == 0)
		case 4:
			dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
			if dec.Allowed {
				lease.Release()
			}
		case 5:
			_ = eng.ExtendReservation(dur)
		case 6:
			_ = eng.SetUserAutoReserveCooldown("alice", dur)
		case 7:
			_ = eng.StatusForUser("bob", "bob_cli")
		case 8:
			_ = eng.SetMaintenance(secs%2 == 0, "restarting")
		}

		_ = eng.Snapshot()
	})
}

func TestAutoReserveCooldownExtendReasonAndSelfStatus(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	statePath := t.TempDir() + "/state.yaml"
	eng, err := policy.New(testConfig(), statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// #24: Set per-user Auto-Reserve cooldown to 30m and verify persistence.
	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 30*time.Minute))
	dec, lease := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, lease.AutoReserved())
	lease.Release()

	now = now.Add(20 * time.Minute)
	dec, _ = eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed, "bob should still be denied 20m into 30m auto-reserve")

	reloaded, err := policy.New(testConfig(), statePath, func() time.Time { return now })
	require.NoError(t, err)
	var aliceSnap policy.UserSnapshot
	for _, u := range reloaded.Snapshot().Users {
		if u.ID == "alice" {
			aliceSnap = u
		}
	}
	require.Equal(t, "30m", aliceSnap.AutoReservePreset)
	require.Equal(t, 30*time.Minute, aliceSnap.AutoReserveCooldown)

	// #27: Reserve with reason, extend by +30m, verify 503 message and StatusForUser.
	require.NoError(t, eng.SetReservationWithReason("alice", time.Hour, "running\nbenchmarks"))
	beforeUntil := eng.Snapshot().ReservationUntil
	require.NoError(t, eng.ExtendReservation(30*time.Minute))
	snap := eng.Snapshot()
	require.Equal(t, beforeUntil+1800, snap.ReservationUntil)
	require.True(t, snap.ReservationCanExtend)
	require.Equal(t, "running benchmarks", snap.ReservationReason)

	dec, _ = eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)
	require.Contains(t, dec.Message, "(running benchmarks)")

	// #25: StatusForUser reports caller's own availability and models.
	bobStatus := eng.StatusForUser("bob", "bob_cli")
	require.False(t, bobStatus.Available)
	require.Equal(t, "reserved", bobStatus.Status)
	require.Equal(t, "Alice", bobStatus.Holder)
	require.Equal(t, "running benchmarks", bobStatus.Reason)
	require.NotNil(t, bobStatus.AvailableAt)
	require.Equal(t, []string{"m1"}, bobStatus.Models)

	aliceStatus := eng.StatusForUser("alice", "alice_cli")
	require.True(t, aliceStatus.Available)
	require.Equal(t, "holding_reservation", aliceStatus.Status)

	// Update reason and cancel.
	require.NoError(t, eng.SetReservationReason("updated note"))
	require.Equal(t, "updated note", eng.Snapshot().ReservationReason)
	require.NoError(t, eng.CancelReservation())
	require.Error(t, eng.ExtendReservation(30*time.Minute))
}

func TestMemberAutoReserveCapReacquireAndAdminPreemption(t *testing.T) {
	now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Policy.AutoReserveCooldown = 10 * time.Minute
	cfg.Policy.MemberAutoReserveMaxDuration = 30 * time.Minute
	cfg.Policy.MemberAutoReserveReacquireCooldown = 15 * time.Minute
	cfg.Clients["bob_cli"] = config.ClientConfig{User: "bob", Key: "sk-bob", AutoReserve: true}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Bob acquires Auto-Reserve -> blocks Carol.
	dec, bobLease := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, bobLease.AutoReserved())

	dec, _ = eng.Admit("carol", "carol_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)

	// Admin (Alice) preempts Bob's member Auto-Reserve.
	dec, aliceLease := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, aliceLease.AutoReserved())
	require.Equal(t, "alice", eng.Snapshot().ReservationHolderID)
	bobLease.Release()
	aliceLease.Release()
	require.NoError(t, eng.CancelReservation())

	// Bob acquires again and sends continuous requests (within 10m idle cooldown) until max_duration (30m).
	dec, l1 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	l1.Release()

	for range 3 {
		now = now.Add(8 * time.Minute)
		dec, ln := eng.Admit("bob", "bob_cli", "m1", nil)
		require.True(t, dec.Allowed)
		ln.Release()
	}
	// At t+24m, 10m cooldown is clamped to t+30m (max_duration).
	require.Equal(t, now.Add(6*time.Minute).Unix(), eng.Snapshot().ReservationUntil)

	// At t+30m, Auto-Reserve releases back to Open and Bob enters 15m re-acquire cooldown.
	now = now.Add(6 * time.Minute)
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)

	// Bob can still run requests on open server, but does NOT re-acquire Auto-Reserve.
	dec, l3 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.False(t, l3.AutoReserved())
	l3.Release()

	// Carol is allowed because Bob could not re-acquire.
	dec, carolLease := eng.Admit("carol", "carol_cli", "m1", nil)
	require.True(t, dec.Allowed)
	carolLease.Release()

	// After 15m re-acquire cooldown elapses, Bob can acquire Auto-Reserve again.
	now = now.Add(15 * time.Minute)
	dec, l4 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, l4.AutoReserved())
	l4.Release()
}

func TestAutoReservePointerIsolationAndEmptyModelDeniedForMember(t *testing.T) {
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	eng, err := policy.New(testConfig(), "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	// Empty model is denied for members.
	dec, _ := eng.Admit("bob", "bob_cli", "", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusForbidden, dec.HTTPStatus)

	// Old request A finishing after cancel + new request B must not clear B's Auto-Reserve active count.
	dec, leaseA := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, leaseA.AutoReserved())
	require.NoError(t, eng.CancelReservation())

	dec, leaseB := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	leaseA.Release()
	require.True(
		t,
		eng.Snapshot().AutoReserveActive,
		"releasing old leaseA must not decrement new leaseB's Auto-Reserve",
	)
	leaseB.Release()
	require.False(t, eng.Snapshot().AutoReserveActive)
}
