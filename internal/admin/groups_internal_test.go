package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/utkuozdemir/kapi/api"
	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func newMultiGroupTestServers(t *testing.T) (*Server, *policy.Engine, config.Config) {
	t.Helper()
	cfg := config.Config{
		ProxyListen: ":8080",
		AdminListen: ":9090",
		StateFile:   "state.yaml",
		Groups: map[string]config.GroupConfig{
			"host_a": {Name: "Host A", MaxConcurrentRequests: new(2), AutoReserve: new(true)},
			"host_b": {Name: "Host B", MaxConcurrentRequests: new(4), AutoReserve: new(false)},
		},
		Upstreams: map[string]config.NamedUpstreamConfig{
			"a_llm": {
				Name:               "A LLM",
				URL:                "http://127.0.0.1:8001",
				Group:              "host_a",
				HeaderTimeout:      5 * time.Second,
				StreamWriteTimeout: 5 * time.Second,
			},
			"b_llm": {
				Name:               "B LLM",
				URL:                "http://127.0.0.1:8002",
				Group:              "host_b",
				HeaderTimeout:      5 * time.Second,
				StreamWriteTimeout: 5 * time.Second,
			},
		},
		Upstream: config.UpstreamConfig{
			HeaderTimeout:      5 * time.Second,
			StreamWriteTimeout: 5 * time.Second,
			MaxBodyBytes:       1 << 20,
		},
		Policy: config.PolicyConfig{
			DefaultMemberAccess:          config.MemberAccessAllow,
			AutoReserveCooldown:          10 * time.Minute,
			MemberReservationMaxDuration: 2 * time.Hour,
		},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin, SelfReserve: true},
			"bob":   {Name: "Bob", Role: config.RoleMember, SelfReserve: true},
		},
		Clients: map[string]config.ClientConfig{
			"alice_cli": {User: "alice", Key: "k1", AutoReserve: true},
			"bob_cli":   {User: "bob", Key: "k2", AutoReserve: true},
		},
	}
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModelsWithRoutes(
		[]policy.DiscoveredModel{
			{ID: "model-a", Kind: "chat", Upstream: "a_llm"},
			{ID: "model-b", Kind: "chat", Upstream: "b_llm"},
		},
		map[string][]string{
			"model-a": {"a_llm"},
			"model-b": {"b_llm"},
		},
	)
	if err = eng.SetModelMemberEnabled("model-b", false); err != nil {
		t.Fatalf("disable model-b: %v", err)
	}
	srv, err := New(eng, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	srv.SetMeta(Meta{Version: "test", Config: &cfg})

	return srv, eng, cfg
}

