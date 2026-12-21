package policy_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

	// Aborting outside maintenance spares the reservation holder.
	require.NoError(t, eng.SetReservationWithReason("alice", time.Hour, ""))
	aliceCtx, aliceCancel := context.WithCancel(context.Background())
	dec, aliceLease := eng.Admit("alice", "alice_cli", "m1", aliceCancel)
	require.True(t, dec.Allowed)
	defer aliceLease.Release()

	require.Equal(t, 1, eng.AbortRequests())
	require.Error(t, ctx.Err())
	require.NoError(t, aliceCtx.Err())

	lease.Release()
	require.True(t, eng.WaitForDrain(context.Background(), "alice", time.Second))
}

func applyFuzzPolicyAction(
	t *testing.T, eng *policy.Engine, op byte, held *[]*policy.Lease,
) {
	t.Helper()
	dur := time.Duration(int(op)*60) * time.Second
	switch op % 23 {
	case 0:
		_ = eng.SetReservationWithReason("alice", dur, "fuzz\nnote")
	case 1:
		_ = eng.CancelReservation()
	case 2:
		_ = eng.SetUserPauseWithReason("bob", dur, "2h", "pause note")
	case 3:
		_ = eng.SetModelMemberEnabled("m1", op%2 == 0)
	case 4:
		dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
		if dec.Allowed {
			*held = append(*held, lease)
		} else if dec.RetryAfterSeconds > 0 {
			require.Less(t, dec.RetryAfterSeconds, 60)
		}
	case 5:
		if len(*held) > 0 {
			(*held)[0].Release()
			*held = (*held)[1:]
		}
	case 6:
		_ = eng.ExtendReservation(dur)
	case 7:
		_ = eng.SetUserAutoReserveCooldown("alice", dur)
	case 8:
		_ = eng.StatusForUser("bob", "bob_cli")
	case 9:
		_ = eng.SetMaintenance(op%2 == 0, "restarting")
	case 10:
		_ = eng.SetUserPauseWithReason("alice", dur, "2h", "admin self-pause")
	case 11:
		_ = eng.SetUserAutoReserveCooldown("carol", dur)
	case 12:
		_ = eng.AbortRequests()
	case 13:
		_ = eng.ExtendReservationAt(
			dur,
			eng.Snapshot().ReservationStartAt.Add(-time.Duration(op%2)*time.Second),
		)
	case 14:
		modes := []policy.ModelAccess{
			policy.ModelAccessInherit,
			policy.ModelAccessAllow,
			policy.ModelAccessDeny,
		}
		user := "bob"
		if op%2 == 0 {
			user = "alice"
		}
		_ = eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
			{User: user, Model: "m1", Access: modes[int(op)%len(modes)]},
		})
	case 15:
		_ = eng.SetModelMemberEnabledWithOptions("m1", op%2 == 0, op%3 == 0)
	case 16:
		eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
			{ID: "m1", Kind: "chat", Upstream: "llm"},
		})
	case 17:
		eng.RecordNamedUpstreamHealth("llm", "llm", "omlx", "http://127.0.0.1:8000", op%2 == 0, 1, "")
	case 18:
		_ = eng.SetSelfReservation("bob", dur, "focus")
	case 19:
		_ = eng.CancelSelfReservation("bob")
	case 20:
		_ = eng.SetSelfReservation("carol", dur, "bench")
	case 21:
		_ = eng.SetMemberReservationMaxDuration(dur)
	case 22:
		_ = eng.SetUserSelfReserve("bob", op%2 == 0)
	}
}

