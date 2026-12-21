package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/api"
	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

const (
	portalUpstreamKeyCanary = "canary-upstream-secret-key"
	portalUpstreamErrCanary = "canary-dial-tcp-10-0-0-99"
	portalAlicePauseCanary  = "canary-alice-pause-reason"
	portalAliceClientCanary = "alice_secret_cli"
	portalAdminOnlyModelID  = "admin-only-model"
	portalMemberModelID     = "member-model"
	portalTrustedHeaderName = "Tailscale-User-Login"
	portalBobIdentity       = "bob@example.com"
	portalAliceIdentity     = "alice@example.com"
	portalCarolIdentity     = "carol@example.com"
	portalInternalURLCanary = "http://127.0.0.1:8000"
)

type portalFixture struct {
	cfg       config.Config
	eng       *policy.Engine
	act       *activity.Store
	reg       *prometheus.Registry
	adminSrv  *admin.Server
	proxySrv  *proxy.Server
	adminH    http.Handler
	trustedH  http.Handler
	proxyH    http.Handler
	now       time.Time
	aliceEvID uint64
	bobEvID   uint64
}

func newPortalFixture(t *testing.T, maxSelfRes time.Duration) *portalFixture {
	t.Helper()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Upstream.Name = "studio"
	cfg.Upstream.Type = "omlx"
	cfg.Upstream.URL = portalInternalURLCanary
	cfg.Upstream.APIKey = portalUpstreamKeyCanary
	cfg.TrustedHeader = portalTrustedHeaderName
	cfg.Policy.DefaultMemberAccess = config.MemberAccessDeny
	cfg.Policy.MemberReservationMaxDuration = maxSelfRes
	cfg.UI.DashboardURL = "https://grafana.internal.example/d/kapi"
	cfg.UI.ProxyURL = "https://kapi.example/v1"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, SelfReserve: true},
		"bob":   {Name: "Bob", Role: config.RoleMember, SelfReserve: true},
		"carol": {Name: "Carol", Role: config.RoleMember, SelfReserve: true},
	}
	cfg.Clients = map[string]config.ClientConfig{
		portalAliceClientCanary: {User: "alice", Key: "sk-alice", Identity: portalAliceIdentity},
		"bob_cli":               {User: "bob", Key: "sk-bob", Identity: portalBobIdentity},
		"carol_cli":             {User: "carol", Key: "sk-carol", Identity: portalCarolIdentity},
	}

	eng, err := policy.New(cfg, t.TempDir()+"/state.yaml", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
		{ID: portalMemberModelID, Kind: "chat", Upstream: "default"},
		{ID: portalAdminOnlyModelID, Kind: "chat", Upstream: "default"},
	})
	require.NoError(t, eng.SetModelMemberEnabled(portalMemberModelID, true))
	require.NoError(t, eng.SetModelMemberEnabled(portalAdminOnlyModelID, false))
	eng.RecordUpstreamHealth(false, 0, portalUpstreamErrCanary)

	act := activity.NewStore(100, func() time.Time { return now })
	t.Cleanup(func() { _ = act.Close() })

	aliceEv := act.Record(activity.Record{
		At:           now.Add(-5 * time.Hour),
		Upstream:     "default",
		Listener:     activity.ListenerTrustedProxy,
		UserID:       "alice",
		UserName:     "Alice",
		ClientID:     portalAliceClientCanary,
		Model:        portalAdminOnlyModelID,
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       http.StatusOK,
		Duration:     2 * time.Second,
		InputTokens:  500,
		OutputTokens: 100,
	})
	bobEv := act.Record(activity.Record{
		At:           now.Add(-1 * time.Hour),
		Upstream:     "default",
		Listener:     activity.ListenerTrustedProxy,
		UserID:       "bob",
		UserName:     "Bob",
		ClientID:     "bob_cli",
		Model:        portalMemberModelID,
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       http.StatusOK,
		Duration:     time.Second,
		InputTokens:  200,
		OutputTokens: 50,
	})
	act.Record(activity.Record{
		At:       now.Add(-30 * time.Minute),
		Upstream: "default",
		Listener: activity.ListenerTrustedProxy,
		UserID:   "carol",
		UserName: "Carol",
		ClientID: "carol_cli",
		Model:    portalMemberModelID,
		Endpoint: "/v1/chat/completions",
		Kind:     activity.KindChat,
		Status:   http.StatusServiceUnavailable,
		Denied:   true,
		Reason:   "reservation",
	})
	act.Flush()

	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)
	logger := slog.New(slog.DiscardHandler)

	adminSrv, err := admin.New(eng, &fakeRefresher{}, reg, act, logger)
	require.NoError(t, err)
	adminSrv.SetMeta(admin.Meta{
		Version:      "test",
		UpstreamName: cfg.Upstream.Name,
		UpstreamType: cfg.Upstream.Type,
		UpstreamURL:  cfg.Upstream.URL,
		DashboardURL: cfg.UI.DashboardURL,
		ProxyURL:     cfg.UI.ProxyURL,
		Models:       cfg.Models,
		Config:       &cfg,
	})
	adminSrv.SetUIFS(fstest.MapFS{
		"index.html": {
			Data: []byte("<!doctype html><html><head><title>kapi</title></head><body>ok</body></html>"),
		},
		"assets/app-1234.js": {Data: []byte("console.log('ok')")},
		"dist/.keep":         {Data: []byte("")},
	})

	proxySrv, err := proxy.New(cfg, eng, col, act, logger)
	require.NoError(t, err)
	proxySrv.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		adminSrv.ServePortal(w, r, admin.PortalCaller{
			UserID:   id.UserID,
			UserName: id.UserName,
			ClientID: id.ClientID,
			Role:     id.Role,
		})
	})

	return &portalFixture{
		cfg:       cfg,
		eng:       eng,
		act:       act,
		reg:       reg,
		adminSrv:  adminSrv,
		proxySrv:  proxySrv,
		adminH:    adminSrv.Handler(),
		trustedH:  proxySrv.TrustedHeaderHandler(),
		proxyH:    proxySrv.Handler(),
		now:       now,
		aliceEvID: aliceEv.ID,
		bobEvID:   bobEv.ID,
	}
}

