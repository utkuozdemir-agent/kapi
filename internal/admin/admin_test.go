package admin_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
)

type fakeRefresher struct {
	eng    *policy.Engine
	models []string
}

func (f *fakeRefresher) RefreshModels(_ context.Context) ([]string, error) {
	f.eng.UpdateDiscoveredModels(f.models)

	return f.models, nil
}

func TestAdminUIAndMetricsEndpoints(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k1", AutoReserve: true},
		"bob_cli":   {User: "bob", Key: "k2"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	reg := prometheus.NewRegistry()
	_ = metrics.New(eng, reg)

	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"m1"}},
		reg,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	h := srv.Handler()

	// Page renders.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Alice")

	// Reserve for Alice.
	form := url.Values{"user": {"alice"}, "duration": {"2h"}}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/reserve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, policy.ReservationManual, eng.Snapshot().ReservationState)

	// Cross-origin POST is rejected by http.NewCrossOriginProtection.
	evilReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/reservation/cancel", nil)
	evilReq.Header.Set("Origin", "https://evil.example")
	evilReq.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, evilReq)
	require.Equal(t, http.StatusForbidden, rec.Code)

	// Prometheus metrics endpoint works.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "kapi_reservation_state 2")
}
