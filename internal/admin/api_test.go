package admin_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	h        http.Handler
	logs     *bytes.Buffer
	now      time.Time
}

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()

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

	f := &apiFixture{logs: &bytes.Buffer{}, now: time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)}

	eng, err := policy.New(cfg, "", func() time.Time { return f.now })
	require.NoError(t, err)

	eng.UpdateDiscoveredModels([]string{"m1", "org/m2"})

	actStore := activity.NewStore(100, func() time.Time { return f.now })
	srv, err := admin.New(eng, &fakeRefresher{eng: eng, models: []string{"m1", "org/m2"}}, nil, actStore,
		slog.New(slog.NewTextHandler(f.logs, nil)))
	require.NoError(t, err)

	f.eng = eng
	f.activity = actStore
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
	require.Equal(t, api.Paused, bob.Access)
	require.Equal(t, f.now.Add(2*time.Hour).Unix(), bob.Pause.Until.Unix())
	require.Equal(t, "too many requests", *bob.Pause.Reason)

	// A body-less pause is indefinite.
	f.do(t, http.MethodPut, "/api/v1/users/bob/pause", "", http.StatusNoContent)
	bob = findUser(t, f.status(t), "bob")
	require.Equal(t, api.Paused, bob.Access)
	require.Nil(t, bob.Pause.Until)

	f.do(t, http.MethodDelete, "/api/v1/users/bob/pause", "", http.StatusNoContent)
	f.do(t, http.MethodDelete, "/api/v1/users/nobody/pause", "", http.StatusNotFound)
	bob = findUser(t, f.status(t), "bob")
	require.Equal(t, api.Allowed, bob.Access)
	require.Nil(t, bob.Pause)

	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{}`, http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":false,"cooldown":"5m"}`,
		http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":true,"cooldown":"-5m"}`,
		http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":true,"cooldown":"90m"}`,
		http.StatusNoContent)

	bob = findUser(t, f.status(t), "bob")
	require.True(t, bob.AutoReserve.Enabled)
	require.Equal(t, "90m", *bob.AutoReserve.Cooldown)

	// Without a cooldown the configured default applies.
	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":true}`, http.StatusNoContent)
	require.Equal(t, "10m", *findUser(t, f.status(t), "bob").AutoReserve.Cooldown)

	f.do(t, http.MethodPut, "/api/v1/users/bob/auto-reserve", `{"enabled":false}`, http.StatusNoContent)
	require.False(t, findUser(t, f.status(t), "bob").AutoReserve.Enabled)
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
	require.Equal(t, api.HoldingAutoReserve, findUser(t, st, "alice").Access)
	require.Equal(t, api.Waiting, findUser(t, st, "bob").Access)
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
	require.Equal(t, []api.Model{{Id: "m1"}, {Id: "org/m2", MemberEnabled: true}}, st.Models)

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
	require.Equal(t, "dev", st.Version)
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

	f.activity.Record(
		activity.Record{UserID: "bob", Model: "m1", Status: 200, Duration: 1234567 * time.Microsecond},
	)
	f.activity.Record(
		activity.Record{UserID: "bob", Model: "m1", Status: 503, Denied: true, Reason: "reservation"},
	)
	f.activity.Record(activity.Record{UserID: "alice", Model: "m1", Status: 200})

	var st api.Status
	require.NoError(t, json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/status?denied=true", "", http.StatusOK), &st))
	require.Equal(t, 3, st.Activity.Total)
	require.Equal(t, 1, st.Activity.Denied)
	require.Equal(t, 1, st.Activity.Matched)
	require.Equal(t, "reservation", *st.Activity.Events[0].Reason)

	require.NoError(
		t,
		json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/status?denied=false&limit=1", "", http.StatusOK), &st),
	)
	require.Equal(t, 2, st.Activity.Matched)
	require.Len(t, st.Activity.Events, 1)

	require.NoError(t, json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/status", "", http.StatusOK), &st))
	require.Len(t, st.Activity.Events, 3)
	durations := []string{}
	for _, ev := range st.Activity.Events {
		if ev.Duration != nil {
			durations = append(durations, *ev.Duration)
		}
	}
	require.Equal(t, []string{"1.235s"}, durations)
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
