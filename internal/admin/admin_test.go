package admin_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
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
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	h := srv.Handler()

	// Page renders.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Alice")
	require.Contains(t, rec.Body.String(), "How access works")
	require.Contains(t, rec.Body.String(), "Admin only")
	require.Contains(t, rec.Body.String(), "Members")
	require.NotContains(t, rec.Body.String(), "New models default")

	// Reserve for Alice through the Control API.
	rec = doAPI(t, h, http.MethodPut, "/api/v1/reservation", `{"user":"alice","duration":"2h"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.Equal(t, policy.ReservationManual, eng.Snapshot().ReservationState)

	// A cross-origin change is rejected by http.NewCrossOriginProtection, with the API's JSON error shape.
	evilReq := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/reservation", nil)
	evilReq.Header.Set("Origin", "https://evil.example")
	evilReq.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, evilReq)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.JSONEq(t,
		`{"error":{"code":"forbidden","message":"cross-origin request rejected","type":"invalid_request_error"}}`,
		rec.Body.String())
	require.Equal(t, policy.ReservationManual, eng.Snapshot().ReservationState)

	// The old form routes are gone.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/reserve", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Prometheus metrics endpoint works.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "kapi_reservation_state 2")
}

func TestAdminMaintenanceModelLinksAndUpstreamChip(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"org/model-a", "custom-model", "local-slug"})

	reg := prometheus.NewRegistry()
	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"org/model-a"}},
		reg,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{
		UpstreamName:     "mac-studio",
		UpstreamType:     "omlx",
		UpstreamURL:      "http://127.0.0.1:8000",
		ModelURLTemplate: "https://huggingface.co/models?search={{.ID}}",
		Models:           map[string]config.ModelConfig{"custom-model": {URL: "https://example.com/custom"}},
	})
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	html := rec.Body.String()
	require.Contains(t, html, "oMLX &middot; mac-studio")
	require.Contains(t, html, `href="https://huggingface.co/org/model-a"`)
	require.Contains(t, html, `href="https://example.com/custom"`)
	require.Contains(t, html, `href="https://huggingface.co/models?search=local-slug"`)

	// Toggle maintenance on and off. The status section and its header button follow.
	rec = doAPI(t, h, http.MethodPut, "/api/v1/maintenance", `{"reason":"swapping models"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.True(t, eng.Snapshot().Maintenance)

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Contains(t, rec.Body.String(), "MAINTENANCE")
	require.Contains(t, rec.Body.String(), "swapping models")
	require.Contains(t, rec.Body.String(), `data-api-method="DELETE" data-api-url="/api/v1/maintenance"`)

	rec = doAPI(t, h, http.MethodDelete, "/api/v1/maintenance", "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.False(t, eng.Snapshot().Maintenance)
}

func TestAdminFaviconAssets(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	reg := prometheus.NewRegistry()
	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"m1"}},
		reg,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	html := rec.Body.String()
	require.Contains(t, html, `rel="icon" type="image/png" sizes="32x32" href="/static/favicon-32.png"`)
	require.Contains(t, html, `rel="icon" type="image/png" sizes="256x256" href="/static/logo.png"`)
	require.Contains(t, html, `rel="apple-touch-icon" href="/static/apple-touch-icon.png"`)
	require.Contains(t, html, `<img src="/static/logo.png"`)

	for _, path := range []string{
		"/static/logo.png",
		"/static/favicon-32.png",
		"/static/apple-touch-icon.png",
		"/apple-touch-icon.png",
		"/favicon.ico",
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, rec.Code, "path %s", path)
		require.NotEmpty(t, rec.Body.Bytes(), "path %s", path)
	}
}

