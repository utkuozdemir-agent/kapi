package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

type apiFixture struct {
	eng      *policy.Engine
	activity *activity.Store
	srv      *admin.Server
	h        http.Handler
	logs     *bytes.Buffer
	now      time.Time
}

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()

	cfg := config.Default()
	cfg.Upstream.Name = "studio"
	cfg.Upstream.Type = "omlx"
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.APIKey = "super-secret-upstream-key"
	cfg.UI.DashboardURL = "https://grafana.example.com/d/kapi"
	cfg.UI.ProxyURL = "https://proxy.example.com/v1"
	overall := 88
	cfg.Models = map[string]config.ModelConfig{
		"m1": {
			URL:    "https://example.com/m1",
			Tags:   []string{"fast"},
			Scores: config.ModelScores{Overall: &overall, URL: "https://example.com/scores/m1"},
		},
	}
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "super-secret-alice-key", AutoReserve: true},
		"bob_cli":   {User: "bob", Key: "super-secret-bob-key"},
	}

	f := &apiFixture{logs: &bytes.Buffer{}, now: time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)}

	eng, err := policy.New(cfg, "", func() time.Time { return f.now })
	require.NoError(t, err)

	eng.UpdateDiscoveredModels([]string{"m1", "org/m2"})

	actStore := activity.NewStore(100, func() time.Time { return f.now })
	t.Cleanup(func() { _ = actStore.Close() })
	srv, err := admin.New(eng, &fakeRefresher{eng: eng, models: []string{"m1", "org/m2"}}, nil, actStore,
		slog.New(slog.NewTextHandler(f.logs, nil)))
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{
		Version:      "v1.0.0-test",
		UpstreamName: cfg.Upstream.Name,
		UpstreamType: cfg.Upstream.Type,
		UpstreamURL:  cfg.Upstream.URL,
		DashboardURL: cfg.UI.DashboardURL,
		ProxyURL:     cfg.UI.ProxyURL,
		Models:       cfg.Models,
		Config:       &cfg,
	})

	f.eng = eng
	f.activity = actStore
	f.srv = srv
	f.h = srv.Handler()

	return f
}

func (f *apiFixture) do(t *testing.T, method, path, body string, wantStatus int) []byte {
	t.Helper()

	rec := doAPI(t, f.h, method, path, body)
	require.Equal(t, wantStatus, rec.Code, "%s %s: %s", method, path, rec.Body.String())

	if wantStatus >= http.StatusBadRequest {
		require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

		var e api.Error
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &e), rec.Body.String())
		require.NotEmpty(t, e.Error.Code)
		require.NotEmpty(t, e.Error.Message)
	}

	return rec.Body.Bytes()
}

func (f *apiFixture) status(t *testing.T) api.Status {
	t.Helper()

	var st api.Status
	require.NoError(t, json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/status", "", http.StatusOK), &st))

	return st
}

func TestAPIReservationLifecycle(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"nobody"}`, http.StatusNotFound)
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"Bad-ID"}`, http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"bob","duration":"0s"}`, http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"bob","duration":"soon"}`, http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"bob","extra":1}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"1h"}`, http.StatusConflict)

	// The start time is truncated to milliseconds, so a client that parses it to milliseconds can echo it back.
	f.now = f.now.Add(1500*time.Millisecond + 300*time.Microsecond)
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"bob","duration":"2h","reason":"benchmark"}`,
		http.StatusNoContent)

	st := f.status(t)
	require.NotNil(t, st.Reservation)
	res := *st.Reservation
	require.Equal(t, api.Manual, res.Kind)
	require.Equal(t, "bob", res.User)
	require.Equal(t, "Bob", res.UserName)
	require.Equal(t, "benchmark", *res.Reason)
	require.Equal(t, time.Date(2026, 12, 14, 16, 0, 1, int(500*time.Millisecond), time.UTC), res.StartAt.UTC())
	require.Equal(t, time.Date(2026, 12, 14, 18, 0, 1, 0, time.UTC), res.Until.UTC())
	require.Nil(t, res.InUse)

	start := res.StartAt.Format(time.RFC3339Nano)

	f.do(t, http.MethodPatch, "/api/v1/reservation", `{}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"1h","reason":"x"}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"25h"}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"0s"}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"1h","start_at":"2026-12-14T15:00:00Z"}`,
		http.StatusConflict)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"1h","start_at":"`+start+`"}`, http.StatusNoContent)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"reason":"longer benchmark"}`, http.StatusNoContent)

	snap := f.eng.Snapshot()
	require.Equal(t, time.Date(2026, 12, 14, 19, 0, 1, 0, time.UTC).Unix(), snap.ReservationUntil)
	require.Equal(t, "longer benchmark", snap.ReservationReason)

	// A reservation replaced within the same second has a different start time.
	f.now = f.now.Add(200 * time.Millisecond)
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"bob","duration":"2h"}`, http.StatusNoContent)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"reason":"stale","start_at":"`+start+`"}`, http.StatusConflict)

	// A misspelled filter is rejected instead of canceling whoever holds the reservation.
	f.do(t, http.MethodDelete, "/api/v1/reservation?user_id=alice", "", http.StatusBadRequest)
	require.Equal(t, policy.ReservationManual, f.eng.Snapshot().ReservationState)

	// Cancelling for someone who does not hold the reservation leaves it in place.
	f.do(t, http.MethodDelete, "/api/v1/reservation?user=alice", "", http.StatusNoContent)
	require.Equal(t, policy.ReservationManual, f.eng.Snapshot().ReservationState)
	f.do(t, http.MethodDelete, "/api/v1/reservation?user=bob", "", http.StatusNoContent)
	require.Equal(t, policy.ReservationOpen, f.eng.Snapshot().ReservationState)

	// An indefinite reservation cannot be extended.
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"bob"}`, http.StatusNoContent)
	require.Nil(t, f.status(t).Reservation.Until)
	f.do(t, http.MethodPatch, "/api/v1/reservation", `{"extend_by":"1h"}`, http.StatusConflict)
	f.do(t, http.MethodDelete, "/api/v1/reservation", "", http.StatusNoContent)
	require.Nil(t, f.status(t).Reservation)

	logs := f.logs.String()
	require.Contains(t, logs, `operation=SetReservation request="{\"Body\":{\"duration\":\"2h\",`)
	require.Contains(t, logs, `operation=CancelReservation request="{\"Params\":{\"user\":\"bob\"}}"`)
}

