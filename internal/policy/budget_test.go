package policy_test

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func budgetTestConfig() config.Config {
	cfg := testConfig()
	cfg.Policy.MemberReservationMaxDuration = time.Hour
	cfg.Users["alice"] = config.UserConfig{Name: "Alice", Role: config.RoleAdmin}
	cfg.Users["bob"] = config.UserConfig{Name: "Bob", Role: config.RoleMember, SelfReserve: true}
	cfg.Clients["alice_cli"] = config.ClientConfig{User: "alice", Key: "sk-alice"}
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"session": {
			Window:        10 * time.Minute,
			MaxActiveTime: 30 * time.Second,
		},
		"weekly": {
			Window:        24 * time.Hour,
			MaxActiveTime: 2 * time.Minute,
		},
	}

	return cfg
}

func TestBudgetEnforcementAndReset(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "state.yaml")

	eng, err := policy.New(budgetTestConfig(), statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Seed 20s for bob (below 30s session limit) and 60s for alice (admin, always exempt).
	eng.SeedBudgetUsage([]policy.ActiveTimeBucket{
		{
			UserID:     "bob",
			Minute:     now.Add(-5*time.Minute).UnixNano() / int64(time.Minute),
			DurationNs: int64(20 * time.Second),
		},
		{
			UserID:     "alice",
			Minute:     now.Add(-2*time.Minute).UnixNano() / int64(time.Minute),
			DurationNs: int64(60 * time.Second),
		},
	})

	// Admin is always exempt.
	dec, lease := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec.Allowed)
	lease.Release()
	require.Empty(t, eng.StatusForUser("alice", "alice_cli").Budgets)

	// Bob runs a 15s request which exhausts the 30s session budget upon release.
	dec, lease = eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	now = now.Add(15 * time.Second)
	lease.Release()

	// Next request returns 429 budget_exceeded with NoRetry and no multi-minute Retry-After.
	dec, lease = eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Nil(t, lease)
	require.Equal(t, http.StatusTooManyRequests, dec.HTTPStatus)
	require.Equal(t, "budget_exceeded", dec.Reason)
	require.True(t, dec.NoRetry)
	require.Equal(t, 0, dec.RetryAfterSeconds)
	require.Greater(t, dec.AvailableAt, now.Unix())

	// StatusForUser reports budget_exhausted.
	st := eng.StatusForUser("bob", "bob_cli")
	require.False(t, st.Available)
	require.Equal(t, "budget_exhausted", st.Status)
	require.NotNil(t, st.AvailableAt)
	require.Len(t, st.Budgets, 2)
	require.True(t, st.Budgets[0].Exhausted)

	// Self-reservation is rejected while budget is exhausted.
	require.ErrorIs(t, eng.SetSelfReservation("bob", 15*time.Minute, "need gpu"), policy.ErrBudgetExhausted)

	// Manual reservation does NOT exempt members from budgets.
	require.NoError(t, eng.SetReservationWithReason("bob", 15*time.Minute, "test"))
	dec, _ = eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusTooManyRequests, dec.HTTPStatus)
	require.NoError(t, eng.CancelReservation())

	// Reset persists watermark in state.yaml and immediately allows bob again.
	require.NoError(t, eng.ResetUserBudgets("bob"))
	dec, lease = eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	now = now.Add(5 * time.Second)
	lease.Release()

	// Restarting from statePath ignores pre-reset seeded usage.
	eng2, err := policy.New(budgetTestConfig(), statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng2.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng2.SetModelMemberEnabled("m1", true))
	eng2.SeedBudgetUsage([]policy.ActiveTimeBucket{
		{
			UserID:     "bob",
			Minute:     now.Add(-5*time.Minute).UnixNano() / int64(time.Minute),
			DurationNs: int64(25 * time.Second),
		},
		{UserID: "bob", Minute: now.UnixNano() / int64(time.Minute), DurationNs: int64(25 * time.Second)},
	})
	st2 := eng2.StatusForUser("bob", "bob_cli")
	require.True(t, st2.Available)
	require.Zero(t, st2.Budgets[0].UsedSeconds)
}

func TestBudgetReleasesIdleAutoReserve(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := budgetTestConfig()
	cfg.Users["bob"] = config.UserConfig{Name: "Bob", Role: config.RoleMember}
	bobCli := cfg.Clients["bob_cli"]
	bobCli.AutoReserve = true
	cfg.Clients["bob_cli"] = bobCli
	cfg.Policy.AutoReserveCooldown = 10 * time.Minute

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	now = now.Add(35 * time.Second)
	lease.Release()
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)

	dec, _ = eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusTooManyRequests, dec.HTTPStatus)
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)
}