func FuzzPolicyActions(f *testing.F) {
	f.Add([]byte{4, 4, 4, 4, 9, 4, 10, 4})
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{4, 0, 4, 12, 13, 27, 9, 12})

	f.Fuzz(func(t *testing.T, ops []byte) {
		now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
		cfg := testConfig()
		cfg.Upstream.MaxConcurrentRequests = 3
		eng, err := policy.New(cfg, "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"m1"})
		require.NoError(t, eng.SetModelMemberEnabled("m1", true))

		var held []*policy.Lease
		defer func() {
			for _, l := range held {
				l.Release()
			}
		}()

		for i, op := range ops {
			if i >= 32 {
				break
			}

			applyFuzzPolicyAction(t, eng, op, &held)

			// Core invariants checked on every step.
			require.True(t, eng.IsModelAllowedForUser("alice", "m1"))
			bobAllowed := eng.IsModelAllowedForUser("bob", "m1")
			bobSt := eng.StatusForUser("bob", "bob_cli")
			require.Equal(t, bobAllowed, slices.Contains(bobSt.Models, "m1"))
		}

		snap := eng.Snapshot()
		for i := 1; i < len(snap.UserModelAccess); i++ {
			prev, cur := snap.UserModelAccess[i-1], snap.UserModelAccess[i]
			require.LessOrEqual(t, prev.User+"\x00"+prev.Model, cur.User+"\x00"+cur.Model)
		}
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
	require.NotContains(t, dec.Message, "Alice")
	require.Contains(t, dec.AdminMessage, "Alice")

	// #25: StatusForUser reports caller's own availability and models without leaking holder names to members.
	bobStatus := eng.StatusForUser("bob", "bob_cli")
	require.False(t, bobStatus.Available)
	require.Equal(t, "reserved", bobStatus.Status)
	require.Empty(t, bobStatus.Holder)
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

func TestMemberAutoReserveLazyIdleExpiryAndCapReacquireAnchor(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Policy.AutoReserveCooldown = 10 * time.Minute
	cfg.Policy.MemberAutoReserveMaxDuration = 30 * time.Minute
	cfg.Policy.MemberAutoReserveReacquireCooldown = 15 * time.Minute

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// 1. Bob acquires Auto-Reserve, finishes, and goes idle for 40m (past both 10m idle and 30m cap).
	// Lazy expiry must see idle expiry first and NOT apply re-acquire cooldown.
	dec, l1 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, l1.AutoReserved())
	l1.Release()

	now = now.Add(40 * time.Minute)
	dec, l2 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, l2.AutoReserved(), "idle expiry must not trigger cap re-acquire cooldown")
	l2.Release()

	// 2. Bob runs continuously up to the 30m cap, then no requests arrive for 40m.
	// Re-acquire cooldown must be anchored to maxUntil (t+30m + 15m = t+45m), not now (t+70m + 15m).
	for range 3 {
		now = now.Add(8 * time.Minute)
		dec, ln := eng.Admit("bob", "bob_cli", "m1", nil)
		require.True(t, dec.Allowed)
		ln.Release()
	}
	// Jump 46m past start (past 30m cap + 15m re-acquire cooldown).
	now = now.Add(22 * time.Minute)
	dec, l3 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, l3.AutoReserved(), "re-acquire cooldown must anchor to maxUntil, not lazy check time")
	l3.Release()
}

func TestStatusForUserMatchesAdmitForAdminAndPausedAutoReserveHolder(t *testing.T) {
	now := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	eng, err := policy.New(testConfig(), "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Bob acquires member Auto-Reserve.
	dec, lBob := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, lBob.AutoReserved())
	lBob.Release()

	// Admin Alice can preempt member Auto-Reserve, so StatusForUser must report available.
	aliceSt := eng.StatusForUser("alice", "alice_cli")
	require.Equal(t, "available", aliceSt.Status)

	// Pause Bob while he holds Auto-Reserve: StatusForUser must report paused, not auto_reserved.
	require.NoError(t, eng.SetUserPause("bob", 2*time.Hour, "2h"))
	bobSt := eng.StatusForUser("bob", "bob_cli")
	require.Equal(t, "paused", bobSt.Status)
}

func TestSetUserAutoReserveCooldownSaveFailureAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 14, 14, 0, 0, 0, time.UTC)
	// Use a directory path as stateFile so writing state.yaml fails deterministically.
	eng, err := policy.New(testConfig(), "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	// 1. Expired Auto-Reserve must not be resurrected by changing cooldown.
	dec, l1 := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	l1.Release()
	now = now.Add(15 * time.Minute)
	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 30*time.Minute))
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)

	// 2. Save failure must not mutate in-memory autoReserve.
	badStatePath := filepath.Join(t.TempDir(), "state.yaml")
	eng2, err := policy.New(testConfig(), badStatePath, func() time.Time { return now })
	require.NoError(t, err)
	eng2.UpdateDiscoveredModels([]string{"m1"})
	// Replace stateFile path with a directory so atomic rename fails on save.
	require.NoError(t, os.Remove(badStatePath))
	require.NoError(t, os.Mkdir(badStatePath, 0o700))
	dec, l2 := eng2.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	l2.Release()
	origUntil := eng2.Snapshot().ReservationUntil
	err = eng2.SetUserAutoReserveCooldown("alice", 0)
	require.Error(t, err)
	require.Equal(t, policy.ReservationAutoReserve, eng2.Snapshot().ReservationState)
	require.Equal(t, origUntil, eng2.Snapshot().ReservationUntil)
}

