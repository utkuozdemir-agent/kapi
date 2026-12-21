package proxy

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestMultiGroupCandidateFailoverAndPin(t *testing.T) {
	var hitsA, hitsB atomic.Int32
	var failA atomic.Bool

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			if failA.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"dup-llm","context_length":8192}]}`))
			return
		}
		hitsA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"dup-llm","context_length":32768}]}`))
			return
		}
		hitsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"2","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srvB.Close()

	cfg := config.Config{
		Groups: map[string]config.GroupConfig{
			"host_a": {Name: "Host A", MaxConcurrentRequests: new(2), AutoReserve: new(true)},
			"host_b": {Name: "Host B", MaxConcurrentRequests: new(2), AutoReserve: new(true)},
		},
		Upstreams: map[string]config.NamedUpstreamConfig{
			"a_llm": {
				Name:               "A LLM",
				URL:                srvA.URL,
				Group:              "host_a",
				HeaderTimeout:      5 * time.Second,
				StreamWriteTimeout: 5 * time.Second,
			},
			"b_llm": {
				Name:               "B LLM",
				URL:                srvB.URL,
				Group:              "host_b",
				HeaderTimeout:      5 * time.Second,
				StreamWriteTimeout: 5 * time.Second,
			},
		},
		Upstream: config.UpstreamConfig{MaxBodyBytes: 1 << 20},
		Policy: config.PolicyConfig{
			DefaultMemberAccess: config.MemberAccessAllow,
			DrainRetryTimeout:   time.Second,
			AutoReserveCooldown: 10 * time.Minute,
		},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin},
			"bob":   {Name: "Bob", Role: config.RoleMember},
		},
		Clients: map[string]config.ClientConfig{
			"alice_cli": {User: "alice", Key: "key-a", AutoReserve: true},
			"bob_cli":   {User: "bob", Key: "key-b"},
		},
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	ps, err := New(cfg, eng, nil, nil, logger)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}

	if _, err = ps.RefreshModels(context.Background()); err != nil {
		t.Fatalf("RefreshModels: %v", err)
	}
	if !strings.Contains(logBuf.String(), "diverging metadata") {
		t.Fatalf("expected diverging metadata warning, got logs: %s", logBuf.String())
	}

	// Alice holds host_a through Auto-Reserve: Bob must get 503 (no contention spillover to host_b).
	dec, lease := eng.Admit("alice", "alice_cli", "dup-llm", func() {})
	if !dec.Allowed {
		t.Fatalf("Admit alice: %+v", dec)
	}
	lease.Release()
	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"dup-llm","messages":[]}`),
	)
	req.Header.Set("Authorization", "Bearer key-b")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ps.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 without contention spillover, got %d body=%s", rec.Code, rec.Body.String())
	}
	if hitsB.Load() != 0 {
		t.Fatalf("expected zero spillover hits on srvB, got %d", hitsB.Load())
	}

	// Failover: when srvA becomes unhealthy on discovery, routing moves to srvB.
	failA.Store(true)
	if _, err = ps.RefreshModels(context.Background()); err != nil {
		t.Fatalf("RefreshModels failover: %v", err)
	}
	req = httptest.NewRequestWithContext(t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"dup-llm","messages":[]}`),
	)
	req.Header.Set("Authorization", "Bearer key-b")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	ps.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || hitsB.Load() != 1 {
		t.Fatalf(
			"expected failover to srvB (200, hitsB=1), got code=%d hitsB=%d body=%s",
			rec.Code,
			hitsB.Load(),
			rec.Body.String(),
		)
	}
}

func TestPromotePinnedCandidate(t *testing.T) {
	cands := []modelCandidate{
		{target: &upstreamTarget{id: "a"}},
		{target: &upstreamTarget{id: "b"}},
		{target: &upstreamTarget{id: "c"}},
	}
	promotePinnedCandidate(cands, "c")
	if cands[0].target.id != "c" || cands[1].target.id != "a" || cands[2].target.id != "b" {
		t.Fatalf("unexpected order after pin: %s,%s,%s", cands[0].target.id, cands[1].target.id, cands[2].target.id)
	}
}

func FuzzPromotePinnedCandidate(f *testing.F) {
	f.Add("b", uint8(3))
	f.Add("missing", uint8(2))
	f.Add("", uint8(0))
	f.Fuzz(func(t *testing.T, pin string, n uint8) {
		count := int(n % 6)
		cands := make([]modelCandidate, 0, count)
		for i := range count {
			cands = append(cands, modelCandidate{target: &upstreamTarget{id: string(rune('a' + i))}})
		}
		promotePinnedCandidate(cands, pin)
		if len(cands) != count {
			t.Fatalf("candidate count changed: %d vs %d", len(cands), count)
		}
	})
}