func doReq(
	h http.Handler, method, target, identity, body string, extraHeaders map[string]string,
) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, target, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if identity != "" {
		req.Header.Set(portalTrustedHeaderName, identity)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func TestPortalStructuralIsolation(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)

	// Admin routes and /metrics must return 404 on trusted listener even for an admin caller.
	adminOnlyPaths := []string{
		"/api/v1/status",
		"/api/v1/config",
		"/api/v1/users",
		"/api/v1/models",
		"/api/v1/reservation",
		"/api/v1/maintenance",
		"/api/v1/requests",
		"/api/v1/activity",
		"/api/v1/usage",
		"/metrics",
		"/users",
		"/models",
		"/settings",
	}
	for _, p := range adminOnlyPaths {
		rec := doReq(f.trustedH, http.MethodGet, p, portalAliceIdentity, "", nil)
		require.Equal(t, http.StatusNotFound, rec.Code, "path %s must not be exposed on trusted listener", p)
	}

	// Portal API routes must return 404 on the admin listener.
	for _, p := range []string{"/api/v1/me/status", "/api/v1/me/activity", "/api/v1/me/usage", "/api/v1/me/reservation"} {
		rec := doReq(f.adminH, http.MethodGet, p, portalBobIdentity, "", nil)
		require.Equal(t, http.StatusNotFound, rec.Code, "path %s must not be exposed on admin listener", p)
	}

	// API-key proxy listener must never serve portal or admin routes even with valid key and identity header.
	proxyHeaders := map[string]string{"Authorization": "Bearer sk-bob"}
	for _, p := range []string{"/", "/connect", "/api/v1/me/status", "/api/v1/shared/usage", "/metrics"} {
		rec := doReq(f.proxyH, http.MethodGet, p, portalBobIdentity, "", proxyHeaders)
		require.Equal(t, http.StatusNotFound, rec.Code, "path %s must not be exposed on API-key proxy listener", p)
	}

	// Portal SPA injects kapi-scope meta tag and X-Frame-Options: DENY on trusted listener, not admin listener.
	for _, p := range []string{"/", "/connect"} {
		portalHTML := doReq(f.trustedH, http.MethodGet, p, portalBobIdentity, "", nil)
		require.Equal(t, http.StatusOK, portalHTML.Code, "path %s", p)
		require.Equal(t, "no-store", portalHTML.Header().Get("Cache-Control"), "path %s", p)
		require.Equal(t, "DENY", portalHTML.Header().Get("X-Frame-Options"), "path %s", p)
		require.Contains(t, portalHTML.Body.String(), `<meta name="kapi-scope" content="portal">`, "path %s", p)
	}

	// /api/v1/users/{user}/budgets/reset must never be exposed on the trusted listener.
	resetRec := doReq(f.trustedH, http.MethodPost, "/api/v1/users/bob/budgets/reset", portalAliceIdentity, "", nil)
	require.Equal(t, http.StatusNotFound, resetRec.Code)

	// Admin reset returns 204 for known user and 404 for unknown user.
	adminReset := doReq(f.adminH, http.MethodPost, "/api/v1/users/bob/budgets/reset", "", "", nil)
	require.Equal(t, http.StatusNoContent, adminReset.Code)
	missingReset := doReq(f.adminH, http.MethodPost, "/api/v1/users/missing/budgets/reset", "", "", nil)
	require.Equal(t, http.StatusNotFound, missingReset.Code)

	// /openai/* without /v1/ must reach inference instead of the portal mux.
	openaiModels := doReq(f.trustedH, http.MethodGet, "/openai/models", portalBobIdentity, "", nil)
	require.NotEqual(t, http.StatusNotFound, openaiModels.Code)
	require.Equal(t, http.StatusBadGateway, openaiModels.Code)
	require.NotContains(t, openaiModels.Body.String(), portalInternalURLCanary)

	openaiChat := doReq(
		f.trustedH,
		http.MethodPost,
		"/openai/chat/completions",
		portalBobIdentity,
		`{"model":"member-model"}`,
		nil,
	)
	require.NotEqual(t, http.StatusNotFound, openaiChat.Code)

	for _, p := range []string{"/", "/connect"} {
		adminHTML := doReq(f.adminH, http.MethodGet, p, "", "", nil)
		require.Equal(t, http.StatusOK, adminHTML.Code, "path %s", p)
		require.NotContains(t, adminHTML.Body.String(), `kapi-scope`, "path %s", p)
	}
}