func TestLegacyStateMigrationAndMaintenancePersistence(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	stateFile := filepath.Join(t.TempDir(), "state.yaml")

	// Write a legacy v0.3.0 state.yaml with user_auto_reserve_enabled only.
	legacyYAML := "user_auto_reserve_enabled:\n  alice: false\n"
	require.NoError(t, os.WriteFile(stateFile, []byte(legacyYAML), 0o600))

	cfg := testConfig()
	cfg.Policy.AutoReserveCooldown = 20 * time.Minute
	eng, err := policy.New(cfg, stateFile, func() time.Time { return now })
	require.NoError(t, err)

	snap := eng.Snapshot()
	for _, u := range snap.Users {
		if u.ID == "alice" {
			require.False(t, u.AutoReserveEnabled)
			require.Equal(t, "off", u.AutoReservePreset)
		}
		if u.ID == "bob" {
			require.True(t, u.AutoReserveEnabled)
			require.Equal(t, "20m", u.AutoReservePreset)
		}
	}

	// Enable maintenance, persist, and reload with a new default cooldown (30m).
	require.NoError(t, eng.SetMaintenance(true, "restarting oMLX"))
	cfg.Policy.AutoReserveCooldown = 30 * time.Minute
	eng2, err := policy.New(cfg, stateFile, func() time.Time { return now })
	require.NoError(t, err)

	snap2 := eng2.Snapshot()
	require.True(t, snap2.Maintenance)
	require.Equal(t, "restarting oMLX", snap2.MaintenanceReason)
	for _, u := range snap2.Users {
		require.Equal(t, int64(-1), u.AvailableAt, "maintenance must report indefinite unavailability")
		if u.ID == "bob" {
			require.Equal(t, "30m", u.AutoReservePreset, "inherited user cooldown must follow updated config default")
		}
	}
}

func TestRecordSessionStats(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 30, 0, 0, time.UTC)
	cfg := testConfig()

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	eng.RecordSessionStats("alice", "m1", now, false, 150)
	eng.RecordSessionStats("alice", "m1", now.Add(time.Second), true, 0)

	snap := eng.Snapshot()
	require.Equal(t, now, snap.ModelLastUsed["m1"])
	var found bool
	for _, u := range snap.Users {
		if u.ID == "alice" {
			found = true
			require.Equal(t, int64(1), u.SessionRequests)
			require.Equal(t, int64(150), u.SessionTokens)
			require.Equal(t, now.Add(time.Second), u.LastActive)
		}
	}
	require.True(t, found)
}

func TestStatusForUserIncludesModelInfoForAllowedModelsOnly(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 45, 0, 0, time.UTC)
	overall := 84
	cfg := testConfig()
	cfg.Models = map[string]config.ModelConfig{
		"m1": {URL: "https://example.com/m1", Tags: []string{"fast"}, Scores: config.ModelScores{Overall: &overall}},
		"m2": {URL: "https://example.com/m2", Tags: []string{"admin-only"}},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1", "m2"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	bobSt := eng.StatusForUser("bob", "bob_cli")
	require.Equal(t, []string{"m1"}, bobSt.Models)
	require.Contains(t, bobSt.ModelInfo, "m1")
	require.NotContains(t, bobSt.ModelInfo, "m2")
	require.Equal(t, 84, *bobSt.ModelInfo["m1"].Scores.Overall)

	aliceSt := eng.StatusForUser("alice", "alice_cli")
	require.Contains(t, aliceSt.ModelInfo, "m1")
	require.Contains(t, aliceSt.ModelInfo, "m2")
}

