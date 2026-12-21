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
	require.Nil(t, eng.Snapshot().AutoReserveHold)

	require.NoError(t, eng.SetUserPause("bob", 0, "off"))

	// Bob holding Auto-Reserve is still subject to model toggles (m2 disabled -> 403).
	dec, lease = eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lease.Release()
	dec, _ = eng.Admit("bob", "bob_cli", "m2", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusForbidden, dec.HTTPStatus)

	// Releasing with a non-holder filter keeps Bob's hold, releasing without one opens the server.
	require.NoError(t, eng.ReleaseAutoReserve("", "carol"))
	require.Equal(t, "bob", eng.Snapshot().AutoReserveHold.UserID)
	require.NoError(t, eng.ReleaseAutoReserve("", ""))

	// Alice CLI acquires Auto-Reserve; sibling alice_webui must NOT extend cooldown.
	dec, lease = eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lease.Release()
	require.NotNil(t, eng.Snapshot().AutoReserveHold)

	// Advance 9m: alice_webui runs a background call (must NOT reset 10m cooldown).
	now = now.Add(9 * time.Minute)
	dec, webLease := eng.Admit("alice", "alice_webui", "m1", nil)
	require.True(t, dec.Allowed)
	webLease.Release()

	// Advance 2m more (total 11m since alice_cli finished): Auto-Reserve must have expired.
	now = now.Add(2 * time.Minute)
	require.Nil(t, eng.Snapshot().AutoReserveHold)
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

	// Aborting outside maintenance spares the Auto-Reserve holder.
	aliceCtx, aliceCancel := context.WithCancel(context.Background())
	dec, aliceLease := eng.Admit("alice", "alice_cli", "m1", aliceCancel)
	require.True(t, dec.Allowed)
	require.True(t, aliceLease.AutoReserved())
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
	switch op % 18 {
	case 0:
		_ = eng.ReleaseAutoReserve("", "bob")
	case 1:
		_ = eng.ReleaseAutoReserve("", "")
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
		dec, lease := eng.Admit("alice", "alice_cli", "m1", nil)
		if dec.Allowed {
			*held = append(*held, lease)
		}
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
	case 14:
		_ = eng.SetModelMemberEnabledWithOptions("m1", op%2 == 0, op%3 == 0)
	case 15:
		eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
			{ID: "m1", Kind: "chat", Upstream: "llm"},
		})
	case 16:
		eng.RecordNamedUpstreamHealth("llm", "llm", "omlx", "http://127.0.0.1:8000", op%2 == 0, 1, "")
	case 17:
		_ = eng.SetClientAutoReserve([]string{"alice_cli", "bob_cli", "carol_cli", "nope"}[int(op/18)%4], op%2 == 0)
	}
}

func FuzzPolicyActions(f *testing.F) {
	f.Add([]byte{4, 4, 4, 4, 9, 4, 10, 4})
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{4, 0, 4, 12, 13, 27, 9, 12})
	f.Add([]byte{6, 17, 4, 35, 4, 53, 5, 71})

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

func TestAutoReserveCooldownAndSelfStatus(t *testing.T) {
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
	require.Equal(t, 30*time.Minute, aliceSnap.AutoReserveCooldown)

	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)
	require.Equal(t, "auto_reserve", dec.Reason)
	require.NotContains(t, dec.Message, "Alice")
	require.Contains(t, dec.AdminMessage, "Alice")

	// #25: StatusForUser reports caller's own availability and models without leaking holder names to members.
	bobStatus := eng.StatusForUser("bob", "bob_cli")
	require.False(t, bobStatus.Available)
	require.Equal(t, "auto_reserved", bobStatus.Status)
	require.Empty(t, bobStatus.Holder)
	require.NotNil(t, bobStatus.AvailableAt)
	require.Equal(t, []string{"m1"}, bobStatus.Models)

	aliceStatus := eng.StatusForUser("alice", "alice_cli")
	require.True(t, aliceStatus.Available)
	require.Equal(t, "holding_auto_reserve", aliceStatus.Status)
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
	require.Equal(t, "alice", eng.Snapshot().AutoReserveHold.UserID)
	bobLease.Release()
	aliceLease.Release()
	require.NoError(t, eng.ReleaseAutoReserve("", ""))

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
	require.Equal(t, now.Add(6*time.Minute), eng.Snapshot().AutoReserveHold.Until)

	// At t+30m, Auto-Reserve releases back to Open and Bob enters 15m re-acquire cooldown.
	now = now.Add(6 * time.Minute)
	require.Nil(t, eng.Snapshot().AutoReserveHold)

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
	require.NoError(t, eng.ReleaseAutoReserve("", ""))

	dec, leaseB := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	leaseA.Release()
	require.True(
		t,
		eng.Snapshot().AutoReserveHold.InUse,
		"releasing old leaseA must not decrement new leaseB's Auto-Reserve",
	)
	leaseB.Release()
	require.False(t, eng.Snapshot().AutoReserveHold.InUse)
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
	require.Nil(t, eng.Snapshot().AutoReserveHold)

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
	origUntil := eng2.Snapshot().AutoReserveHold.Until
	err = eng2.SetClientAutoReserve("alice_cli", false)
	require.Error(t, err)
	require.NotNil(t, eng2.Snapshot().AutoReserveHold)
	require.Equal(t, origUntil, eng2.Snapshot().AutoReserveHold.Until)
}