func TestPortalAuthAndCSRF(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)

	// Missing identity header.
	rec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", "", "", nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	// Unrecognized identity on HTML paths.
	for _, p := range []string{"/", "/connect"} {
		htmlRec := doReq(f.trustedH, http.MethodGet, p, "stranger@example.com", "", nil)
		require.Equal(t, http.StatusUnauthorized, htmlRec.Code, "path %s", p)
		require.Equal(t, "no-store", htmlRec.Header().Get("Cache-Control"), "path %s", p)
	}

	// Multiple identity headers.
	multiReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/me/status", nil)
	multiReq.Header.Add(portalTrustedHeaderName, portalBobIdentity)
	multiReq.Header.Add(portalTrustedHeaderName, portalAliceIdentity)
	multiRec := httptest.NewRecorder()
	f.trustedH.ServeHTTP(multiRec, multiReq)
	require.Equal(t, http.StatusUnauthorized, multiRec.Code)

	// Cross-origin state-changing portal requests rejected with 403 JSON.
	csrfHeaders := map[string]string{"Sec-Fetch-Site": "cross-site"}
	putRec := doReq(
		f.trustedH,
		http.MethodPut,
		"/api/v1/me/reservation",
		portalBobIdentity,
		`{"duration":"30m"}`,
		csrfHeaders,
	)
	require.Equal(t, http.StatusForbidden, putRec.Code)
	require.Equal(t, "application/json", putRec.Header().Get("Content-Type"))

	delRec := doReq(f.trustedH, http.MethodDelete, "/api/v1/me/reservation", portalBobIdentity, "", csrfHeaders)
	require.Equal(t, http.StatusForbidden, delRec.Code)

	// Auth rejection metrics incremented.
	mfs, err := f.reg.Gather()
	require.NoError(t, err)
	var rejected float64
	for _, mf := range mfs {
		if mf.GetName() == "kapi_auth_rejected_total" {
			for _, m := range mf.GetMetric() {
				rejected += m.GetCounter().GetValue()
			}
		}
	}
	require.GreaterOrEqual(t, rejected, 3.0)
}