func TestAdminReviewRegressions(t *testing.T) {
	now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-a", AutoReserve: true},
		"bob_cli":   {User: "bob", Key: "sk-b"},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"m1"}},
		nil,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	h := srv.Handler()

	// 1. GET / has exactly one #hdr-maint and #hdr-upstream, scoped loading CSS, and idiomorph served.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	pageBody := rec.Body.String()
	require.Equal(t, 1, strings.Count(pageBody, `id="hdr-maint"`))
	require.Equal(t, 1, strings.Count(pageBody, `id="hdr-upstream"`))
	require.Contains(t, pageBody, `[aria-busy="true"]`)
	require.NotContains(t, pageBody, "<form hx-post")

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/static/idiomorph-ext.min.js", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotEmpty(t, rec.Body.Bytes())

	// 2. GET /status returns ETag, morph OOB header updates, and 204 No Content when If-None-Match matches.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	etag := rec.Header().Get("ETag")
	require.NotEmpty(t, etag)
	require.Contains(t, rec.Body.String(), `id="hdr-maint" hx-swap-oob="morph"`)
	require.Contains(t, rec.Body.String(), `id="hdr-upstream" hx-swap-oob="morph"`)

	reqStatus := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil)
	reqStatus.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqStatus)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Empty(t, rec.Body.Bytes())

	// 3. Extending a timed reservation changes ETag and must NOT highlight the indefinite button.
	require.NoError(t, eng.SetReservation("alice", 2*time.Hour))
	reqStatus = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil)
	reqStatus.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqStatus)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotEqual(t, etag, rec.Header().Get("ETag"))

	// The UI sends the start time it rendered, so an extension never applies to a newer reservation.
	startAt := eng.Snapshot().ReservationStartAt.Format(time.RFC3339Nano)
	require.Contains(t, rec.Body.String(), `&#34;start_at&#34;:&#34;`+startAt+`&#34;`)

	rec = doAPI(t, h, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"30m","start_at":"`+startAt+`"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Contains(t, rec.Body.String(), `data-api-body="{&#34;user&#34;:&#34;alice&#34;}" aria-pressed="false"`,
		"an extended timed reservation must not highlight the indefinite button")

	// A stale start_at is rejected without changing the active reservation.
	stale := eng.Snapshot().ReservationStartAt.Add(-time.Second).Format(time.RFC3339)
	rec = doAPI(t, h, http.MethodPatch, "/api/v1/reservation", `{"reason":"wrong","start_at":"`+stale+`"}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Empty(t, eng.Snapshot().ReservationReason)

	// 4. During maintenance, aborting cancels even the reservation holder's active request.
	aborted := false
	dec, lease := eng.Admit("alice", "alice_cli", "m1", func() { aborted = true })
	require.True(t, dec.Allowed)
	defer lease.Release()
	require.NoError(t, eng.SetMaintenance(true, "draining"))

	rec = doAPI(t, h, http.MethodDelete, "/api/v1/requests", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"aborted":1}`, rec.Body.String())
	require.True(t, aborted, "maintenance abort must cancel even the reservation holder's active stream")
}

func TestAdminCollapsibleSectionsSearchAndPagination(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{
		"u1": {Name: "User 1", Role: config.RoleAdmin},
		"u2": {Name: "User 2", Role: config.RoleMember},
		"u3": {Name: "User 3", Role: config.RoleMember},
		"u4": {Name: "User 4", Role: config.RoleMember},
		"u5": {Name: "User 5", Role: config.RoleMember},
		"u6": {Name: "User 6", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"c1": {User: "u1", Key: "sk-1"},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	actStore := activity.NewStore(50, func() time.Time { return now })
	for i := range 25 {
		actStore.Record(activity.Record{
			At:       now.Add(time.Duration(i) * time.Second),
			UserID:   "u1",
			UserName: "User 1",
			ClientID: "c1",
			Model:    "m1",
			Status:   http.StatusOK,
		})
	}

	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"m1"}},
		nil,
		actStore,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	h := srv.Handler()

	// Default page shows 20 of 25 rows with Show more button, collapsible sections, and user filter (>= 6 users).
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `data-section="users"`)
	require.Contains(t, body, `data-section="models"`)
	require.Contains(t, body, `data-section="activity"`)
	require.Contains(t, body, `data-filter-list="users"`)
	require.NotContains(t, body, `data-filter-list="models"`)
	require.Contains(t, body, "Show more (showing 20 of 25)")

	// Requesting activity_limit=40 shows all 25 rows with no Show more button.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status?activity_limit=40", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), "Show more")

	// Invalid activity_limit falls back to default 20.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status?activity_limit=-5", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Show more (showing 20 of 25)")

	// The status section carries the page size, so the refresh after a change keeps it.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status?activity_limit=40", nil))
	require.Contains(t, rec.Body.String(), `id="activity-limit" name="activity_limit" value="40"`)
}

func TestAdminModelScoreBadgesAndTags(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"c1": {User: "alice", Key: "sk-1"}}

	s88, s90, s68 := 88, 90, 68
	cfg.Models = map[string]config.ModelConfig{
		"m-top": {
			Tags:   []string{"reasoning"},
			Scores: config.ModelScores{Overall: &s88, Coding: &s90, Source: "LiveBench"},
		},
		"m-fast": {
			Tags:   []string{"fast"},
			Scores: config.ModelScores{Overall: &s68},
		},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m-top", "m-fast", "m-unscored"})

	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"m-top", "m-fast", "m-unscored"}},
		nil,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{Models: cfg.Models})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `class="score-pill ok"`)
	require.Contains(t, body, `Score 88`)
	require.Contains(t, body, `Code 90`)
	require.Contains(t, body, `class="score-pill info"`)
	require.Contains(t, body, `Score 68`)
	require.Contains(t, body, `Rank #1 of 2 scored models`)
	require.Contains(t, body, `Source: LiveBench`)
	require.Contains(t, body, `<span class="tag-pill">reasoning</span>`)
}