func TestAPIPauseAndAutoReserve(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	f.do(t, http.MethodPut, "/api/v1/users/nobody/pause", "", http.StatusNotFound)
	f.do(t, http.MethodPut, "/api/v1/users/bob/pause", `{"duration":"0s"}`, http.StatusBadRequest)

	f.do(t, http.MethodPut, "/api/v1/users/bob/pause", `{"duration":"2h","reason":"too many requests"}`,
		http.StatusNoContent)

	bob := findUser(t, f.status(t), "bob")
	require.Equal(t, api.UserAccessPaused, bob.Access)
	require.Equal(t, f.now.Add(2*time.Hour).Unix(), bob.Pause.Until.Unix())
	require.Equal(t, "too many requests", *bob.Pause.Reason)

	// A body-less pause is indefinite.
	f.do(t, http.MethodPut, "/api/v1/users/bob/pause", "", http.StatusNoContent)
	bob = findUser(t, f.status(t), "bob")
	require.Equal(t, api.UserAccessPaused, bob.Access)
	require.Nil(t, bob.Pause.Until)

	f.do(t, http.MethodDelete, "/api/v1/users/bob/pause", "", http.StatusNoContent)
	f.do(t, http.MethodDelete, "/api/v1/users/nobody/pause", "", http.StatusNotFound)
	bob = findUser(t, f.status(t), "bob")
	require.Equal(t, api.UserAccessAllowed, bob.Access)
	require.Nil(t, bob.Pause)

	// Bob has no opted-in auto_reserve client, so enabling returns 409 Conflict.
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{}`, http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":false,"cooldown":"5m"}`,
		http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":true,"cooldown":"-5m"}`,
		http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":true}`, http.StatusConflict)
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":true,"cooldown":"90m"}`,
		http.StatusConflict)

	// Alice has alice_cli with auto_reserve: true.
	f.do(t, http.MethodPut, "/api/v1/users/alice/auto-reserve", `{"enabled":true,"cooldown":"90m"}`,
		http.StatusNoContent)

	alice := findUser(t, f.status(t), "alice")
	require.True(t, alice.AutoReserve.Enabled)
	require.NotNil(t, alice.AutoReserve.Cooldown)
	require.Equal(t, "90m", *alice.AutoReserve.Cooldown)

	// Without a cooldown the override is cleared so the configured default applies and cooldown is omitted.
	f.do(t, http.MethodPut, "/api/v1/users/alice/auto-reserve", `{"enabled":true}`, http.StatusNoContent)
	alice = findUser(t, f.status(t), "alice")
	require.True(t, alice.AutoReserve.Enabled)
	require.Nil(t, alice.AutoReserve.Cooldown)

	f.do(t, http.MethodPut, "/api/v1/users/alice/auto-reserve", `{"enabled":false}`, http.StatusNoContent)
	require.False(t, findUser(t, f.status(t), "alice").AutoReserve.Enabled)
}

func TestAPIAutoReservationStatus(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	dec, lease := f.eng.Admit("alice", "alice_cli", "m1", func() {})
	require.True(t, dec.Allowed)

	st := f.status(t)
	require.NotNil(t, st.Reservation)
	require.Equal(t, api.Auto, st.Reservation.Kind)
	require.Equal(t, "alice", st.Reservation.User)
	require.True(t, *st.Reservation.InUse)
	require.Nil(t, st.Reservation.Until, "the end of an Auto-Reserve in use keeps moving")
	require.NotEmpty(t, *st.Reservation.Cooldown)
	require.Equal(t, api.UserAccessHoldingAutoReserve, findUser(t, st, "alice").Access)
	require.Equal(t, api.UserAccessWaiting, findUser(t, st, "bob").Access)
	require.Len(t, st.Requests, 1)

	lease.Release()

	st = f.status(t)
	require.False(t, *st.Reservation.InUse)
	require.NotNil(t, st.Reservation.Until)
	require.True(t, st.Reservation.Until.After(f.now))
}