func TestConcurrencyCapAndRetryAfterPacing(t *testing.T) {
	now := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Upstream.MaxConcurrentRequests = 2
	cfg.Policy.AutoReserveCooldown = 10 * time.Minute

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Bob acquires two slots (and member Auto-Reserve via bob_cli).
	dec1, l1 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec1.Allowed)
	require.Equal(t, 2, dec1.ConcurrencyLimit)
	require.Equal(t, 1, dec1.ConcurrencyAvailable)

	dec2, l2 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec2.Allowed)
	require.Equal(t, 2, dec2.ConcurrencyLimit)
	require.Equal(t, 0, dec2.ConcurrencyAvailable)
	require.Equal(t, "bob", eng.Snapshot().ReservationHolderID)

	// StatusForUser reports concurrency capacity when enabled.
	st := eng.StatusForUser("bob", "bob_cli")
	require.Equal(t, 2, st.MaxConcurrentRequests)
	require.NotNil(t, st.ActiveRequests)
	require.Equal(t, 2, *st.ActiveRequests)

	// Admin capacity rejection must NOT preempt Bob's member Auto-Reserve.
	decAdmin, lAdmin := eng.Admit("alice", "alice_cli", "m1", nil)
	require.False(t, decAdmin.Allowed)
	require.Nil(t, lAdmin)
	require.Equal(t, http.StatusServiceUnavailable, decAdmin.HTTPStatus)
	require.Equal(t, "server_busy", decAdmin.Reason)
	require.GreaterOrEqual(t, decAdmin.RetryAfterSeconds, 3)
	require.LessOrEqual(t, decAdmin.RetryAfterSeconds, 15)
	require.Equal(t, 2, decAdmin.ConcurrencyLimit)
	require.Equal(t, 0, decAdmin.ConcurrencyAvailable)
	require.Equal(t, "bob", eng.Snapshot().ReservationHolderID)

	// Consecutive capacity rejections stay within [3, 15] seconds.
	for range 10 {
		d, _ := eng.Admit("alice", "alice_cli", "m1", nil)
		require.False(t, d.Allowed)
		require.GreaterOrEqual(t, d.RetryAfterSeconds, 3)
		require.LessOrEqual(t, d.RetryAfterSeconds, 15)
	}

	// Exempt requests (e.g. /v1/embeddings) bypass the concurrency cap and omit RateLimit headers.
	decEmb, lEmb := eng.AdmitWithOptions("bob", "bob_cli", "m1", nil, policy.AdmitOptions{ExemptConcurrency: true})
	require.True(t, decEmb.Allowed)
	require.Equal(t, 0, decEmb.ConcurrencyLimit)
	lEmb.Release()

	// Releasing a slot admits the next request, and idle status still reports ActiveRequests=0.
	l1.Release()
	dec3, l3 := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec3.Allowed)
	require.Equal(t, 0, dec3.ConcurrencyAvailable)
	l2.Release()
	l3.Release()

	stZero := eng.StatusForUser("bob", "bob_cli")
	require.NotNil(t, stZero.ActiveRequests)
	require.Equal(t, 0, *stZero.ActiveRequests)
}