func TestPortalIsolationAndZeroLeaks(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)
	// Attach runtime telemetry including an admin-only loaded model and aggregate memory.
	// Neither aggregate memory nor the hidden model should leak in Bob's /me/status response.
	portalUsed := int64(81 << 30)
	portalLimit := int64(112 << 30)
	f.eng.RecordUpstreamRuntime("default", policy.UpstreamRuntime{
		MemoryUsedBytes:  &portalUsed,
		MemoryLimitBytes: &portalLimit,
		Models: map[string]policy.ModelRuntime{
			portalMemberModelID:    {State: policy.ModelStateLoaded},
			portalAdminOnlyModelID: {State: policy.ModelStateLoaded},
		},
	})
	// Put an active request in flight for Alice before pausing her so Bob sees her name in active_users
	// without seeing her request details or her pause reason canary.
	dec, lease := f.eng.Admit("alice", portalAliceClientCanary, portalAdminOnlyModelID, func() {})
	require.True(t, dec.Allowed)
	t.Cleanup(lease.Release)
	require.NoError(t, f.eng.SetUserPauseWithReason("alice", time.Hour, "1h", portalAlicePauseCanary))

	// Check /me/status for Bob.
	stRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, stRec.Code)
	require.Equal(t, "no-store", stRec.Header().Get("Cache-Control"))
	body := stRec.Body.String()
	for _, canary := range []string{
		portalUpstreamKeyCanary,
		portalInternalURLCanary,
		portalUpstreamErrCanary,
		portalAlicePauseCanary,
		portalAliceClientCanary,
		f.cfg.UI.DashboardURL,
		f.cfg.UI.ProxyURL,
	} {
		require.NotContains(t, body, canary, "leaked canary %q in /me/status", canary)
	}

	var st portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(stRec.Body.Bytes(), &st))
	require.Equal(t, "bob", st.Me.Id)
	require.Empty(t, st.Requests)
	require.Equal(t, []string{"User #1"}, st.ActiveUsers)
	require.Len(t, st.Models, 2)
	byID := make(map[string]portalapi.MemberModel, len(st.Models))
	for _, m := range st.Models {
		byID[m.Id] = m
	}
	memberModel, ok := byID[portalMemberModelID]
	require.True(t, ok)
	require.True(t, memberModel.Enabled)
	require.Nil(t, memberModel.AdminOnly)
	require.NotNil(t, memberModel.Runtime)
	require.Equal(t, portalapi.Loaded, memberModel.Runtime.State)
	adminOnlyModel, ok := byID[portalAdminOnlyModelID]
	require.True(t, ok)
	require.False(t, adminOnlyModel.Enabled)
	require.Nil(t, adminOnlyModel.AdminOnly)
	require.Nil(t, adminOnlyModel.Runtime)
	require.NotContains(t, body, "memory_used_bytes")
	require.NotContains(t, body, "memory_limit_bytes")
	require.NotContains(t, body, "memory_bytes")
	require.NotNil(t, st.Upstream.ModelCount)
	require.Equal(t, 1, *st.Upstream.ModelCount)
	require.NotNil(t, st.SelfReservation.MaxDurationSeconds)
	require.Equal(t, 7200, *st.SelfReservation.MaxDurationSeconds)
	require.NotNil(t, st.SelfReservation.MaxDuration)
	require.Equal(t, "2h", *st.SelfReservation.MaxDuration)

	// Admin caller sees both models enabled, with admin_only set only on the model turned off for members.
	adminStRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalAliceIdentity, "", nil)
	require.Equal(t, http.StatusOK, adminStRec.Code)
	var adminSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(adminStRec.Body.Bytes(), &adminSt))
	require.Len(t, adminSt.Models, 2)
	adminByID := make(map[string]portalapi.MemberModel, len(adminSt.Models))
	for _, m := range adminSt.Models {
		adminByID[m.Id] = m
	}
	require.True(t, adminByID[portalMemberModelID].Enabled)
	require.Nil(t, adminByID[portalMemberModelID].AdminOnly)
	require.True(t, adminByID[portalAdminOnlyModelID].Enabled)
	require.NotNil(t, adminByID[portalAdminOnlyModelID].AdminOnly)
	require.True(t, *adminByID[portalAdminOnlyModelID].AdminOnly)

	// /me/activity is strictly scoped to Bob.
	actRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/activity", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, actRec.Code)
	var page portalapi.ActivityPage
	require.NoError(t, json.Unmarshal(actRec.Body.Bytes(), &page))
	require.Equal(t, 1, page.Total)
	require.Equal(t, 0, page.Denied)
	require.Equal(t, 0, page.Capacity)
	require.Len(t, page.Events, 1)
	require.Equal(t, "bob", page.Events[0].User)
	require.NotNil(t, page.OldestAt)
	require.Equal(t, f.now.Add(-time.Hour), *page.OldestAt)

	// Bob cannot read Alice's event by ID.
	otherEv := doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/me/activity/"+strconv.FormatUint(f.aliceEvID, 10),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusNotFound, otherEv.Code)

	// Bob can read his own event by ID.
	ownEv := doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/me/activity/"+strconv.FormatUint(f.bobEvID, 10),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusOK, ownEv.Code)

	// Unknown ?user= parameter rejected with 400 on every portal endpoint.
	for _, p := range []string{
		"/api/v1/me/activity?user=alice",
		"/api/v1/me/usage?user=alice",
		"/api/v1/shared/usage?user=alice",
	} {
		rec := doReq(f.trustedH, http.MethodGet, p, portalBobIdentity, "", nil)
		require.Equal(t, http.StatusBadRequest, rec.Code, "expected 400 for %s", p)
	}

	// /shared/usage populates self strictly for Bob and omits denied-only Carol.
	sharedRec := doReq(f.trustedH, http.MethodGet, "/api/v1/shared/usage?range=7d", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, sharedRec.Code)
	require.NotContains(t, sharedRec.Body.String(), "carol")
	require.NotContains(t, sharedRec.Body.String(), portalAliceClientCanary)
	require.NotContains(t, sharedRec.Body.String(), portalAlicePauseCanary)

	var shared portalapi.SharedUsageReport
	require.NoError(t, json.Unmarshal(sharedRec.Body.Bytes(), &shared))
	require.Equal(t, "no-store", sharedRec.Header().Get("Cache-Control"))
	require.NotNil(t, shared.Self)
	require.Equal(t, "bob", shared.Self.User)
	// Server aggregates must match visible models only (no subtraction leak of admin-only model).
	require.Equal(t, int64(1), shared.Server.Requests)
	require.Equal(t, int64(250), shared.Server.TotalTokens)
	require.Equal(t, 1, shared.Server.ActiveModels)
	require.Len(t, shared.Models, 1)
	require.Equal(t, portalMemberModelID, shared.Models[0].Model)
	require.Len(t, shared.Leaderboard, 1)
	require.Equal(t, "bob", shared.Leaderboard[0].User)
}