func TestAPIModels(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":"nope","member_enabled":true}`, http.StatusNotFound)
	f.do(t, http.MethodPatch, "/api/v1/models", `{"member_enabled":true}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":"m1","all":true,"member_enabled":true}`,
		http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":"m1","enabled":true}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":"m1","member_enabled":"yes"}`, http.StatusBadRequest)
	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":" ","member_enabled":true}`, http.StatusBadRequest)

	// A model ID with a slash goes in the body, never in the path.
	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":"org/m2","member_enabled":true}`, http.StatusNoContent)

	st := f.status(t)
	require.Len(t, st.Models, 2)
	require.Equal(t, "m1", st.Models[0].Id)
	require.False(t, st.Models[0].MemberEnabled)
	require.Equal(t, "org/m2", st.Models[1].Id)
	require.True(t, st.Models[1].MemberEnabled)
	require.Equal(t, "https://huggingface.co/org/m2", *st.Models[1].Url)

	f.do(t, http.MethodPatch, "/api/v1/models", `{"all":true,"member_enabled":true}`, http.StatusNoContent)
	require.True(t, f.status(t).Models[0].MemberEnabled)

	// Pruning only removes models the upstream no longer serves.
	f.do(t, http.MethodDelete, "/api/v1/models?model=m1", "", http.StatusConflict)
	f.do(t, http.MethodDelete, "/api/v1/models?model=never-seen", "", http.StatusNotFound)
	f.do(t, http.MethodDelete, "/api/v1/models", "", http.StatusBadRequest)
	f.do(t, http.MethodDelete, "/api/v1/models?model=%20", "", http.StatusBadRequest)

	f.eng.UpdateDiscoveredModels([]string{"m1"})
	require.Equal(t, []string{"org/m2"}, f.status(t).StaleModels)
	f.do(t, http.MethodDelete, "/api/v1/models?model=org%2Fm2", "", http.StatusNoContent)
	require.Empty(t, f.status(t).StaleModels)

	var refreshed api.RefreshModelsResponse
	require.NoError(
		t,
		json.Unmarshal(f.do(t, http.MethodPost, "/api/v1/models/refresh", "", http.StatusOK), &refreshed),
	)
	require.Equal(t, []string{"m1", "org/m2"}, refreshed.Models)
}

func TestAPIModelCapabilitiesMerge(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)
	f.srv.SetMeta(admin.Meta{
		Models: map[string]config.ModelConfig{
			"vision-override": {
				Capabilities: config.ModelCapabilities{Vision: new(false)},
			},
		},
	})
	f.eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
		{
			ID:           "auto-model",
			Kind:         "chat",
			Capabilities: config.ModelCapabilities{Vision: new(true), Tools: new(true)},
		},
		{
			ID:           "vision-override",
			Kind:         "chat",
			Capabilities: config.ModelCapabilities{Vision: new(true), Tools: new(true)},
		},
	})

	st := f.status(t)
	byID := make(map[string]api.Model, len(st.Models))
	for _, m := range st.Models {
		byID[m.Id] = m
	}

	auto := byID["auto-model"]
	require.NotNil(t, auto.Capabilities)
	require.NotNil(t, auto.Capabilities.Vision)
	require.True(t, *auto.Capabilities.Vision)
	require.NotNil(t, auto.Capabilities.Tools)
	require.True(t, *auto.Capabilities.Tools)
	require.Nil(t, auto.Capabilities.Reasoning)

	override := byID["vision-override"]
	require.NotNil(t, override.Capabilities)
	require.NotNil(t, override.Capabilities.Vision)
	require.False(t, *override.Capabilities.Vision)
	require.NotNil(t, override.Capabilities.Tools)
	require.True(t, *override.Capabilities.Tools)
}

func TestAPIRequests(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	f.do(t, http.MethodDelete, "/api/v1/requests/42", "", http.StatusNotFound)
	f.do(t, http.MethodDelete, "/api/v1/requests/0", "", http.StatusBadRequest)
	f.do(t, http.MethodDelete, "/api/v1/requests/abc", "", http.StatusBadRequest)

	require.NoError(t, f.eng.SetModelMemberEnabled("m1", true))

	var aliceCancelled, bobCancelled bool

	dec, bobLease := f.eng.Admit("bob", "bob_cli", "m1", func() { bobCancelled = true })
	require.True(t, dec.Allowed)
	defer bobLease.Release()

	// Alice's client has Auto-Reserve, so her request makes her the holder.
	dec, aliceLease := f.eng.Admit("alice", "alice_cli", "m1", func() { aliceCancelled = true })
	require.True(t, dec.Allowed)
	defer aliceLease.Release()

	// A misspelled path is rejected instead of aborting every request.
	f.do(t, http.MethodDelete, "/api/v1/requests?id=1", "", http.StatusBadRequest)
	require.False(t, bobCancelled)

	// Outside maintenance, aborting spares the Auto-Reserve holder.
	require.JSONEq(t, `{"aborted":1}`, string(f.do(t, http.MethodDelete, "/api/v1/requests", "", http.StatusOK)))
	require.True(t, bobCancelled)
	require.False(t, aliceCancelled)

	// Cancelling one request by ID works for the holder too.
	st := f.status(t)
	require.Len(t, st.Requests, 2, "a cancelled request stays listed until its handler returns")

	aliceID := st.Requests[0].Id
	if st.Requests[0].User != "alice" {
		aliceID = st.Requests[1].Id
	}

	f.do(t, http.MethodDelete, "/api/v1/requests/"+strconv.FormatInt(aliceID, 10), "", http.StatusNoContent)
	require.True(t, aliceCancelled)
}