func TestAdminPauseAndPerUserAutoReserve(t *testing.T) {
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	stateFile := filepath.Join(t.TempDir(), "state.yaml")

	// Simulate an older state.yaml that had user_auto_reserve_enabled: true for unconfigured carol.
	require.NoError(t, os.WriteFile(stateFile, []byte("user_auto_reserve_enabled:\n  carol: true\n"), 0o600))

	cfg := testConfig()
	eng, err := policy.New(cfg, stateFile, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Unconfigured carol must remain off after upgrade (not silently enabled by old state.yaml).
	for _, u := range eng.Snapshot().Users {
		if u.ID == "carol" {
			require.False(t, u.AutoReserveEnabled)
			require.Equal(t, "off", u.AutoReservePreset)
		}
	}

	// Admin alice acquires Auto-Reserve, then pauses herself: Auto-Reserve clears and alice is blocked.
	dec, lAlice := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, lAlice.AutoReserved())
	lAlice.Release()
	require.Equal(t, policy.ReservationAutoReserve, eng.Snapshot().ReservationState)

	require.NoError(t, eng.SetUserPause("alice", 2*time.Hour, "2h"))
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)

	dec, _ = eng.Admit("alice", "alice_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)
	require.Equal(t, "paused", dec.Reason)

	// While paused, admin alice must NOT preempt bob's active member Auto-Reserve.
	dec, lBob := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, lBob.AutoReserved())
	dec, _ = eng.Admit("alice", "alice_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, "paused", dec.Reason)
	require.Equal(t, "bob", eng.Snapshot().ReservationHolderID)
	lBob.Release()
	require.NoError(t, eng.CancelReservation())

	// Indefinite pause reports status "paused" with Indefinite true.
	require.NoError(t, eng.SetUserPause("alice", 0, "indef"))
	aliceSt := eng.StatusForUser("alice", "alice_cli")
	require.Equal(t, "paused", aliceSt.Status)
	require.True(t, aliceSt.Indefinite)

	// Manual reservation for paused admin still overrides pause; resuming restores normal access.
	require.NoError(t, eng.SetReservation("alice", time.Hour))
	dec, lRes := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lRes.Release()
	require.NoError(t, eng.CancelReservation())
	require.NoError(t, eng.SetUserPause("alice", 0, "off"))
	dec, lResume := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lResume.Release()
	require.NoError(t, eng.CancelReservation())

	// Enabling Auto-Reserve for carol (who has no client.auto_reserve: true) returns ErrNoAutoReserveClient.
	require.ErrorIs(t, eng.SetUserAutoReserveCooldown("carol", 10*time.Minute), policy.ErrNoAutoReserveClient)
	require.ErrorIs(t, eng.SetUserAutoReserve("carol", true), policy.ErrNoAutoReserveClient)

	// Unflagged sibling client (alice_webui) does NOT trigger Auto-Reserve even though alice_cli does.
	dec, lWeb := eng.Admit("alice", "alice_webui", "m1", nil)
	require.True(t, dec.Allowed)
	require.False(t, lWeb.AutoReserved())
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)
	lWeb.Release()

	// SetUserAutoReserve(user, true) clears any stored cooldown override so policy default applies dynamically.
	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 30*time.Minute))
	var custom time.Duration
	for _, u := range eng.Snapshot().Users {
		if u.ID == "alice" {
			custom = u.AutoReserveCustomCooldown
		}
	}
	require.Equal(t, 30*time.Minute, custom)

	require.NoError(t, eng.SetUserAutoReserve("alice", true))
	for _, u := range eng.Snapshot().Users {
		if u.ID == "alice" {
			require.True(t, u.AutoReserveEnabled)
			require.Zero(t, u.AutoReserveCustomCooldown)
			require.Equal(t, cfg.Policy.AutoReserveCooldown, u.AutoReserveCooldown)
		}
	}

	// Persisted cooldown for a user with no opted-in client produces a startup warning.
	warnState := filepath.Join(t.TempDir(), "warn-state.yaml")
	require.NoError(t, os.WriteFile(warnState, []byte("user_auto_reserve_cooldown:\n  carol: 15m\n"), 0o600))
	engWarn, err := policy.New(testConfig(), warnState, func() time.Time { return now })
	require.NoError(t, err)
	require.Len(t, engWarn.StartupWarnings(), 1)
	require.Contains(t, engWarn.StartupWarnings()[0], "carol")

	// Disabling Auto-Reserve for a user with no opted-in client deletes the stale override instead of writing "off".
	require.NoError(t, engWarn.SetUserAutoReserve("carol", false))
	engWarnReloaded, err := policy.New(testConfig(), warnState, func() time.Time { return now })
	require.NoError(t, err)
	require.Empty(t, engWarnReloaded.StartupWarnings())
	rawState, err := os.ReadFile(warnState)
	require.NoError(t, err)
	require.NotContains(t, string(rawState), "carol")

	// Reapplying default or changing an enabled cooldown does not extend an idle Auto-Reserve deadline.
	dec, lIdle := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lIdle.Release()
	origUntil := eng.Snapshot().ReservationUntil
	now = now.Add(9 * time.Minute)
	require.NoError(t, eng.SetUserAutoReserve("alice", true))
	require.Equal(t, origUntil, eng.Snapshot().ReservationUntil)
	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 30*time.Minute))
	require.Equal(t, origUntil, eng.Snapshot().ReservationUntil)
	now = now.Add(2 * time.Minute)
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)
}