func TestLegacyStateMigrationAndMaintenancePersistence(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	stateFile := filepath.Join(t.TempDir(), "state.yaml")

	// Per-user "off" values from older versions are dropped, and stored cooldowns keep working.
	legacyYAML := "user_auto_reserve_cooldown:\n  alice: \"off\"\n  bob: 5m\n"
	require.NoError(t, os.WriteFile(stateFile, []byte(legacyYAML), 0o600))

	cfg := testConfig()
	cfg.Policy.AutoReserveCooldown = 20 * time.Minute
	eng, err := policy.New(cfg, stateFile, func() time.Time { return now })
	require.NoError(t, err)

	snap := eng.Snapshot()
	for _, u := range snap.Users {
		if u.ID == "alice" {
			require.Equal(t, 20*time.Minute, u.AutoReserveCooldown)
		}
		if u.ID == "bob" {
			require.Equal(t, 5*time.Minute, u.AutoReserveCooldown)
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
			require.Equal(t, 5*time.Minute, u.AutoReserveCooldown, "stored user cooldown must survive a config change")
		}
		if u.ID == "alice" {
			require.Equal(t, 30*time.Minute, u.AutoReserveCooldown, "inherited cooldown must follow config default")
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
	require.Equal(t, "bob", eng.Snapshot().AutoReserveHold.UserID)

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
	require.Equal(t, "bob", eng.Snapshot().AutoReserveHold.UserID)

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

	cfg := testConfig()
	eng, err := policy.New(cfg, stateFile, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Admin alice acquires Auto-Reserve, then pauses herself: Auto-Reserve clears and alice is blocked.
	dec, lAlice := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	require.True(t, lAlice.AutoReserved())
	lAlice.Release()
	require.NotNil(t, eng.Snapshot().AutoReserveHold)

	require.NoError(t, eng.SetUserPause("alice", 2*time.Hour, "2h"))
	require.Nil(t, eng.Snapshot().AutoReserveHold)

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
	require.Equal(t, "bob", eng.Snapshot().AutoReserveHold.UserID)
	lBob.Release()
	require.NoError(t, eng.ReleaseAutoReserve("", ""))

	// Indefinite pause reports status "paused" with Indefinite true.
	require.NoError(t, eng.SetUserPause("alice", 0, "indef"))
	aliceSt := eng.StatusForUser("alice", "alice_cli")
	require.Equal(t, "paused", aliceSt.Status)
	require.True(t, aliceSt.Indefinite)

	require.NoError(t, eng.SetUserPause("alice", 0, "off"))
	dec, lResume := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lResume.Release()
	require.NoError(t, eng.ReleaseAutoReserve("", ""))

	// Unflagged sibling client (alice_webui) does NOT trigger Auto-Reserve even though alice_cli does.
	dec, lWeb := eng.Admit("alice", "alice_webui", "m1", nil)
	require.True(t, dec.Allowed)
	require.False(t, lWeb.AutoReserved())
	require.Nil(t, eng.Snapshot().AutoReserveHold)
	lWeb.Release()

	// A zero cooldown clears any stored cooldown override so policy default applies dynamically.
	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 30*time.Minute))
	var custom time.Duration
	for _, u := range eng.Snapshot().Users {
		if u.ID == "alice" {
			custom = u.AutoReserveCustomCooldown
		}
	}
	require.Equal(t, 30*time.Minute, custom)

	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 0))
	for _, u := range eng.Snapshot().Users {
		if u.ID == "alice" {
			require.Zero(t, u.AutoReserveCustomCooldown)
			require.Equal(t, cfg.Policy.AutoReserveCooldown, u.AutoReserveCooldown)
		}
	}

	// Reapplying default or changing an enabled cooldown does not extend an idle Auto-Reserve deadline.
	dec, lIdle := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lIdle.Release()
	origUntil := eng.Snapshot().AutoReserveHold.Until
	now = now.Add(9 * time.Minute)
	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 0))
	require.Equal(t, origUntil, eng.Snapshot().AutoReserveHold.Until)
	require.NoError(t, eng.SetUserAutoReserveCooldown("alice", 30*time.Minute))
	require.Equal(t, origUntil, eng.Snapshot().AutoReserveHold.Until)
	now = now.Add(2 * time.Minute)
	require.Nil(t, eng.Snapshot().AutoReserveHold)
}