func TestAPIErrorsAndSpec(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	f.do(t, http.MethodGet, "/api/v1/nope", "", http.StatusNotFound)
	f.do(t, http.MethodPost, "/api/v1/status", "", http.StatusMethodNotAllowed)
	f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":`, http.StatusBadRequest)
	f.do(t, http.MethodGet, "/api/v1/status?limit=0", "", http.StatusBadRequest)

	// A validation error is one readable line, without the schema kin-openapi appends.
	var e api.Error
	body := f.do(t, http.MethodPut, "/api/v1/reservation", `{"user":"bob","duration":5}`, http.StatusBadRequest)
	require.NoError(t, json.Unmarshal(body, &e))
	require.NotContains(t, e.Error.Message, "\n")
	require.Contains(t, e.Error.Message, "value must be a string")

	rec := doAPI(t, f.h, http.MethodGet, "/api/v1/openapi.yaml", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, api.Spec, rec.Body.Bytes())

	st := f.status(t)
	require.Equal(t, "v1.0.0-test", st.Version)
	require.False(t, st.Maintenance.Enabled)
	require.Len(t, st.Users, 2)
	require.Empty(t, f.logs.String(), "reads are not logged")

	// curl -H 'Content-Type: application/json' without a body still works for an optional body.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/maintenance", nil)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.True(t, f.status(t).Maintenance.Enabled)
	require.Nil(t, f.status(t).Maintenance.Reason)
}

func TestAPIActivity(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	r1 := f.activity.Record(activity.Record{
		Upstream:        "studio",
		Listener:        activity.ListenerProxy,
		UserID:          "bob",
		UserName:        "Bob",
		ClientID:        "bob_cli",
		Model:           "m1",
		Endpoint:        "/v1/chat/completions",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		Duration:        1234 * time.Millisecond,
		TTFT:            120 * time.Millisecond,
		DecodeSeconds:   0.5,
		HasUsage:        true,
		InputTokens:     100,
		CacheReadTokens: 80,
		OutputTokens:    20,
	})
	f.activity.Record(activity.Record{
		Upstream: "studio",
		Listener: activity.ListenerTrustedProxy,
		UserID:   "bob",
		UserName: "Bob",
		ClientID: "bob_cli",
		Model:    "m1",
		Endpoint: "/v1/chat/completions",
		Kind:     activity.KindChat,
		Status:   503,
		Denied:   true,
		Reason:   "reservation",
	})
	f.activity.Record(activity.Record{
		Upstream: "studio",
		Listener: activity.ListenerProxy,
		UserID:   "alice",
		UserName: "Alice",
		ClientID: "alice_cli",
		Model:    "m1",
		Endpoint: "/v1/embeddings",
		Kind:     activity.KindEmbedding,
		Status:   200,
	})

	// /status no longer carries activity, and now includes enriched upstream/model/ui fields.
	st := f.status(t)
	require.Equal(t, "studio", *st.Upstream.Name)
	require.Equal(t, "omlx", *st.Upstream.Type)
	require.Equal(t, "http://127.0.0.1:8000", *st.Upstream.Url)
	require.NotNil(t, st.AutoReserveCooldown)
	require.NotNil(t, st.Ui)
	require.Equal(t, "https://grafana.example.com/d/kapi", *st.Ui.DashboardUrl)
	require.Equal(t, "m1", st.Models[0].Id)
	require.Equal(t, api.Chat, *st.Models[0].Kind)
	require.Equal(t, "https://example.com/m1", *st.Models[0].Url)
	require.Equal(t, 88, *st.Models[0].Scores.Overall)
	require.NotNil(t, st.Models[0].Scores.Url)
	require.Equal(t, "https://example.com/scores/m1", *st.Models[0].Scores.Url)

	// Denied filter.
	var page api.ActivityPage
	require.NoError(
		t,
		json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/activity?result=denied", "", http.StatusOK), &page),
	)
	require.Equal(t, 3, page.Total)
	require.Equal(t, 1, page.Denied)
	require.Equal(t, 1, page.Matched)
	require.Equal(t, 100, page.Capacity)
	require.Equal(t, "reservation", *page.Events[0].Reason)

	// Limit + cursor pagination.
	require.NoError(
		t,
		json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/activity?result=ok&limit=1", "", http.StatusOK), &page),
	)
	require.Equal(t, 2, page.Matched)
	require.Len(t, page.Events, 1)
	require.NotNil(t, page.NextBefore)

	// Single event detail.
	var ev api.ActivityEvent
	require.NoError(t, json.Unmarshal(
		f.do(t, http.MethodGet, "/api/v1/activity/"+strconv.FormatUint(r1.ID, 10), "", http.StatusOK),
		&ev,
	))
	require.Equal(t, strconv.FormatUint(r1.ID, 10), strconv.FormatInt(ev.Id, 10))
	require.Equal(t, int64(1234), *ev.DurationMs)
	require.Equal(t, int64(120), *ev.TtftMs)
	require.Equal(t, int64(80), *ev.CacheReadTokens)

	// Missing ID returns 404; invalid filter returns 400.
	f.do(t, http.MethodGet, "/api/v1/activity/999", "", http.StatusNotFound)
	f.do(t, http.MethodGet, "/api/v1/activity?result=invalid", "", http.StatusBadRequest)
}