func TestUserModelAccessPrecedenceAndPersistence(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "state.yaml")

	cfg := testConfig()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessDeny
	eng, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)

	eng.UpdateDiscoveredModels([]string{"m_open", "m_closed", "m_stale"})
	require.NoError(t, eng.SetModelMemberEnabled("m_open", true))
	require.NoError(t, eng.SetModelMemberEnabled("m_closed", false))

	// Override: allow bob on m_closed, deny bob on m_open, and try to deny admin (admin remains exempt).
	err = eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "bob", Model: "m_closed", Access: policy.ModelAccessAllow},
		{User: "bob", Model: "m_open", Access: policy.ModelAccessDeny},
		{User: "bob", Model: "m_stale", Access: policy.ModelAccessAllow},
		{User: "alice", Model: "m_closed", Access: policy.ModelAccessDeny},
	})
	require.NoError(t, err)

	// Shared evaluation across IsModelAllowedForUser, StatusForUser, and AdmitWithOptions.
	require.True(t, eng.IsModelAllowedForUser("alice", "m_closed"))
	require.True(t, eng.IsModelAllowedForUser("bob", "m_closed"))
	require.False(t, eng.IsModelAllowedForUser("bob", "m_open"))
	require.True(t, eng.IsModelAllowedForUser("carol", "m_open"))
	require.False(t, eng.IsModelAllowedForUser("carol", "m_closed"))

	bobStatus := eng.StatusForUser("bob", "bob_cli")
	require.Contains(t, bobStatus.Models, "m_closed")
	require.NotContains(t, bobStatus.Models, "m_open")

	dec, lease := eng.Admit("bob", "bob_cli", "m_open", func() {})
	require.False(t, dec.Allowed)
	require.Equal(t, "model_disabled", dec.Reason)
	require.Nil(t, lease)

	dec, lease = eng.Admit("bob", "bob_cli", "m_closed", func() {})
	require.True(t, dec.Allowed)
	lease.Release()

	// Unknown user in a batch rejects atomically without changing state.
	err = eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "carol", Model: "m_closed", Access: policy.ModelAccessAllow},
		{User: "ghost", Model: "m_closed", Access: policy.ModelAccessAllow},
	})
	require.ErrorIs(t, err, policy.ErrUnknownUser)
	require.False(t, eng.IsModelAllowedForUser("carol", "m_closed"))

	// Pruning a stale model also clears its per-user overrides.
	eng.UpdateDiscoveredModels([]string{"m_open", "m_closed"})
	require.NoError(t, eng.PruneModel("m_stale"))
	for _, r := range eng.Snapshot().UserModelAccess {
		require.NotEqual(t, "m_stale", r.Model)
	}

	// Reloading from state.yaml preserves overrides.
	reloaded, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	reloaded.UpdateDiscoveredModels([]string{"m_open", "m_closed"})
	require.True(t, reloaded.IsModelAllowedForUser("bob", "m_closed"))
	require.False(t, reloaded.IsModelAllowedForUser("bob", "m_open"))

	// Global change preserves overrides when clearOverrides is false, clears when true.
	require.NoError(t, reloaded.SetModelMemberEnabledWithOptions("m_closed", false, false))
	require.True(t, reloaded.IsModelAllowedForUser("bob", "m_closed"))
	require.NoError(t, reloaded.SetModelMemberEnabledWithOptions("m_closed", false, true))
	require.False(t, reloaded.IsModelAllowedForUser("bob", "m_closed"))
}