func TestBudgetRoundTwoInvariants(t *testing.T) {
	t.Run("out-of-order timestamps preserve sorted sums", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 12, 5, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)

		eng.RecordBudgetUsage("bob", now.Add(-1*time.Minute), 12*time.Second)
		eng.RecordBudgetUsage("bob", now.Add(-4*time.Minute), 10*time.Second)
		eng.RecordBudgetUsage("bob", now.Add(-4*time.Minute), 5*time.Second)
		eng.RecordBudgetUsage("bob", now.Add(-2*time.Minute), 3*time.Second)

		st := eng.StatusForUser("bob", "bob_cli")
		require.InDelta(t, 30.0, st.Budgets[0].UsedSeconds, 0.001)
		require.True(t, st.Budgets[0].Exhausted)
		// Advancing to AvailableAt must clear the session budget.
		now = time.Unix(st.Budgets[0].AvailableAt, 0).UTC()
		stAfter := eng.StatusForUser("bob", "bob_cli")
		require.False(t, stAfter.Budgets[0].Exhausted)
	})

	t.Run("in-flight request straddling reset charges only post-reset duration", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"m1"})
		require.NoError(t, eng.SetModelMemberEnabled("m1", true))

		dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
		require.True(t, dec.Allowed)
		now = now.Add(20 * time.Second)
		require.NoError(t, eng.ResetUserBudgets("bob"))
		now = now.Add(7 * time.Second)
		lease.Release()

		st := eng.StatusForUser("bob", "bob_cli")
		require.InDelta(t, 7.0, st.Budgets[0].UsedSeconds, 0.001)
	})

	t.Run("RetryAfterSeconds rounds up fractional wait under 60s", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"m1"})
		require.NoError(t, eng.SetModelMemberEnabled("m1", true))

		eng.RecordBudgetUsage("bob", now, 30*time.Second)
		// Window is 10m, bucket expires at 12:11:00. Set clock to 12:10:50.200 (9.8s wait).
		now = time.Date(2026, 12, 20, 12, 10, 50, 200_000_000, time.UTC)
		dec, _ := eng.Admit("bob", "bob_cli", "m1", nil)
		require.False(t, dec.Allowed)
		require.Equal(t, http.StatusTooManyRequests, dec.HTTPStatus)
		require.Equal(t, 10, dec.RetryAfterSeconds)
	})
}

func FuzzBudgetLedger(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{1, 1, 1, 1, 2, 2, 3, 4, 0})

	f.Fuzz(func(t *testing.T, ops []byte) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"m1"})
		require.NoError(t, eng.SetModelMemberEnabled("m1", true))

		for _, op := range ops {
			switch op % 7 {
			case 0:
				eng.SeedBudgetUsage([]policy.ActiveTimeBucket{
					{
						UserID:     "bob",
						Minute:     now.Add(-time.Duration(op)*time.Minute).UnixNano() / int64(time.Minute),
						DurationNs: int64(op) * int64(time.Second),
					},
				})
			case 1:
				dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
				if dec.Allowed && lease != nil {
					now = now.Add(time.Duration(op%25+1) * time.Second)
					lease.Release()
				}
			case 2:
				eng.RecordBudgetUsage("bob", now, time.Duration(op%40)*time.Second)
			case 3:
				now = now.Add(time.Duration(op%120+1) * time.Second)
			case 4:
				_ = eng.ResetUserBudgets("bob")
			case 5:
				st := eng.StatusForUser("bob", "bob_cli")
				for _, bs := range st.Budgets {
					require.GreaterOrEqual(t, bs.UsedSeconds, float64(0))
					require.GreaterOrEqual(t, bs.Utilization, float64(0))
					require.Greater(t, bs.LimitSeconds, float64(0))
				}
			case 6:
				assertBudgetClearsAtAvailableAt(t, eng, &now)
			}
		}
	})
}

func assertBudgetClearsAtAvailableAt(t *testing.T, eng *policy.Engine, now *time.Time) {
	t.Helper()

	st := eng.StatusForUser("bob", "bob_cli")
	for _, bs := range st.Budgets {
		if !bs.Exhausted || bs.AvailableAt <= 0 {
			continue
		}
		require.GreaterOrEqual(t, bs.AvailableAt, now.Unix())
		*now = time.Unix(bs.AvailableAt, 0).UTC()
		stAfter := eng.StatusForUser("bob", "bob_cli")
		for _, after := range stAfter.Budgets {
			if after.ID == bs.ID {
				require.False(t, after.Exhausted)
			}
		}

		return
	}
}