func TestAPIConfigRedactsSecrets(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	raw := f.do(t, http.MethodGet, "/api/v1/config", "", http.StatusOK)
	require.NotContains(t, string(raw), "super-secret-upstream-key")
	require.NotContains(t, string(raw), "super-secret-alice-key")
	require.Contains(t, string(raw), `"storage"`)
	require.Contains(t, string(raw), `"retention":"30d"`)
	require.NotContains(t, string(raw), "super-secret-bob-key")

	var cfg api.ConfigSummary
	require.NoError(t, json.Unmarshal(raw, &cfg))
	require.True(t, cfg.Upstream.HasApiKey)
	require.Len(t, cfg.Users, 2)
	require.Len(t, cfg.Clients, 2)
	require.True(t, cfg.Clients[0].HasKey)
	require.True(t, cfg.Clients[1].HasKey)
	require.NotNil(t, cfg.Mcp)
	require.NotNil(t, cfg.TrustedAutoProvision)
	require.Equal(t, api.ConfigSummaryTrustedAutoProvisionDisabled, *cfg.TrustedAutoProvision)
}

func TestAPIDeleteProvisionedUser(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)

	// Static user returns 409 conflict.
	f.do(t, http.MethodDelete, "/api/v1/users/alice", "", http.StatusConflict)
	// Missing user returns 404.
	f.do(t, http.MethodDelete, "/api/v1/users/missing_user", "", http.StatusNotFound)

	// Inject an auto-provisioned user by restarting a fixture with trusted_auto_provision: allow.
	cfg := config.Default()
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = "Tailscale-User-Login"
	cfg.TrustedAutoProvision = config.TrustedAutoProvisionAllow
	cfg.Upstream.URL = "http://user:secretpass@127.0.0.1:8000/v1?tok=qsecret"
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "sk-alice"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	bob, err := eng.ResolveTrustedIdentity("bob@example.com", "Bob")
	require.NoError(t, err)

	srv, err := admin.New(eng, nil, nil, nil, nil)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{UpstreamURL: cfg.Upstream.URL, Config: &cfg})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Status redacts upstream URL credentials and query parameters.
	stReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/api/v1/status", nil)
	require.NoError(t, err)
	stResp, err := http.DefaultClient.Do(stReq)
	require.NoError(t, err)
	defer func() { _ = stResp.Body.Close() }()
	require.Equal(t, http.StatusOK, stResp.StatusCode)
	var st api.Status
	require.NoError(t, json.NewDecoder(stResp.Body).Decode(&st))
	require.NotNil(t, st.Upstream.Url)
	require.NotContains(t, *st.Upstream.Url, "secretpass")
	require.NotContains(t, *st.Upstream.Url, "qsecret")

	// Provisioned user is flagged in status.
	foundProv := false
	for _, u := range st.Users {
		if u.Id == bob.UserID && u.Provisioned != nil && *u.Provisioned {
			foundProv = true
		}
	}
	require.True(t, foundProv)

	// Rename provisioned user returns 200 and updates snapshot.
	renReq, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPatch,
		ts.URL+"/api/v1/users/"+bob.UserID,
		strings.NewReader(`{"name":"Bobby"}`),
	)
	require.NoError(t, err)
	renReq.Header.Set("Content-Type", "application/json")
	renResp, err := http.DefaultClient.Do(renReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, renResp.StatusCode)
	_ = renResp.Body.Close()

	info, ok := eng.LookupTrustedIdentity("bob@example.com")
	require.True(t, ok)
	require.Equal(t, "Bobby", info.UserName)

	// Renaming static user returns 409.
	staticRenReq, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPatch,
		ts.URL+"/api/v1/users/alice",
		strings.NewReader(`{"name":"Alicia"}`),
	)
	require.NoError(t, err)
	staticRenReq.Header.Set("Content-Type", "application/json")
	staticRenResp, err := http.DefaultClient.Do(staticRenReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusConflict, staticRenResp.StatusCode)
	_ = staticRenResp.Body.Close()

	// Delete provisioned user returns 204.
	delReq, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodDelete,
		ts.URL+"/api/v1/users/"+bob.UserID,
		nil,
	)
	require.NoError(t, err)
	delResp, err := http.DefaultClient.Do(delReq)
	require.NoError(t, err)
	defer func() { _ = delResp.Body.Close() }()
	require.Equal(t, http.StatusNoContent, delResp.StatusCode)

	_, ok = eng.LookupTrustedIdentity("bob@example.com")
	require.False(t, ok)
}