func TestSelfReservationLifecycleAndPauseInteraction(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	statePath := t.TempDir() + "/state.yaml"

	cfg := testConfig()
	cfg.Policy.MemberReservationMaxDuration = 0
	eng, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)

	// Disabled when cap is 0.
	require.ErrorIs(t, eng.SetSelfReservation("bob", 30*time.Minute, "focus"), policy.ErrSelfReservationDisabled)

	// Enable globally with 2h cap, but per-user default is still false.
	cfg.Policy.MemberReservationMaxDuration = 2 * time.Hour
	eng, err = policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	require.ErrorIs(t, eng.SetSelfReservation("bob", 30*time.Minute, "focus"), policy.ErrSelfReservationDisabled)

	// Opt in bob and carol via config.
	bobCfg := cfg.Users["bob"]
	bobCfg.SelfReserve = true
	cfg.Users["bob"] = bobCfg
	carolCfg := cfg.Users["carol"]
	carolCfg.SelfReserve = true
	cfg.Users["carol"] = carolCfg
	eng, err = policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)

	// Duration bounds enforced.
	require.ErrorIs(t, eng.SetSelfReservation("bob", 0, ""), policy.ErrSelfReservationDuration)
	require.ErrorIs(t, eng.SetSelfReservation("bob", 3*time.Hour, ""), policy.ErrSelfReservationDuration)

	// Unknown user rejected.
	require.ErrorIs(t, eng.SetSelfReservation("nobody", 30*time.Minute, ""), policy.ErrUnknownUser)

	// Maintenance blocks self-reservation.
	require.NoError(t, eng.SetMaintenance(true, "upgrade"))
	require.ErrorIs(t, eng.SetSelfReservation("bob", 30*time.Minute, "focus"), policy.ErrMaintenanceActive)
	require.NoError(t, eng.SetMaintenance(false, ""))

	// Paused caller cannot self-reserve.
	require.NoError(t, eng.SetUserPause("bob", time.Hour, "1h"))
	require.ErrorIs(t, eng.SetSelfReservation("bob", 30*time.Minute, "focus"), policy.ErrCallerPaused)
	require.NoError(t, eng.SetUserPause("bob", 0, "off"))

	// Bob can upgrade his own auto-reserve into a self-reservation.
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))
	require.NoError(t, eng.SetUserAutoReserve("bob", true))
	dec, lease := eng.Admit("bob", "bob_cli", "m1", func() {})
	require.True(t, dec.Allowed)
	lease.Release()
	require.NoError(t, eng.SetSelfReservation("bob", time.Hour, "training"))
	snap := eng.Snapshot()
	require.Equal(t, policy.ReservationManual, snap.ReservationState)
	require.Equal(t, "bob", snap.ReservationHolderID)
	require.True(t, snap.ReservationSelfReserved)

	// Carol cannot override or cancel Bob's self-reservation.
	require.ErrorIs(t, eng.SetSelfReservation("carol", 30*time.Minute, "mine"), policy.ErrReservationConflict)
	require.ErrorIs(t, eng.CancelSelfReservation("carol"), policy.ErrNoReservation)

	// Persistence preserves self_reserved flag.
	reloaded, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	require.True(t, reloaded.Snapshot().ReservationSelfReserved)

	// Admin pause cancels a self-reservation held by that user.
	require.NoError(t, reloaded.SetUserPause("bob", time.Hour, "1h"))
	require.Equal(t, policy.ReservationOpen, reloaded.Snapshot().ReservationState)
	require.NoError(t, reloaded.SetUserPause("bob", 0, "off"))

	// Admin-placed manual reservation is NOT canceled by admin pause or CancelSelfReservation.
	require.NoError(t, reloaded.SetReservation("bob", time.Hour))
	require.False(t, reloaded.Snapshot().ReservationSelfReserved)
	require.ErrorIs(t, reloaded.CancelSelfReservation("bob"), policy.ErrNoReservation)
	require.NoError(t, reloaded.SetUserPause("bob", time.Hour, "1h"))
	require.Equal(t, policy.ReservationManual, reloaded.Snapshot().ReservationState)
	require.NoError(t, reloaded.SetUserPause("bob", 0, "off"))
	require.NoError(t, reloaded.CancelReservation())

	// Admin extending a self-reservation promotes it so a pause no longer clears it.
	require.NoError(t, reloaded.SetSelfReservation("bob", 30*time.Minute, "focus"))
	require.True(t, reloaded.Snapshot().ReservationSelfReserved)
	require.NoError(t, reloaded.ExtendReservation(30*time.Minute))
	require.False(t, reloaded.Snapshot().ReservationSelfReserved)
	require.NoError(t, reloaded.SetUserPause("bob", time.Hour, "1h"))
	require.Equal(t, policy.ReservationManual, reloaded.Snapshot().ReservationState)
	require.NoError(t, reloaded.SetUserPause("bob", 0, "off"))
	require.NoError(t, reloaded.CancelReservation())

	// Another user's active auto-reserve conflicts with self-reservation, and CancelSelfReservation refuses Auto-Reserve.
	carolARCfg := cfg
	carolCli := carolARCfg.Clients["carol_cli"]
	carolCli.AutoReserve = true
	carolARCfg.Clients["carol_cli"] = carolCli
	reloadedCarol, err := policy.New(carolARCfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	require.NoError(t, reloadedCarol.SetUserAutoReserve("carol", true))
	reloadedCarol.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, reloadedCarol.SetModelMemberEnabled("m1", true))
	dec, lease = reloadedCarol.Admit("carol", "carol_cli", "m1", func() {})
	require.True(t, dec.Allowed)
	lease.Release()
	require.ErrorIs(t, reloadedCarol.SetSelfReservation("bob", 30*time.Minute, "focus"), policy.ErrReservationConflict)
	require.ErrorIs(t, reloadedCarol.CancelSelfReservation("carol"), policy.ErrNoReservation)
	require.NoError(t, reloadedCarol.CancelReservationForUser("carol"))
	require.Equal(t, policy.ReservationOpen, reloadedCarol.Snapshot().ReservationState)
}