func TestMultiGroupAdminAndPortalAPI(t *testing.T) {
	srv, _, cfg := newMultiGroupTestServers(t)
	h := srv.Handler()

	// Missing group on PUT /api/v1/reservation -> 400.
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodPut,
		"/api/v1/reservation",
		bytes.NewBufferString(`{"user":"alice","duration":"30m"}`),
	)
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 missing group, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Unknown group on DELETE /api/v1/requests -> 404.
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/requests?group=ghost", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 unknown group on abort, got %d body=%s", rec.Code, rec.Body.String())
	}

	// ConfigSummary includes groups with real caps.
	cs := BuildConfigSummary(&cfg)
	if cs.Groups == nil || len(*cs.Groups) != 2 {
		t.Fatalf("expected 2 groups in ConfigSummary, got %+v", cs.Groups)
	}

	// Admin status includes Groups.
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/status", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 status, got %d body=%s", rec.Code, rec.Body.String())
	}
	var st api.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if st.Groups == nil || len(*st.Groups) != 2 {
		t.Fatalf("expected 2 groups in status, got %+v", st.Groups)
	}

	// Portal handler tests for Bob (member, only model-a enabled -> only host_a visible).
	bobCaller := PortalCaller{UserID: "bob", UserName: "Bob", ClientID: "bob_cli", Role: config.RoleMember}
	servePortal := func(method, target, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewBufferString(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		srv.ServePortal(w, r, bobCaller)
		return w
	}

	// Missing group -> 400.
	if w := servePortal(
		http.MethodPut,
		"/api/v1/me/reservation",
		`{"duration":"15m"}`,
	); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 portal missing group, got %d body=%s", w.Code, w.Body.String())
	}
	// Unknown group -> 404.
	if w := servePortal(
		http.MethodPut,
		"/api/v1/me/reservation",
		`{"group":"ghost","duration":"15m"}`,
	); w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 portal unknown group, got %d body=%s", w.Code, w.Body.String())
	}
	// Group with no enabled models -> 403.
	if w := servePortal(
		http.MethodPut,
		"/api/v1/me/reservation",
		`{"group":"host_b","duration":"15m"}`,
	); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 no enabled models, got %d body=%s", w.Code, w.Body.String())
	}
	// Valid self-reservation on host_a -> 204.
	if w := servePortal(
		http.MethodPut,
		"/api/v1/me/reservation",
		`{"group":"host_a","duration":"15m"}`,
	); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 self-reserve host_a, got %d body=%s", w.Code, w.Body.String())
	}
	// Second self-reservation -> 409.
	if w := servePortal(
		http.MethodPut,
		"/api/v1/me/reservation",
		`{"group":"host_a","duration":"15m"}`,
	); w.Code != http.StatusConflict {
		t.Fatalf("expected 409 second self-reserve, got %d body=%s", w.Code, w.Body.String())
	}
	// Portal status filters Groups to visible host_a only.
	w := servePortal(http.MethodGet, "/api/v1/me/status", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 me/status, got %d body=%s", w.Code, w.Body.String())
	}
	var ms portalapi.MemberStatus
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatalf("unmarshal member status: %v", err)
	}
	if ms.Groups == nil || len(*ms.Groups) != 1 || (*ms.Groups)[0].Id != "host_a" {
		t.Fatalf("expected only host_a in member groups, got %+v", ms.Groups)
	}
	if ms.SelfReservation.CanReserve {
		t.Fatalf("expected CanReserve=false while holding self-reservation")
	}
	// DELETE /api/v1/me/reservation without group cancels sole active self-reservation.
	if w = servePortal(http.MethodDelete, "/api/v1/me/reservation", ""); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 cancel sole self-reserve, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestAdminPortalPreviewAndResetSelfReserveEndpoints(t *testing.T) {
	cfg := config.Config{
		Upstream: config.UpstreamConfig{URL: "http://127.0.0.1:8000"},
		Policy: config.PolicyConfig{
			MemberReservationMaxDuration: 30 * time.Minute,
			MaxUserAPIKeys:               2,
		},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin},
			"bob":   {Name: "Bob", Role: config.RoleMember, SelfReserve: true},
		},
		Clients: map[string]config.ClientConfig{
			"a": {User: "alice", Key: "sk-a"},
			"b": {User: "bob", Key: "sk-b"},
		},
	}
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	srv, err := New(eng, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	srv.SetMeta(Meta{Config: &cfg, ProxyURL: "https://proxy.example/v1"})
	h := srv.Handler()

	serve := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	w := serve(http.MethodGet, "/api/v1/users/bob/portal-preview", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 portal-preview, got %d body=%s", w.Code, w.Body.String())
	}
	var ms portalapi.MemberStatus
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	if ms.MaxApiKeys != 2 {
		t.Fatalf("expected max_api_keys=2 from server preview, got %d", ms.MaxApiKeys)
	}
	if ms.ProxyUrl == nil || *ms.ProxyUrl != "https://proxy.example/v1" {
		t.Fatalf("expected proxy_url from server preview, got %v", ms.ProxyUrl)
	}

	if w = serve(http.MethodGet, "/api/v1/users/missing/portal-preview", ""); w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown user preview, got %d", w.Code)
	}

	if w = serve(
		http.MethodPut,
		"/api/v1/policy/self-reservation",
		`{"max_duration":"2h"}`,
	); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 set policy, got %d body=%s", w.Code, w.Body.String())
	}
	if w = serve(http.MethodDelete, "/api/v1/policy/self-reservation", ""); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 reset policy, got %d body=%s", w.Code, w.Body.String())
	}
	if got := eng.Snapshot().MemberReservationMaxDuration; got != 30*time.Minute {
		t.Fatalf("expected policy reset to 30m, got %s", got)
	}

	if w = serve(
		http.MethodPut,
		"/api/v1/users/bob/self-reserve",
		`{"enabled":false}`,
	); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 set user self-reserve, got %d body=%s", w.Code, w.Body.String())
	}
	if w = serve(http.MethodDelete, "/api/v1/users/bob/self-reserve", ""); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 reset user self-reserve, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestPortalPreviewUsesLatestExhaustedBudgetRecovery(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{
		Groups: map[string]config.GroupConfig{
			"host_a": {Name: "Host A"},
			"host_b": {Name: "Host B"},
		},
		Upstreams: map[string]config.NamedUpstreamConfig{
			"a_llm": {Name: "A LLM", URL: "http://127.0.0.1:8001", Group: "host_a"},
			"b_llm": {Name: "B LLM", URL: "http://127.0.0.1:8002", Group: "host_b"},
		},
		Policy: config.PolicyConfig{
			Budgets: map[string]config.BudgetConfig{
				"short": {Window: 5 * time.Minute, MaxActiveTime: 30 * time.Second},
				"long":  {Window: 60 * time.Minute, MaxActiveTime: 30 * time.Second},
			},
		},
		Users: map[string]config.UserConfig{
			"bob": {Name: "Bob", Role: config.RoleMember},
		},
		Clients: map[string]config.ClientConfig{
			"b": {User: "bob", Key: "sk-b"},
		},
	}
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModelsWithRoutes(
		[]policy.DiscoveredModel{{ID: "m1", Kind: "chat", Upstream: "a_llm"}},
		map[string][]string{"m1": {"a_llm"}},
	)
	if err := eng.SetModelMemberEnabled("m1", true); err != nil {
		t.Fatalf("SetModelMemberEnabled: %v", err)
	}
	eng.RecordBudgetUsage("bob", now.Add(-1*time.Minute), 40*time.Second)

	srv, err := New(eng, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	srv.SetMeta(Meta{Config: &cfg})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/users/bob/portal-preview", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	var ms portalapi.MemberStatus
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if ms.Groups == nil || len(*ms.Groups) != 1 {
		t.Fatalf("expected 1 group, got %+v", ms.Groups)
	}
	g := (*ms.Groups)[0]
	if g.AvailableAt == nil {
		t.Fatalf("expected group AvailableAt set for exhausted budgets")
	}
	wantLater := now.Add(60 * time.Minute)
	if !g.AvailableAt.Equal(wantLater) {
		t.Fatalf("expected latest recovery %s, got %s", wantLater, *g.AvailableAt)
	}
}