func TestAPIUsageAndSharedUsageRedaction(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)
	canaryPause := "canary-pause-reason-secret"
	require.NoError(t, f.eng.SetUserPauseWithReason("bob", time.Hour, "", canaryPause))

	exactTS := f.now.Add(-90 * time.Minute).Add(123 * time.Millisecond)
	f.activity.Record(activity.Record{
		At:              exactTS,
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        "alice_canary_client",
		Model:           "m1",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		Duration:        3 * time.Second,
		TTFT:            150 * time.Millisecond,
		DecodeSeconds:   1.5,
		InputTokens:     1000,
		CacheReadTokens: 600,
		OutputTokens:    75,
	})
	f.activity.Record(activity.Record{
		At:       f.now.Add(-45 * time.Minute),
		UserID:   "alice",
		UserName: "Alice",
		ClientID: "alice_canary_client",
		Model:    "m1",
		Kind:     activity.KindChat,
		Status:   503,
		Denied:   true,
		Reason:   "alice_canary_denial",
	})
	f.activity.Record(activity.Record{
		At:              f.now.Add(-30 * time.Minute),
		UserID:          "bob",
		UserName:        "Bob",
		ClientID:        "bob_canary_client",
		Model:           "m1",
		Kind:            activity.KindChat,
		Status:          200,
		Duration:        2 * time.Second,
		InputTokens:     400,
		CacheReadTokens: 100,
		OutputTokens:    40,
	})
	f.activity.Record(activity.Record{
		At:       f.now.Add(-15 * time.Minute),
		UserID:   "bob",
		UserName: "Bob",
		ClientID: "bob_canary_client",
		Model:    "m1",
		Kind:     activity.KindChat,
		Status:   503,
		Denied:   true,
		Reason:   "paused",
	})
	f.activity.Record(activity.Record{
		At:       f.now.Add(-10 * time.Minute),
		UserID:   "charlie_denied_only",
		UserName: "CharlieDeniedOnly",
		ClientID: "charlie_canary_client",
		Model:    "m1",
		Kind:     activity.KindChat,
		Status:   503,
		Denied:   true,
		Reason:   "reservation",
	})

	// Admin usage report includes everything.
	var adminRep api.UsageReport
	require.NoError(t, json.Unmarshal(
		f.do(t, http.MethodGet, "/api/v1/usage?range=24h&group_by=client", "", http.StatusOK),
		&adminRep,
	))
	require.Equal(t, int64(2), adminRep.Summary.Requests)
	require.Equal(t, int64(3), adminRep.Summary.Denied)
	require.Equal(t, int64(1400), adminRep.Summary.InputTokens)
	require.Len(t, adminRep.Denials, 3)

	// Shared usage report without user must redact all private fields and canaries (fail-closed).
	sharedRaw := f.do(t, http.MethodGet, "/api/v1/shared/usage?range=24h", "", http.StatusOK)
	sharedStr := string(sharedRaw)
	for _, canary := range []string{
		"alice_canary_client",
		"bob_canary_client",
		"charlie_canary_client",
		"charlie_denied_only",
		"CharlieDeniedOnly",
		canaryPause,
		"alice_canary_denial",
		exactTS.Format(time.RFC3339Nano),
	} {
		require.NotContains(t, sharedStr, canary)
	}

	var decoded any
	require.NoError(t, json.Unmarshal(sharedRaw, &decoded))
	forbiddenKeys := []string{
		"client",
		"pause",
		"denied",
		"denial",
		"reason",
		"errors",
		"upstream",
		"cost",
		"price",
		"usd",
		"eur",
		"kwh",
	}
	assertNoForbiddenKeys(t, decoded, forbiddenKeys, "$")
	tsMap, ok := decoded.(map[string]any)["timeseries"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, tsMap, "series")

	// With ?user=bob, self contains only bob's own rejection code and never alice's name or client names.
	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":"m1","member_enabled":true}`, http.StatusNoContent)
	var selfRep api.SharedUsageReport
	selfRaw := f.do(t, http.MethodGet, "/api/v1/shared/usage?range=24h&user=bob", "", http.StatusOK)
	require.NotContains(t, string(selfRaw), "alice_canary_denial")
	require.NotContains(t, string(selfRaw), "bob_canary_client")
	require.NotContains(t, string(selfRaw), canaryPause)
	require.NotContains(t, string(selfRaw), `"Alice"`)
	require.NotContains(t, string(selfRaw), `"alice"`)
	require.NoError(t, json.Unmarshal(selfRaw, &selfRep))
	require.NotNil(t, selfRep.Self)
	require.Equal(t, "bob", selfRep.Self.User)
	require.Len(t, selfRep.Self.Rejections, 1)
	require.Equal(t, "paused", selfRep.Self.Rejections[0].Code)

	// Leaderboard anonymizes peers (peer_N / User #N) and marks Bob with is_self.
	var sawAnonAlice, sawSelfBob bool
	for _, entry := range selfRep.Leaderboard {
		if entry.IsSelf != nil && *entry.IsSelf {
			require.Equal(t, "bob", entry.User)
			sawSelfBob = true
		} else {
			require.True(t, strings.HasPrefix(entry.User, "peer_"), "expected peer_ prefix, got %q", entry.User)
			require.True(
				t,
				strings.HasPrefix(entry.UserName, "User #"),
				"expected User # prefix, got %q",
				entry.UserName,
			)
			require.NotNil(t, entry.CacheHitRate)
			sawAnonAlice = true
		}
	}
	require.True(t, sawAnonAlice)
	require.True(t, sawSelfBob)
}