func FuzzAdminHTTP(f *testing.F) {
	f.Add(http.MethodGet, "/", "")
	f.Add(http.MethodGet, "/status", "")
	f.Add(http.MethodGet, "/status?activity=denied", "")
	f.Add(http.MethodGet, "/api/v1/status?denied=true&limit=5", "")
	f.Add(http.MethodGet, "/api/v1/openapi.yaml", "")
	f.Add(http.MethodPut, "/api/v1/reservation", `{"user":"alice","duration":"2h","reason":"benchmarking"}`)
	f.Add(http.MethodPatch, "/api/v1/reservation", `{"extend_by":"30m"}`)
	f.Add(http.MethodPatch, "/api/v1/reservation", `{"reason":"updated","start_at":"2026-12-14T16:00:00Z"}`)
	f.Add(http.MethodDelete, "/api/v1/reservation?user=alice", "")
	f.Add(http.MethodPut, "/api/v1/maintenance", `{"reason":"restarting"}`)
	f.Add(http.MethodDelete, "/api/v1/maintenance", "")
	f.Add(http.MethodPut, "/api/v1/users/bob/pause", `{"duration":"2h"}`)
	f.Add(http.MethodDelete, "/api/v1/users/bob/pause", "")
	f.Add(http.MethodPut, "/api/v1/users/alice/auto-reserve", `{"enabled":true,"cooldown":"30m"}`)
	f.Add(http.MethodPatch, "/api/v1/models", `{"model":"m1","member_enabled":true}`)
	f.Add(http.MethodPatch, "/api/v1/models", `{"all":true,"member_enabled":false}`)
	f.Add(http.MethodDelete, "/api/v1/models?model=stale", "")
	f.Add(http.MethodPost, "/api/v1/models/refresh", "")
	f.Add(http.MethodDelete, "/api/v1/requests/1", "")
	f.Add(http.MethodDelete, "/api/v1/requests", "")

	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-a", AutoReserve: true},
		"bob_cli":   {User: "bob", Key: "sk-b"},
	}

	eng, _ := policy.New(cfg, "", time.Now)
	eng.UpdateDiscoveredModels([]string{"m1"})
	reg := prometheus.NewRegistry()
	_ = metrics.New(eng, reg)
	srv, _ := admin.New(eng, &fakeRefresher{eng: eng, models: []string{"m1"}}, reg, nil, slog.New(slog.DiscardHandler))
	h := srv.Handler()

	f.Fuzz(func(t *testing.T, method, path, body string) {
		if method == "" || !strings.HasPrefix(path, "/") {
			return
		}

		req, err := http.NewRequestWithContext(
			context.Background(),
			method,
			"http://example.com"+path,
			strings.NewReader(body),
		)
		if err != nil {
			return
		}

		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		// The engine is in memory and the refresher never fails, so a 500 is a recovered panic or a missed error.
		if rec.Code == http.StatusInternalServerError {
			t.Fatalf("%s %s: %s", method, path, rec.Body.String())
		}
	})
}

func TestAdminConcurrencySlotsBadge(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = 2
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"m1"}},
		nil,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "0 / 2 SLOTS")

	dec1, l1 := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec1.Allowed)
	defer l1.Release()

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "1 / 2 SLOTS")
	require.Contains(t, rec.Body.String(), "Live Requests (1)")

	dec2, l2 := eng.Admit("alice", "alice_cli", "m1", nil)
	require.True(t, dec2.Allowed)
	defer l2.Release()

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "badge warn")
	require.Contains(t, rec.Body.String(), "2 / 2 SLOTS")
}

func TestAdminCardSupersetPauseAndPerUserAutoReserve(t *testing.T) {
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
	eng.UpdateDiscoveredModels([]string{"m1"})

	srv, err := admin.New(
		eng,
		&fakeRefresher{eng: eng, models: []string{"m1"}},
		nil,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	h := srv.Handler()

	// Both admin and member cards render Reserve, Auto-Reserve, and Pause controls.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	html := rec.Body.String()
	for _, id := range []string{"alice", "bob"} {
		require.Contains(t, html, `data-api-url="/api/v1/users/`+id+`/pause"`)
		require.Contains(t, html, `data-api-url="/api/v1/users/`+id+`/auto-reserve"`)
	}

	// Pausing admin alice succeeds.
	rec = doAPI(t, h, http.MethodPut, "/api/v1/users/alice/pause", `{"duration":"2h"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	// Enabling Auto-Reserve on bob (who has no client.auto_reserve: true) succeeds.
	rec = doAPI(t, h, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":true,"cooldown":"10m"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil))
	require.Contains(t, rec.Body.String(), `data-flash="Paused for 2h" aria-pressed="true"`)
	require.Contains(t, rec.Body.String(), `data-flash="Auto-Reserve set to 10m" aria-pressed="true"`)
}

func doAPI(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}
