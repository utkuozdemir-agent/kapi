package policy

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func newQueueTestEngine(t *testing.T, maxConc, maxQueued int, timeout time.Duration, nowFn func() time.Time) *Engine {
	t.Helper()

	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = maxConc
	cfg.Upstream.MaxQueuedRequests = maxQueued
	cfg.Upstream.QueueTimeout = timeout
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
		"carol": {Name: "Carol", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k-a"},
		"bob_cli":   {User: "bob", Key: "k-b"},
		"carol_cli": {User: "carol", Key: "k-c"},
	}

	eng, err := New(cfg, "", nowFn)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	return eng
}

func TestFairQueueDisabledByDefault(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 0, 5*time.Second, func() time.Time { return now })

	dec1, lease1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.True(t, dec1.Allowed)
	defer lease1.Release()

	dec2, lease2 := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
	require.False(t, dec2.Allowed)
	require.Equal(t, "server_busy", dec2.Reason)
	require.Nil(t, lease2)
}

func TestFairQueueFewestActiveFirstAndNoBarging(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 2, 4, 5*time.Second, func() time.Time { return now })

	// Alice holds both slots.
	_, a1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	_, a2 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, a1)
	require.NotNil(t, a2)

	type res struct {
		who   string
		dec   Decision
		lease *Lease
	}
	order := make(chan res, 2)

	// Alice queues first, Bob queues second.
	go func() {
		dec, l := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
		order <- res{who: "alice", dec: dec, lease: l}
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)

	go func() {
		dec, l := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		order <- res{who: "bob", dec: dec, lease: l}
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 2
	}, time.Second, 2*time.Millisecond)

	// Fresh Carol arrival cannot barge ahead of waiters even with a direct Admit call.
	decBarged, lBarged := eng.AdmitWithOptions("carol", "carol_cli", "m1", func() {}, AdmitOptions{})
	require.False(t, decBarged.Allowed)
	require.Equal(t, "server_busy", decBarged.Reason)
	require.Nil(t, lBarged)

	// Releasing one slot must dispatch Bob (0 active) ahead of Alice (1 active).
	a1.Release()
	first := <-order
	require.True(t, first.dec.Allowed)
	require.Equal(t, "bob", first.who)

	a2.Release()
	second := <-order
	require.True(t, second.dec.Allowed)
	require.Equal(t, "alice", second.who)

	first.lease.Release()
	second.lease.Release()
	require.Equal(t, 0, eng.Snapshot().Groups[0].QueuedRequests)
}

func TestFairQueuePolicyRecheckCancelAndTimeout(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 4, 80*time.Millisecond, func() time.Time { return now })

	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, l1)

	// Waiter canceled by client context returns 499 and frees RAM guard.
	ctx, cancel := context.WithCancel(t.Context())
	cancelDone := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(ctx, "bob", "bob_cli", "m1", func() {}, AdmitOptions{BodyBytes: 1024})
		cancelDone <- dec
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)
	cancel()
	cDec := <-cancelDone
	require.False(t, cDec.Allowed)
	require.Equal(t, 499, cDec.HTTPStatus)
	require.Equal(t, "client_canceled", cDec.Reason)

	eng.mu.Lock()
	require.Equal(t, int64(0), eng.queuedBodyBytes)
	eng.mu.Unlock()

	// Waiter that hits queue timeout returns 503 server_busy.
	timeoutDone := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		timeoutDone <- dec
	}()
	tDec := <-timeoutDone
	require.False(t, tDec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, tDec.HTTPStatus)
	require.Equal(t, "server_busy", tDec.Reason)
	require.GreaterOrEqual(t, tDec.RetryAfterSeconds, 1)
	require.Less(t, tDec.RetryAfterSeconds, 60)

	// Maintenance enabled while queued produces maintenance denial on dequeue.
	maintDone := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		maintDone <- dec
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)
	require.NoError(t, eng.SetMaintenance(true, "updating"))
	l1.Release()
	mDec := <-maintDone
	require.False(t, mDec.Allowed)
	require.Equal(t, "maintenance", mDec.Reason)
}