func TestSetClientAutoReserve(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	stateYAML := "client_auto_reserve:\n  gone_cli: true\n  bob_cli: true\n"
	require.NoError(t, os.WriteFile(stateFile, []byte(stateYAML), 0o600))

	cfg := testConfig()
	cfg.Policy.MaxUserAPIKeys = 1
	eng, err := policy.New(cfg, stateFile, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	client := func(e *policy.Engine, id string) policy.ClientSummary {
		for _, u := range e.Snapshot().Users {
			for _, c := range u.Clients {
				if c.ID == id {
					return c
				}
			}
		}
		t.Fatalf("client %s not found", id)

		return policy.ClientSummary{}
	}
	claims := func(e *policy.Engine, user, id string) bool {
		dec, lease := e.Admit(user, id, "m1", nil)
		require.True(t, dec.Allowed)
		defer lease.Release()

		return lease.AutoReserved()
	}

	// Only the override of the unknown client is worth a warning. The one matching the config is dropped.
	require.Len(t, eng.StartupWarnings(), 1)
	require.Contains(t, eng.StartupWarnings()[0], "gone_cli")
	require.False(t, client(eng, "bob_cli").AutoReserveOverridden)
	require.ErrorIs(t, eng.SetClientAutoReserve("gone_cli", true), policy.ErrUnknownClient)

	// A client that is off in config can be switched on, and the override survives a restart.
	require.False(t, claims(eng, "carol", "carol_cli"))
	require.NoError(t, eng.SetClientAutoReserve("carol_cli", true))
	require.True(t, client(eng, "carol_cli").AutoReserveOverridden)
	eng, err = policy.New(cfg, stateFile, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.True(t, claims(eng, "carol", "carol_cli"))
	require.Equal(t, "carol", eng.Snapshot().AutoReserveHold.UserID)

	// A portal API key starts off, can be switched on, and keeps the hold when the other client goes off.
	key, _, err := eng.CreateUserAPIKey("carol", "laptop")
	require.NoError(t, err)
	require.False(t, claims(eng, "carol", key.ID))
	require.NoError(t, eng.SetClientAutoReserve(key.ID, true))
	require.True(t, claims(eng, "carol", key.ID))
	require.NoError(t, eng.SetClientAutoReserve("carol_cli", false))
	require.False(t, client(eng, "carol_cli").AutoReserveOverridden)
	require.NotNil(t, eng.Snapshot().AutoReserveHold)

	// Switching off the last claiming client releases the hold.
	require.NoError(t, eng.SetClientAutoReserve(key.ID, false))
	require.Nil(t, eng.Snapshot().AutoReserveHold)

	// Revoking a key drops its override from state.yaml.
	require.NoError(t, eng.SetClientAutoReserve(key.ID, true))
	require.NoError(t, eng.RevokeAPIKey(key.ID, ""))
	raw, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "client_auto_reserve")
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

func TestStateFileWithRemovedReservationKeysLoads(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	require.NoError(t, os.WriteFile(stateFile, []byte(`
reservations:
  default:
    user_id: bob
    start_at: 2026-12-21T09:00:00Z
member_reservation_max_duration: 2h
user_self_reserve_enabled:
  bob: true
user_pauses:
  carol:
    preset: indef
`), 0o600))

	eng, err := policy.New(testConfig(), stateFile, time.Now)
	require.NoError(t, err)
	require.Nil(t, eng.Snapshot().AutoReserveHold)
	require.Equal(t, "paused", eng.StatusForUser("carol", "carol_cli").Status)

	// The next save drops the keys.
	require.NoError(t, eng.SetMaintenance(true, ""))
	raw, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "reserv")
	require.Contains(t, string(raw), "carol")
}
