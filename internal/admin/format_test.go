package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestReservationBannerFormatting(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 13, 22, 25, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{
		"admin": {Name: "Admin", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"admin_cli": {User: "admin", Key: "k1"},
		"bob_web":   {User: "bob", Key: "k2"},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}

	srv, err := admin.New(eng, nil, nil, nil)
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}

	h := srv.Handler()

	// Timed 8h reservation.
	form := url.Values{"user": {"bob"}, "duration": {"8h"}}
	req := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		"/reserve",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if strings.Contains(body, "((") || strings.Contains(body, "))") || strings.Contains(body, "8h0m0s") {
		t.Fatalf("unexpected nested parens or raw duration in body")
	}
	if !strings.Contains(body, "Exclusively reserved for Bob until ") || !strings.Contains(body, "(in 8h).") {
		t.Fatalf("missing clean timed reservation banner in body")
	}
	if !strings.Contains(body, "Available at ") {
		t.Fatalf("missing clean Available at text in body")
	}

	// Indefinite reservation.
	form = url.Values{"user": {"bob"}, "duration": {"indef"}}
	req = httptest.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		"/reserve",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if !strings.Contains(rec.Body.String(), "Exclusively reserved for Bob indefinitely.") {
		t.Fatalf("missing clean indefinite reservation banner")
	}
}