func assertNoForbiddenKeys(t *testing.T, v any, forbidden []string, path string) {
	t.Helper()
	switch cur := v.(type) {
	case map[string]any:
		for k, child := range cur {
			lower := strings.ToLower(k)
			for _, bad := range forbidden {
				require.NotContains(t, lower, bad, "forbidden key %q at %s.%s", k, path, k)
			}
			assertNoForbiddenKeys(t, child, forbidden, path+"."+k)
		}
	case []any:
		for i, child := range cur {
			assertNoForbiddenKeys(t, child, forbidden, fmt.Sprintf("%s[%d]", path, i))
		}
	}
}

func FuzzActivityAPI(f *testing.F) {
	f.Add("result=denied&limit=10")
	f.Add("sort=duration_desc&before=2&after=1")
	f.Add("since=not-a-time")
	f.Add("unknown=1")

	f.Fuzz(func(t *testing.T, query string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/activity?"+query, nil)
		if err != nil {
			return
		}

		fix := newAPIFixture(t)
		rec := httptest.NewRecorder()
		fix.h.ServeHTTP(rec, req)
	})
}

func findUser(t *testing.T, st api.Status, id string) api.User {
	t.Helper()

	for _, u := range st.Users {
		if u.Id == id {
			return u
		}
	}

	t.Fatalf("user %q not in status", id)

	return api.User{}
}