func TestFairQueueRAMGuard(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 8, 5*time.Second, func() time.Time { return now })

	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, l1)

	done := make(chan Decision, 1)
	go func() {
		dec, l := eng.AdmitWait(
			t.Context(),
			"bob",
			"bob_cli",
			"m1",
			func() {},
			AdmitOptions{BodyBytes: int(maxQueuedBodyBytes)},
		)
		if l != nil {
			l.Release()
		}
		done <- dec
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)

	// A second waiter that pushes past 64 MiB is rejected immediately with server_busy.
	decOver, lOver := eng.AdmitWait(t.Context(), "carol", "carol_cli", "m1", func() {}, AdmitOptions{BodyBytes: 1})
	require.False(t, decOver.Allowed)
	require.Equal(t, "server_busy", decOver.Reason)
	require.Nil(t, lOver)

	l1.Release()
	decBob := <-done
	require.True(t, decBob.Allowed)
	eng.mu.Lock()
	require.Equal(t, int64(0), eng.queuedBodyBytes)
	eng.mu.Unlock()
}

func TestAdaptiveRetryAfterEWMA(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 0, 5*time.Second, func() time.Time { return now })

	// Warm up EWMA with 6 completions of ~40s each.
	for range 6 {
		dec, l := eng.AdmitWithOptions("alice", "alice_cli", "m1", func() {}, AdmitOptions{})
		require.True(t, dec.Allowed)
		now = now.Add(40 * time.Second)
		l.Release()
	}

	// Hold slot for 10s -> remaining EWMA is ~30s, so Retry-After should exceed the static 15s cap.
	dec, l := eng.AdmitWithOptions("alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.True(t, dec.Allowed)
	now = now.Add(10 * time.Second)

	denied, _ := eng.AdmitWithOptions("bob", "bob_cli", "m1", func() {}, AdmitOptions{})
	require.False(t, denied.Allowed)
	require.Equal(t, "server_busy", denied.Reason)
	require.GreaterOrEqual(t, denied.RetryAfterSeconds, 25)
	require.LessOrEqual(t, denied.RetryAfterSeconds, 59)
	l.Release()
}

func FuzzFairQueueTransitions(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add([]byte{0, 0, 1, 1, 2, 3, 2, 4, 5, 5})

	f.Fuzz(func(t *testing.T, ops []byte) {
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		eng := newQueueTestEngine(t, 2, 4, 30*time.Millisecond, func() time.Time { return now })
		users := []struct{ id, cli string }{
			{"alice", "alice_cli"},
			{"bob", "bob_cli"},
			{"carol", "carol_cli"},
		}

		var (
			mu      sync.Mutex
			leases  []*Lease
			cancels []context.CancelFunc
			wg      sync.WaitGroup
		)

		for _, op := range ops {
			u := users[int(op)%len(users)]
			switch op % 5 {
			case 0, 1:
				ctx, cancel := context.WithCancel(t.Context())
				mu.Lock()
				cancels = append(cancels, cancel)
				mu.Unlock()
				wg.Add(1)
				go func(uid, cid string, bodyBytes int) {
					defer wg.Done()
					dec, l := eng.AdmitWait(ctx, uid, cid, "m1", func() {}, AdmitOptions{BodyBytes: bodyBytes})
					if dec.Allowed && l != nil {
						mu.Lock()
						leases = append(leases, l)
						mu.Unlock()
					}
				}(u.id, u.cli, int(op)*16)
			case 2:
				mu.Lock()
				if len(leases) > 0 {
					l := leases[0]
					leases = leases[1:]
					mu.Unlock()
					l.Release()
				} else {
					mu.Unlock()
				}
			case 3:
				mu.Lock()
				if len(cancels) > 0 {
					c := cancels[0]
					cancels = cancels[1:]
					mu.Unlock()
					c()
				} else {
					mu.Unlock()
				}
			case 4:
				eng.mu.Lock()
				require.LessOrEqual(t, eng.countedActiveInGroupLocked("default"), 2)
				require.GreaterOrEqual(t, eng.queuedBodyBytes, int64(0))
				require.LessOrEqual(t, len(eng.waiters["default"]), 4)
				eng.mu.Unlock()
			}
		}

		mu.Lock()
		for _, c := range cancels {
			c()
		}
		for _, l := range leases {
			l.Release()
		}
		leases = nil
		mu.Unlock()

		wg.Wait()

		mu.Lock()
		for _, l := range leases {
			l.Release()
		}
		mu.Unlock()

		eng.mu.Lock()
		require.Empty(t, eng.waiters["default"])
		require.Equal(t, int64(0), eng.queuedBodyBytes)
		require.Equal(t, 0, eng.countedActiveInGroupLocked("default"))
		eng.mu.Unlock()
	})
}