func TestPortalSelfReservationHTTP(t *testing.T) {
	t.Parallel()

	// Disabled when cap is 0.
	disabled := newPortalFixture(t, 0)
	rec := doReq(
		disabled.trustedH,
		http.MethodPut,
		"/api/v1/me/reservation",
		portalBobIdentity,
		`{"duration":"30m"}`,
		nil,
	)
	require.Equal(t, http.StatusForbidden, rec.Code)

	f := newPortalFixture(t, 2*time.Hour)

	// Over cap -> 400.
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalBobIdentity, `{"duration":"3h"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Maintenance -> 409.
	require.NoError(t, f.eng.SetMaintenance(true, "maint"))
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalBobIdentity, `{"duration":"30m"}`, nil)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.NoError(t, f.eng.SetMaintenance(false, ""))

	// Paused caller -> 403.
	require.NoError(t, f.eng.SetUserPause("bob", time.Hour, "1h"))
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalBobIdentity, `{"duration":"30m"}`, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.NoError(t, f.eng.SetUserPause("bob", 0, "off"))

	// Valid self-reservation -> 204.
	rec = doReq(
		f.trustedH,
		http.MethodPut,
		"/api/v1/me/reservation",
		portalBobIdentity,
		`{"duration":"1h","reason":"eval"}`,
		nil,
	)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	snap := f.eng.Snapshot()
	require.Equal(t, policy.ReservationManual, snap.ReservationState)
	require.Equal(t, "bob", snap.ReservationHolderID)
	require.True(t, snap.ReservationSelfReserved)

	// Carol cannot reserve or cancel while Bob holds it.
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalCarolIdentity, `{"duration":"30m"}`, nil)
	require.Equal(t, http.StatusConflict, rec.Code)
	rec = doReq(f.trustedH, http.MethodDelete, "/api/v1/me/reservation", portalCarolIdentity, "", nil)
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Bob can cancel his own self-reservation -> 204.
	rec = doReq(f.trustedH, http.MethodDelete, "/api/v1/me/reservation", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusNoContent, rec.Code)

	// Bob cannot cancel an admin-placed manual reservation assigned to him.
	require.NoError(t, f.eng.SetReservation("bob", time.Hour))
	rec = doReq(f.trustedH, http.MethodDelete, "/api/v1/me/reservation", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.NoError(t, f.eng.CancelReservation())

	// Admin pause cancels an active self-reservation.
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalBobIdentity, `{"duration":"1h"}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.NoError(t, f.eng.SetUserPause("bob", time.Hour, "1h"))
	require.Equal(t, policy.ReservationOpen, f.eng.Snapshot().ReservationState)
	require.NoError(t, f.eng.SetUserPause("bob", 0, "off"))

	// Per-user self-reserve toggle denies Bob even while global cap is enabled.
	rec = doReq(f.adminH, http.MethodPut, "/api/v1/users/nobody/self-reserve", "", `{"enabled":false}`, nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
	rec = doReq(f.adminH, http.MethodPut, "/api/v1/users/bob/self-reserve", "", `{"enabled":false}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalBobIdentity, `{"duration":"30m"}`, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	rec = doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var bobStatus portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bobStatus))
	require.False(t, bobStatus.SelfReservation.Enabled)
	require.False(t, bobStatus.SelfReservation.CanReserve)

	// Admin global policy endpoint rejects sub-second caps and disables all users when set to 0s/off.
	rec = doReq(f.adminH, http.MethodPut, "/api/v1/policy/self-reservation", "", `{"max_duration":"500ms"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = doReq(f.adminH, http.MethodPut, "/api/v1/policy/self-reservation", "", `{"max_duration":"0s"}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalCarolIdentity, `{"duration":"30m"}`, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)

	// Re-enabling globally with a custom cap allows Carol again and exposes fields in admin status.
	rec = doReq(f.adminH, http.MethodPut, "/api/v1/policy/self-reservation", "", `{"max_duration":"45m"}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalCarolIdentity, `{"duration":"1h"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = doReq(f.trustedH, http.MethodPut, "/api/v1/me/reservation", portalCarolIdentity, `{"duration":"30m"}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)

	rec = doReq(f.adminH, http.MethodGet, "/api/v1/status", "", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var adminSt api.Status
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &adminSt))
	require.NotNil(t, adminSt.MemberReservationMaxDuration)
	require.Equal(t, "45m", *adminSt.MemberReservationMaxDuration)
	require.NotNil(t, adminSt.Reservation)
	require.NotNil(t, adminSt.Reservation.SelfReserved)
	require.True(t, *adminSt.Reservation.SelfReserved)
	for _, u := range adminSt.Users {
		if u.Id == "bob" {
			require.False(t, u.SelfReserve)
		}
		if u.Id == "carol" {
			require.True(t, u.SelfReserve)
		}
	}

	rec = doReq(f.adminH, http.MethodPut, "/api/v1/policy/self-reservation", "", `{"max_duration":"off"}`, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
	rec = doReq(f.trustedH, http.MethodDelete, "/api/v1/me/reservation", portalCarolIdentity, "", nil)
	require.Equal(t, http.StatusNoContent, rec.Code)

	// Admin shared usage preview for Bob filters out admin-only models.
	rec = doReq(f.adminH, http.MethodGet, "/api/v1/shared/usage?range=24h&user=bob", "", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), portalAdminOnlyModelID)
}

func TestPortalCancelMyRequestAndLiveStreamProgress(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)

	aliceCanceled := false
	bobCanceled := false
	decA, leaseA := f.eng.Admit("alice", portalAliceClientCanary, portalMemberModelID, func() { aliceCanceled = true })
	require.True(t, decA.Allowed)
	t.Cleanup(leaseA.Release)

	decB, leaseB := f.eng.Admit("bob", "bob_cli", portalMemberModelID, func() { bobCanceled = true })
	require.True(t, decB.Allowed)
	t.Cleanup(leaseB.Release)

	firstTok := f.now.Add(250 * time.Millisecond)
	leaseB.UpdateStreamProgress(firstTok, 84)

	stRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, stRec.Code)
	var st portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(stRec.Body.Bytes(), &st))
	require.Len(t, st.Requests, 1)
	require.NotNil(t, st.Requests[0].FirstTokenAt)
	require.NotNil(t, st.Requests[0].StreamedTokens)
	require.Equal(t, int64(84), *st.Requests[0].StreamedTokens)
	require.NotNil(t, st.Concurrency.Streaming)
	require.Equal(t, 1, *st.Concurrency.Streaming)
	require.NotNil(t, st.Concurrency.StreamedTokens)
	require.Equal(t, int64(84), *st.Concurrency.StreamedTokens)

	// Find Alice's request ID via engine snapshot and confirm Bob cannot cancel it.
	snap := f.eng.Snapshot()
	var aliceReqID, bobReqID uint64
	for _, r := range snap.ActiveRequestList {
		if r.UserID == "alice" {
			aliceReqID = r.ID
		}
		if r.UserID == "bob" {
			bobReqID = r.ID
		}
	}
	require.NotZero(t, aliceReqID)
	require.NotZero(t, bobReqID)

	rec := doReq(
		f.trustedH,
		http.MethodDelete,
		fmt.Sprintf("/api/v1/me/requests/%d", aliceReqID),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.False(t, aliceCanceled)

	rec = doReq(
		f.trustedH,
		http.MethodDelete,
		fmt.Sprintf("/api/v1/me/requests/%d", bobReqID),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.True(t, bobCanceled)
}

func TestPortalUsageFiltersAndSharedSelfEnrichment(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)

	f.act.Record(activity.Record{
		At:              f.now.Add(-2 * time.Hour),
		Upstream:        "default",
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        portalAliceClientCanary,
		Model:           portalMemberModelID,
		Endpoint:        "/v1/chat/completions",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		Duration:        4 * time.Second,
		TTFT:            200 * time.Millisecond,
		DecodeSeconds:   3.8,
		HasUsage:        true,
		InputTokens:     1000,
		CacheReadTokens: 200,
		OutputTokens:    190,
	})
	f.act.Record(activity.Record{
		At:              f.now.Add(-1 * time.Hour),
		Upstream:        "default",
		UserID:          "bob",
		UserName:        "Bob",
		ClientID:        "bob_cli",
		Model:           portalMemberModelID,
		Endpoint:        "/v1/messages",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		Duration:        2 * time.Second,
		TTFT:            150 * time.Millisecond,
		DecodeSeconds:   1.85,
		HasUsage:        true,
		InputTokens:     500,
		CacheReadTokens: 250,
		OutputTokens:    90,
	})
	f.act.Flush()

	// Filtered personal usage respects client, endpoint, stream, and tz_offset_minutes.
	rec := doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/me/usage?range=24h&group_by=endpoint&client=bob_cli&endpoint=/v1/messages&stream=true&tz_offset_minutes=60",
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusOK, rec.Code)
	var uRep portalapi.UsageReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &uRep))
	require.Equal(t, int64(1), uRep.Summary.Requests)
	require.NotNil(t, uRep.Heatmap)
	require.Len(t, *uRep.Heatmap, 168)

	// Shared usage includes aligned self timeseries, rank, peer count, and 168-cell heatmap.
	rec = doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/shared/usage?range=24h&tz_offset_minutes=60",
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusOK, rec.Code)
	var sRep portalapi.SharedUsageReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sRep))
	require.NotNil(t, sRep.Heatmap)
	require.Len(t, *sRep.Heatmap, 168)
	require.NotNil(t, sRep.Self)
	require.NotNil(t, sRep.Self.Rank)
	require.Equal(t, 2, *sRep.Self.Rank)
	require.NotNil(t, sRep.Self.PeerCount)
	require.Equal(t, 2, *sRep.Self.PeerCount)
	require.NotNil(t, sRep.Self.Timeseries)
	require.Len(t, sRep.Self.Timeseries.Tokens, len(sRep.Timeseries.Timestamps))
}