func TestControlAPIBodyTooLarge(t *testing.T) {
	f := newAPIFixture(t)
	huge := `{"user":"alice","reason":"` + strings.Repeat("x", 70<<10) + `"}`
	rec := doAPI(t, f.h, http.MethodPut, "/api/v1/reservation", huge)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"request_too_large"`)
}

func TestControlAPIUserModelAccess(t *testing.T) {
	f := newAPIFixture(t)
	f.eng.UpdateDiscoveredModels([]string{"m1", "m2"})

	// Set explicit allow and deny rules.
	f.do(
		t,
		http.MethodPatch,
		"/api/v1/models/access",
		`{"rules":[{"user":"bob","model":"m1","access":"allow"},{"user":"bob","model":"m2","access":"deny"}]}`,
		http.StatusNoContent,
	)

	var st api.Status
	require.NoError(t, json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/status", "", http.StatusOK), &st))
	require.Len(t, st.UserModelAccess, 2)
	require.True(t, f.eng.IsModelAllowedForUser("bob", "m1"))
	require.False(t, f.eng.IsModelAllowedForUser("bob", "m2"))

	// Unknown user returns 404.
	f.do(
		t,
		http.MethodPatch,
		"/api/v1/models/access",
		`{"rules":[{"user":"nobody","model":"m1","access":"allow"}]}`,
		http.StatusNotFound,
	)

	// Invalid access returns 400.
	f.do(
		t,
		http.MethodPatch,
		"/api/v1/models/access",
		`{"rules":[{"user":"bob","model":"m1","access":"bogus"}]}`,
		http.StatusBadRequest,
	)

	// Global update without clear_overrides preserves bob's override.
	f.do(t, http.MethodPatch, "/api/v1/models", `{"model":"m1","member_enabled":false}`, http.StatusNoContent)
	require.True(t, f.eng.IsModelAllowedForUser("bob", "m1"))

	// Global update with clear_overrides removes bob's override.
	f.do(
		t,
		http.MethodPatch,
		"/api/v1/models",
		`{"model":"m1","member_enabled":false,"clear_overrides":true}`,
		http.StatusNoContent,
	)
	require.False(t, f.eng.IsModelAllowedForUser("bob", "m1"))
}

func TestControlAPIActivityPortalViewRedaction(t *testing.T) {
	f := newAPIFixture(t)

	autoRes := f.activity.Record(activity.Record{
		Upstream:     "studio",
		Listener:     activity.ListenerProxy,
		UserID:       "bob",
		UserName:     "Bob",
		ClientID:     "bob_cli",
		Model:        "m1",
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       503,
		Denied:       true,
		Reason:       "auto_reserve",
		ReasonDetail: "Server is currently in use by Alice (auto-reserved)",
	})
	manualRes := f.activity.Record(activity.Record{
		Upstream:     "studio",
		Listener:     activity.ListenerProxy,
		UserID:       "bob",
		UserName:     "Bob",
		ClientID:     "bob_cli",
		Model:        "m1",
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       503,
		Denied:       true,
		Reason:       "reservation",
		ReasonDetail: "Reserved by Alice",
	})
	budgetDenied := f.activity.Record(activity.Record{
		Upstream:     "studio",
		Listener:     activity.ListenerProxy,
		UserID:       "bob",
		UserName:     "Bob",
		ClientID:     "bob_cli",
		Model:        "m1",
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       429,
		Denied:       true,
		Reason:       "budget_exceeded",
		ReasonDetail: "Rolling active-time budget reached",
	})
	adminRes := f.activity.Record(activity.Record{
		Upstream:     "studio",
		Listener:     activity.ListenerProxy,
		UserID:       "alice",
		UserName:     "Alice",
		ClientID:     "alice_cli",
		Model:        "m1",
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       503,
		Denied:       true,
		Reason:       "reservation",
		ReasonDetail: "Reserved by Bob",
	})

	// Default admin view keeps reason_detail and non-zero capacity.
	var adminPage api.ActivityPage
	adminBody := f.do(t, http.MethodGet, "/api/v1/activity?user=bob", "", http.StatusOK)
	require.NoError(t, json.Unmarshal(adminBody, &adminPage))
	require.Contains(t, string(adminBody), "Alice")
	require.Positive(t, adminPage.Capacity)
	require.Equal(t, 4, adminPage.Total)

	var adminDetail api.ActivityEvent
	adminDetailBody := f.do(t, http.MethodGet, fmt.Sprintf("/api/v1/activity/%d", autoRes.ID), "", http.StatusOK)
	require.NoError(t, json.Unmarshal(adminDetailBody, &adminDetail))
	require.NotNil(t, adminDetail.ReasonDetail)
	require.Contains(t, *adminDetail.ReasonDetail, "Alice")

	// Member preview with portal_view=true omits reservation holder detail, keeps other reasons, and scopes summary.
	var portalPage api.ActivityPage
	portalBody := f.do(t, http.MethodGet, "/api/v1/activity?user=bob&portal_view=true", "", http.StatusOK)
	require.NoError(t, json.Unmarshal(portalBody, &portalPage))
	require.NotContains(t, string(portalBody), "Alice")
	require.Equal(t, 0, portalPage.Capacity)
	require.Equal(t, 3, portalPage.Total)
	for _, ev := range portalPage.Events {
		require.NotNil(t, ev.Reason)
		switch *ev.Reason {
		case "auto_reserve", "reservation":
			require.Nil(t, ev.ReasonDetail)
		case "budget_exceeded":
			require.NotNil(t, ev.ReasonDetail)
			require.Equal(t, "Rolling active-time budget reached", *ev.ReasonDetail)
		}
	}

	var portalAuto api.ActivityEvent
	portalAutoBody := f.do(
		t,
		http.MethodGet,
		fmt.Sprintf("/api/v1/activity/%d?portal_view=true", autoRes.ID),
		"",
		http.StatusOK,
	)
	require.NoError(t, json.Unmarshal(portalAutoBody, &portalAuto))
	require.Nil(t, portalAuto.ReasonDetail)
	require.NotContains(t, string(portalAutoBody), "Alice")

	var portalManual api.ActivityEvent
	require.NoError(
		t,
		json.Unmarshal(
			f.do(
				t,
				http.MethodGet,
				fmt.Sprintf("/api/v1/activity/%d?portal_view=true", manualRes.ID),
				"",
				http.StatusOK,
			),
			&portalManual,
		),
	)
	require.Nil(t, portalManual.ReasonDetail)

	var portalBudget api.ActivityEvent
	require.NoError(
		t,
		json.Unmarshal(
			f.do(
				t,
				http.MethodGet,
				fmt.Sprintf("/api/v1/activity/%d?portal_view=true", budgetDenied.ID),
				"",
				http.StatusOK,
			),
			&portalBudget,
		),
	)
	require.NotNil(t, portalBudget.ReasonDetail)
	require.Equal(t, "Rolling active-time budget reached", *portalBudget.ReasonDetail)

	// Admin user keeps reason_detail even with portal_view=true.
	var alicePage api.ActivityPage
	require.NoError(
		t,
		json.Unmarshal(
			f.do(t, http.MethodGet, "/api/v1/activity?user=alice&portal_view=true", "", http.StatusOK),
			&alicePage,
		),
	)
	require.Len(t, alicePage.Events, 1)
	require.NotNil(t, alicePage.Events[0].ReasonDetail)
	require.Equal(t, "Reserved by Bob", *alicePage.Events[0].ReasonDetail)

	var aliceDetail api.ActivityEvent
	require.NoError(
		t,
		json.Unmarshal(
			f.do(
				t,
				http.MethodGet,
				fmt.Sprintf("/api/v1/activity/%d?portal_view=true", adminRes.ID),
				"",
				http.StatusOK,
			),
			&aliceDetail,
		),
	)
	require.NotNil(t, aliceDetail.ReasonDetail)
	require.Equal(t, "Reserved by Bob", *aliceDetail.ReasonDetail)
}