func TestSelfReservationGlobalAndPerUserOverrides(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	statePath := t.TempDir() + "/state.yaml"

	cfg := testConfig()
	cfg.Policy.MemberReservationMaxDuration = 0
	eng, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)

	// Enable globally at runtime and opt in bob at runtime.
	require.NoError(t, eng.SetMemberReservationMaxDuration(2*time.Hour))
	require.Equal(t, 2*time.Hour, eng.Snapshot().MemberReservationMaxDuration)
	require.ErrorIs(t, eng.SetUserSelfReserve("nobody", true), policy.ErrUnknownUser)
	require.NoError(t, eng.SetUserSelfReserve("bob", true))
	require.NoError(t, eng.SetSelfReservation("bob", 30*time.Minute, "focus"))
	require.NoError(t, eng.CancelSelfReservation("bob"))

	// Carol remains disabled because her per-user default is false.
	require.ErrorIs(t, eng.SetSelfReservation("carol", 30*time.Minute, "bench"), policy.ErrSelfReservationDisabled)

	// Persist across reload.
	reloaded, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	require.Equal(t, 2*time.Hour, reloaded.Snapshot().MemberReservationMaxDuration)
	require.NoError(t, reloaded.SetSelfReservation("bob", time.Hour, "persisted"))
	require.NoError(t, reloaded.CancelSelfReservation("bob"))

	// Runtime disable of global cap blocks even opted-in users.
	require.NoError(t, reloaded.SetMemberReservationMaxDuration(0))
	require.Equal(t, time.Duration(0), reloaded.Snapshot().MemberReservationMaxDuration)
	require.ErrorIs(t, reloaded.SetSelfReservation("bob", 30*time.Minute, "blocked"), policy.ErrSelfReservationDisabled)

	// Save failure rolls back both global cap and per-user override.
	badPath := t.TempDir() + "/state.yaml"
	badEng, err := policy.New(cfg, badPath, func() time.Time { return now })
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(badPath, 0o700))
	require.Error(t, badEng.SetMemberReservationMaxDuration(time.Hour))
	require.Equal(t, time.Duration(0), badEng.Snapshot().MemberReservationMaxDuration)
	require.Error(t, badEng.SetUserSelfReserve("bob", true))
	for _, u := range badEng.Snapshot().Users {
		if u.ID == "bob" {
			require.False(t, u.SelfReserveEnabled)
		}
	}
}

func TestModelMemberChangedAtPersistence(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	statePath := t.TempDir() + "/state.yaml"

	cfg := testConfig()
	eng, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	// First toggle (default deny -> allow) records the change timestamp.
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))
	require.Equal(t, now, eng.Snapshot().ModelMemberChangedAt["m1"])

	// Re-applying the same state leaves the timestamp unchanged.
	later := now.Add(time.Hour)
	now = later
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))
	require.Equal(t, time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC), eng.Snapshot().ModelMemberChangedAt["m1"])

	// Toggling back to deny updates the timestamp.
	require.NoError(t, eng.SetModelMemberEnabled("m1", false))
	require.Equal(t, later, eng.Snapshot().ModelMemberChangedAt["m1"])

	// Persists across engine reload.
	reloaded, err := policy.New(cfg, statePath, func() time.Time { return later })
	require.NoError(t, err)
	reloaded.UpdateDiscoveredModels([]string{"m1"})
	require.Equal(t, later, reloaded.Snapshot().ModelMemberChangedAt["m1"])

	// Failed save rolls back the timestamp.
	require.NoError(t, os.Remove(statePath))
	require.NoError(t, os.Mkdir(statePath, 0o700))
	now = later.Add(time.Hour)
	require.Error(t, reloaded.SetModelMemberEnabled("m1", true))
	require.Equal(t, later, reloaded.Snapshot().ModelMemberChangedAt["m1"])
}