func FuzzPortalEndpoints(f *testing.F) {
	f.Add(http.MethodGet, "/api/v1/me/status", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/activity?limit=10", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/activity?user=alice", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/activity/1", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/usage?range=7d&group_by=model", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/shared/usage?range=24h", portalBobIdentity, "")
	f.Add(http.MethodPut, "/api/v1/me/reservation", portalBobIdentity, `{"duration":"30m"}`)
	f.Add(http.MethodDelete, "/api/v1/me/reservation", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/config", portalAliceIdentity, "")
	f.Add(http.MethodGet, "/metrics", portalAliceIdentity, "")

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Upstream.URL = portalInternalURLCanary
	cfg.Upstream.APIKey = portalUpstreamKeyCanary
	cfg.TrustedHeader = portalTrustedHeaderName
	cfg.Policy.MemberReservationMaxDuration = 2 * time.Hour
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember, SelfReserve: true},
	}
	cfg.Clients = map[string]config.ClientConfig{
		portalAliceClientCanary: {User: "alice", Key: "sk-a", Identity: portalAliceIdentity},
		"bob_cli":               {User: "bob", Key: "sk-b", Identity: portalBobIdentity},
	}
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	if err != nil {
		f.Fatal(err)
	}
	eng.UpdateDiscoveredModels([]string{portalMemberModelID, portalAdminOnlyModelID})
	_ = eng.SetModelMemberEnabled(portalMemberModelID, true)
	_ = eng.SetUserPauseWithReason("alice", time.Hour, "1h", portalAlicePauseCanary)

	act := activity.NewStore(50, func() time.Time { return now })
	f.Cleanup(func() { _ = act.Close() })
	act.Record(activity.Record{
		At:       now.Add(-time.Hour),
		UserID:   "alice",
		UserName: "Alice",
		ClientID: portalAliceClientCanary,
		Model:    portalAdminOnlyModelID,
		Status:   http.StatusOK,
	})
	act.Flush()

	logger := slog.New(slog.DiscardHandler)
	adminSrv, err := admin.New(eng, &fakeRefresher{}, prometheus.NewRegistry(), act, logger)
	if err != nil {
		f.Fatal(err)
	}
	adminSrv.SetMeta(admin.Meta{UpstreamURL: portalInternalURLCanary, Config: &cfg})
	proxySrv, err := proxy.New(cfg, eng, nil, act, logger)
	if err != nil {
		f.Fatal(err)
	}
	proxySrv.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		adminSrv.ServePortal(w, r, admin.PortalCaller{
			UserID:   id.UserID,
			UserName: id.UserName,
			ClientID: id.ClientID,
			Role:     id.Role,
		})
	})
	handler := proxySrv.TrustedHeaderHandler()

	// Fuzz seed for new portal endpoints.
	f.Add(http.MethodDelete, "/api/v1/me/requests/1", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/usage?range=6h&group_by=endpoint&tz_offset_minutes=60", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/shared/usage?range=7d&tz_offset_minutes=60", portalBobIdentity, "")

	f.Fuzz(func(t *testing.T, method, target, identity, body string) {
		if !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "\r\n ") {
			return
		}
		if method == "" || strings.ContainsAny(method, "\r\n ") {
			return
		}
		if strings.ContainsAny(identity, "\r\n") {
			return
		}
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, reqErr := http.NewRequestWithContext(context.Background(), method, target, rdr)
		if reqErr != nil {
			return
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if identity != "" {
			req.Header.Set(portalTrustedHeaderName, identity)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		resp := rec.Body.String()
		for _, canary := range []string{
			portalUpstreamKeyCanary,
			portalInternalURLCanary,
			portalAlicePauseCanary,
		} {
			require.NotContains(t, resp, canary)
		}
		if strings.EqualFold(strings.TrimSpace(identity), portalBobIdentity) {
			require.NotContains(t, resp, portalAliceClientCanary)
			if !strings.HasPrefix(target, "/api/v1/me/status") {
				require.NotContains(t, resp, portalAdminOnlyModelID)
			}
		}
	})
}