func TestBuildBudgetReleases(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		window    time.Duration
		numMin    int
		stepMin   int
		wantExact int
	}{
		{name: "under cap", window: 5 * time.Hour, numMin: 10, stepMin: 1, wantExact: 10},
		{name: "clustered 60m", window: 7 * 24 * time.Hour, numMin: 60, stepMin: 1, wantExact: 24},
		{name: "dense 24h", window: 24 * time.Hour, numMin: 1440, stepMin: 1, wantExact: 24},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := config.Default()
			cfg.Users = map[string]config.UserConfig{
				"bob": {Name: "Bob", Role: config.RoleMember},
			}
			cfg.Clients = map[string]config.ClientConfig{
				"bob_cli": {User: "bob", Key: "sk-bob"},
			}
			cfg.Policy.Budgets = map[string]config.BudgetConfig{
				"roll": {
					Window:        tc.window,
					MaxActiveTime: 100 * time.Hour,
				},
			}

			eng, err := policy.New(cfg, "", func() time.Time { return now })
			require.NoError(t, err)

			start := now.Add(-tc.window + 5*time.Minute)
			var wantTotal float64
			for i := range tc.numMin {
				at := start.Add(time.Duration(i*tc.stepMin) * time.Minute)
				dur := time.Duration(5+i%10) * time.Second
				eng.RecordBudgetUsage("bob", at, dur)
				wantTotal += dur.Seconds()
			}

			st := eng.StatusForUser("bob", "bob_cli")
			require.Len(t, st.Budgets, 1)
			rels := st.Budgets[0].Releases
			require.NotEmpty(t, rels)
			require.LessOrEqual(t, len(rels), tc.wantExact)

			var gotTotal float64
			for i, r := range rels {
				require.Positive(t, r.Seconds)
				gotTotal += r.Seconds
				if i > 0 {
					require.Greater(t, r.At, rels[i-1].At)
				}
			}
			require.InDelta(t, wantTotal, gotTotal, 0.01)
		})
	}

	// Admission check does not allocate or need releases.
	cfg := config.Default()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{"bob": {Name: "Bob", Role: config.RoleMember}}
	cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"roll": {Window: time.Hour, MaxActiveTime: 10 * time.Second},
	}
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.RecordBudgetUsage("bob", now.Add(-time.Minute), 15*time.Second)
	dec, _ := eng.Admit("bob", "bob_cli", "m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, "budget_exceeded", dec.Reason)
}

func TestBudgetReleasesIdleSelfReservationOnly(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := budgetTestConfig()
	cfg.Policy.MemberReservationMaxDuration = time.Hour
	cfg.Users["bob"] = config.UserConfig{Name: "Bob", Role: config.RoleMember, SelfReserve: true}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})
	require.NoError(t, eng.SetModelMemberEnabled("m1", true))

	// Self-reservation releases when holder exhausts budget on final request release.
	require.NoError(t, eng.SetSelfReservation("bob", 30*time.Minute, "coding"))
	dec, lease := eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	now = now.Add(35 * time.Second)
	lease.Release()
	require.Equal(t, policy.ReservationOpen, eng.Snapshot().ReservationState)

	// Admin-placed reservation survives holder budget exhaustion.
	require.NoError(t, eng.ResetUserBudgets("bob"))
	require.NoError(t, eng.SetReservation("bob", 30*time.Minute))
	dec, lease = eng.Admit("bob", "bob_cli", "m1", nil)
	require.True(t, dec.Allowed)
	now = now.Add(35 * time.Second)
	lease.Release()
	require.Equal(t, policy.ReservationManual, eng.Snapshot().ReservationState)
}

func TestSeedBudgetUsagePreservesPostResetMinuteWhenFiltered(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 30, 0, time.UTC)
	cfg := budgetTestConfig()
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	require.NoError(t, eng.ResetUserBudgets("bob"))
	eng.SeedBudgetUsage([]policy.ActiveTimeBucket{
		{
			UserID:        "bob",
			Minute:        now.UnixNano() / int64(time.Minute),
			DurationNs:    int64(12 * time.Second),
			ResetFiltered: true,
		},
	})
	st := eng.StatusForUser("bob", "bob_cli")
	require.InDelta(t, 12.0, st.Budgets[0].UsedSeconds, 0.1)
}

func TestBudgetExhaustionForecast(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{"bob": {Name: "Bob", Role: config.RoleMember}}
	cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"hourly": {Window: 2 * time.Hour, MaxActiveTime: 25 * time.Minute},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	// Short 2-minute burst is suppressed (< 3 active minutes).
	eng.RecordBudgetUsage("bob", now.Add(-1*time.Minute), 90*time.Second)
	eng.RecordBudgetUsage("bob", now, 90*time.Second)
	st := eng.StatusForUser("bob", "bob_cli")
	require.Zero(t, st.Budgets[0].EstimatedExhaustionAt)

	// Sustained 15-minute pace (60s/min) predicts exhaustion within 2 hours.
	for i := range 15 {
		eng.RecordBudgetUsage("bob", now.Add(-time.Duration(i)*time.Minute), time.Minute)
	}
	st = eng.StatusForUser("bob", "bob_cli")
	require.False(t, st.Budgets[0].Exhausted)
	require.Greater(t, st.Budgets[0].EstimatedExhaustionAt, now.Unix())

	// Idle for 6 minutes suppresses the forecast.
	now = now.Add(6 * time.Minute)
	st = eng.StatusForUser("bob", "bob_cli")
	require.Zero(t, st.Budgets[0].EstimatedExhaustionAt)

	// Already exhausted suppresses the forecast.
	eng.RecordBudgetUsage("bob", now, 30*time.Minute)
	st = eng.StatusForUser("bob", "bob_cli")
	require.True(t, st.Budgets[0].Exhausted)
	require.Zero(t, st.Budgets[0].EstimatedExhaustionAt)
}