func TestPortalModelMetadataAndPrivacy(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)

	// Disabled model must not leak live residency via runtime-derived context_window.
	f.eng.RecordUpstreamRuntime("default", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{
			portalMemberModelID:    {State: policy.ModelStateLoaded, ContextWindow: 4096},
			portalAdminOnlyModelID: {State: policy.ModelStateUnloaded, ContextWindow: 8192},
		},
	})
	beforeRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, beforeRec.Code)
	var beforeSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(beforeRec.Body.Bytes(), &beforeSt))
	var beforeDisabled portalapi.MemberModel
	for _, m := range beforeSt.Models {
		if m.Id == portalMemberModelID {
			require.NotNil(t, m.ContextWindow)
			require.Equal(t, 4096, *m.ContextWindow)
		}
		if m.Id == portalAdminOnlyModelID {
			beforeDisabled = m
		}
	}
	require.Nil(t, beforeDisabled.ContextWindow)

	f.eng.RecordUpstreamRuntime("default", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{
			portalMemberModelID:    {State: policy.ModelStateLoaded, ContextWindow: 4096},
			portalAdminOnlyModelID: {State: policy.ModelStateLoaded, ContextWindow: 2048},
		},
	})
	afterRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, afterRec.Code)
	var afterSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(afterRec.Body.Bytes(), &afterSt))
	var afterDisabled portalapi.MemberModel
	for _, m := range afterSt.Models {
		if m.Id == portalAdminOnlyModelID {
			afterDisabled = m
		}
	}
	require.Equal(t, beforeDisabled, afterDisabled)

	// Discovered capabilities appear in portal status and preserve explicit config false overrides.
	f.adminSrv.SetMeta(admin.Meta{
		Models: map[string]config.ModelConfig{
			portalMemberModelID: {
				Capabilities: config.ModelCapabilities{Vision: new(false)},
			},
		},
	})
	f.eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
		{
			ID:           portalMemberModelID,
			Kind:         "chat",
			Upstream:     "default",
			Capabilities: config.ModelCapabilities{Vision: new(true), Tools: new(true)},
		},
		{
			ID:           portalAdminOnlyModelID,
			Kind:         "chat",
			Upstream:     "default",
			Capabilities: config.ModelCapabilities{Vision: new(true)},
		},
	})
	capRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, capRec.Code)
	var capSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(capRec.Body.Bytes(), &capSt))
	for _, m := range capSt.Models {
		if m.Id == portalMemberModelID {
			require.NotNil(t, m.Capabilities)
			require.NotNil(t, m.Capabilities.Vision)
			require.False(t, *m.Capabilities.Vision)
			require.NotNil(t, m.Capabilities.Tools)
			require.True(t, *m.Capabilities.Tools)
		}
	}
}

func TestPortalRedactsReservationHolderFromMembers(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)
	require.NoError(t, f.eng.SetReservation("alice", time.Hour))

	// Simulate a pre-existing SQLite denial row containing Alice's name.
	f.act.Record(activity.Record{
		At:           time.Now().UTC(),
		Upstream:     "default",
		Listener:     "trusted_proxy",
		UserID:       "bob",
		UserName:     "Bob",
		ClientID:     "bob_trusted",
		Model:        portalMemberModelID,
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       http.StatusServiceUnavailable,
		Denied:       true,
		Reason:       "reservation",
		ReasonDetail: "Server is reserved for Alice indefinitely",
	})
	f.act.Flush()

	// Member sees neither status holder nor persisted ReasonDetail holder name.
	statusRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, statusRec.Code)
	require.NotContains(t, statusRec.Body.String(), "Alice")

	var bobSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(statusRec.Body.Bytes(), &bobSt))
	require.NotNil(t, bobSt.Reservation)
	require.Nil(t, bobSt.Reservation.UserName)
	require.NotNil(t, bobSt.SelfReservation.BlockedReason)
	require.NotContains(t, *bobSt.SelfReservation.BlockedReason, "Alice")

	actRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/activity", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, actRec.Code)
	require.NotContains(t, actRec.Body.String(), "Alice")

	// Admin still sees the holder name on their own status view.
	adminRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalAliceIdentity, "", nil)
	require.Equal(t, http.StatusOK, adminRec.Code)
	var aliceSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(adminRec.Body.Bytes(), &aliceSt))
	require.NotNil(t, aliceSt.Reservation)
	require.NotNil(t, aliceSt.Reservation.UserName)
	require.Equal(t, "Alice", *aliceSt.Reservation.UserName)

	// Another member's self-reservation personal reason is hidden from Bob, visible to admin Alice.
	require.NoError(t, f.eng.CancelReservation())
	require.NoError(t, f.eng.SetSelfReservation("carol", 30*time.Minute, "private_carol_note"))
	bobSelfResRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, bobSelfResRec.Code)
	require.NotContains(t, bobSelfResRec.Body.String(), "Carol")
	require.NotContains(t, bobSelfResRec.Body.String(), "private_carol_note")
	adminSelfResRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalAliceIdentity, "", nil)
	require.Equal(t, http.StatusOK, adminSelfResRec.Code)
	require.Contains(t, adminSelfResRec.Body.String(), "Carol")
	require.Contains(t, adminSelfResRec.Body.String(), "private_carol_note")
}

func TestPortalSharedUsageAnonymizesPeers(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t, 2*time.Hour)
	now := f.now
	f.act.Record(activity.Record{
		At:              now.Add(-10 * time.Minute),
		Upstream:        "default",
		Listener:        "trusted_proxy",
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        "alice_trusted",
		Model:           portalMemberModelID,
		Endpoint:        "/v1/chat/completions",
		Kind:            activity.KindChat,
		Status:          http.StatusOK,
		HasUsage:        true,
		InputTokens:     400,
		CacheReadTokens: 200,
		OutputTokens:    100,
		Duration:        2 * time.Second,
	})
	f.act.Flush()

	rec := doReq(f.trustedH, http.MethodGet, "/api/v1/shared/usage?range=7d", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.NotContains(t, body, "Alice")
	require.NotContains(t, body, "alice")
	require.NotContains(t, body, portalAdminOnlyModelID)

	var rep portalapi.SharedUsageReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rep))
	require.Len(t, rep.Leaderboard, 2)

	var sawBob, sawAnonAlice bool
	for _, entry := range rep.Leaderboard {
		if entry.IsSelf != nil && *entry.IsSelf {
			require.Equal(t, "bob", entry.User)
			sawBob = true
		} else {
			require.True(t, strings.HasPrefix(entry.User, "peer_"))
			require.True(t, strings.HasPrefix(entry.UserName, "User #"))
			require.NotNil(t, entry.CacheHitRate)
			require.NotNil(t, entry.FavoriteModel)
			require.Equal(t, portalMemberModelID, *entry.FavoriteModel)
			sawAnonAlice = true
		}
	}
	require.True(t, sawBob)
	require.True(t, sawAnonAlice)
}
