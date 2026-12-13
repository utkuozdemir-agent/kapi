package admin

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/utkuozdemir/kapi/internal/policy"
)

//go:embed page.html static/htmx.min.js
var assets embed.FS

const lazyRefreshCooldown = 30 * time.Second

// ModelRefresher refreshes the discovered model catalog from the upstream server.
type ModelRefresher interface {
	RefreshModels(ctx context.Context) ([]string, error)
}

// Server serves the loginless control UI, Prometheus /metrics, and /healthz on --admin-listen.
type Server struct {
	engine      *policy.Engine
	refresher   ModelRefresher
	gatherer    prometheus.Gatherer
	logger      *slog.Logger
	tmpl        *template.Template
	refreshMu   sync.Mutex
	lastRefresh time.Time
}

// New constructs an admin Server.
func New(
	engine *policy.Engine,
	refresher ModelRefresher,
	gatherer prometheus.Gatherer,
	logger *slog.Logger,
) (*Server, error) {
	tmpl, err := template.ParseFS(assets, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse admin template: %w", err)
	}

	if logger == nil {
		logger = slog.Default()
	}

	return &Server{
		engine:    engine,
		refresher: refresher,
		gatherer:  gatherer,
		logger:    logger,
		tmpl:      tmpl,
	}, nil
}

type statusTrackWriter struct {
	http.ResponseWriter

	wroteHeader bool
}

func (w *statusTrackWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusTrackWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true

	return w.ResponseWriter.Write(p)
}

func (w *statusTrackWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Handler returns the HTTP handler for --admin-listen, protected by CrossOriginProtection.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})

	if s.gatherer != nil {
		mux.Handle("GET /metrics", promhttp.HandlerFor(s.gatherer, promhttp.HandlerOpts{}))
	}

	mux.HandleFunc("GET /{$}", s.handlePage)
	mux.HandleFunc("GET /status", s.handleStatus)
	mux.HandleFunc("POST /reserve", s.handleReserve)
	mux.HandleFunc("POST /reservation/cancel", s.handleCancelReservation)
	mux.HandleFunc("POST /streams/abort", s.handleAbortStreams)
	mux.HandleFunc("POST /user/pause", s.handleUserPause)
	mux.HandleFunc("POST /user/auto-reserve", s.handleUserAutoReserve)
	mux.HandleFunc("POST /model/toggle", s.handleModelToggle)
	mux.HandleFunc("POST /models/refresh", s.handleRefreshModels)
	mux.Handle("GET /static/", http.FileServerFS(assets))

	protected := http.NewCrossOriginProtection().Handler(mux)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &statusTrackWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec)
				}

				s.logger.Error("panic recovered in admin handler",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)

				if !tw.wroteHeader {
					http.Error(tw, "internal server error", http.StatusInternalServerError)
				}
			}
		}()

		protected.ServeHTTP(tw, r)
	})
}

type flash struct {
	Text string
	Err  bool
}

type userView struct {
	ID                 string
	Name               string
	Role               string
	BadgeTone          string
	BadgeText          string
	UntilText          string
	ActiveText         string
	ReservePreset      string
	PausePreset        string
	HasAutoReserve     bool
	AutoReserveEnabled bool
}

type modelView struct {
	ID      string
	Enabled bool
}

type viewData struct {
	Flash               flash
	ReservationState    int
	ReservationHolder   string
	BannerDetail        string
	AutoReserveCooldown string
	TotalActiveInFlight int
	Users               []userView
	Models              []modelView
}

func formatCooldown(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}

	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}

	return d.String()
}

func (s *Server) buildView(f flash) viewData {
	snap := s.engine.Snapshot()
	cooldownStr := formatCooldown(snap.AutoReserveCooldown)
	data := viewData{
		Flash:               f,
		ReservationState:    int(snap.ReservationState),
		ReservationHolder:   snap.ReservationHolder,
		AutoReserveCooldown: cooldownStr,
		TotalActiveInFlight: snap.TotalActiveInFlight,
	}

	switch snap.ReservationState {
	case policy.ReservationOpen:
		data.BannerDetail = "All allowed users can run inference."
	case policy.ReservationAutoReserve:
		if snap.AutoReserveActive {
			data.BannerDetail = fmt.Sprintf(
				"In use by %s, releases %s after last request.",
				snap.ReservationHolder,
				cooldownStr,
			)
		} else {
			data.BannerDetail = fmt.Sprintf(
				"Auto-reserved for %s until %s.",
				snap.ReservationHolder,
				formatUnix(snap.ReservationUntil, snap.Now),
			)
		}
	case policy.ReservationManual:
		data.BannerDetail = fmt.Sprintf(
			"Exclusively reserved for %s (%s).",
			snap.ReservationHolder,
			formatUnix(snap.ReservationUntil, snap.Now),
		)
	}

	for _, u := range snap.Users {
		reservePreset := "off"
		if snap.ReservationState == policy.ReservationManual && snap.ReservationHolderID == u.ID {
			reservePreset = snap.ReservationPreset
			if reservePreset == "" {
				reservePreset = "indef"
			}
		}

		pausePreset := "off"
		if u.PausePreset != "" {
			pausePreset = u.PausePreset
		}

		uv := userView{
			ID:                 u.ID,
			Name:               u.Name,
			Role:               string(u.Role),
			ReservePreset:      reservePreset,
			PausePreset:        pausePreset,
			HasAutoReserve:     u.HasAutoReserve,
			AutoReserveEnabled: u.AutoReserveEnabled,
		}

		switch u.AccessState {
		case policy.AccessAllowed:
			uv.BadgeTone, uv.BadgeText = "ok", "ALLOWED"
		case policy.AccessHoldingReservation:
			uv.BadgeTone, uv.BadgeText = "info", "RESERVED"
		case policy.AccessHoldingAutoReserve:
			uv.BadgeTone, uv.BadgeText = "info", "AUTO-RESERVED"
		case policy.AccessDeniedReservation, policy.AccessDeniedAutoReserve:
			uv.BadgeTone, uv.BadgeText = "muted", "WAITING · "+snap.ReservationHolder
		case policy.AccessDeniedBlocked:
			if u.PauseUntil != nil {
				uv.BadgeTone, uv.BadgeText = "warn", "PAUSED"
			} else {
				uv.BadgeTone, uv.BadgeText = "muted", "BLOCKED"
			}
		}

		if u.AvailableAt == -1 {
			uv.UntilText = "Unavailable indefinitely"
		} else if u.AvailableAt > 0 {
			uv.UntilText = "Available " + formatUnix(u.AvailableAt, snap.Now)
		}

		if len(u.ActiveModels) > 0 {
			uv.ActiveText = "Active: " + strings.Join(u.ActiveModels, ", ")
		}

		data.Users = append(data.Users, uv)
	}

	for _, m := range snap.DiscoveredModels {
		data.Models = append(data.Models, modelView{
			ID:      m,
			Enabled: snap.ModelMemberEnabled[m],
		})
	}

	return data
}

func formatUnix(ts int64, now time.Time) string {
	if ts < 0 {
		return "indefinite"
	}

	if ts == 0 {
		return "now"
	}

	t := time.Unix(ts, 0)
	rem := time.Until(t)
	if !now.IsZero() {
		rem = t.Sub(now)
	}

	if rem < time.Minute {
		return t.Local().Format("15:04")
	}

	return fmt.Sprintf("in %s (%s)", rem.Round(time.Minute), t.Local().Format("15:04"))
}

func (s *Server) maybeLazyRefresh(ctx context.Context) {
	if s.refresher == nil || len(s.engine.Snapshot().DiscoveredModels) > 0 {
		return
	}

	s.refreshMu.Lock()
	if time.Since(s.lastRefresh) < lazyRefreshCooldown {
		s.refreshMu.Unlock()

		return
	}

	s.lastRefresh = time.Now()
	s.refreshMu.Unlock()

	refreshCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if _, err := s.refresher.RefreshModels(refreshCtx); err != nil {
		s.logger.Warn("lazy model refresh failed", "error", err)
	}
}

func (s *Server) render(w http.ResponseWriter, name string, f flash) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if err := s.tmpl.ExecuteTemplate(w, name, s.buildView(f)); err != nil {
		s.logger.Error("render admin template failed", "template", name, "error", err)
	}
}

func (s *Server) handlePage(w http.ResponseWriter, r *http.Request) {
	s.maybeLazyRefresh(r.Context())
	s.render(w, "page", flash{})
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	s.render(w, "status", flash{})
}

func (s *Server) handleReserve(w http.ResponseWriter, r *http.Request) {
	userID := r.FormValue("user")
	durStr := r.FormValue("duration")

	if durStr == "off" {
		if err := s.engine.CancelReservation(); err != nil {
			s.logger.Warn("admin action failed", "action", "reserve_off", "error", err)
			s.render(w, "main", flash{Text: err.Error(), Err: true})

			return
		}

		s.render(w, "main", flash{Text: "Reservation cleared"})

		return
	}

	var dur time.Duration
	if durStr != "indef" {
		var err error
		dur, err = time.ParseDuration(durStr)
		if err != nil || dur <= 0 {
			s.render(w, "main", flash{Text: "Invalid duration", Err: true})

			return
		}
	}

	if err := s.engine.SetReservation(userID, dur); err != nil {
		s.logger.Warn("admin action failed", "action", "reserve", "user", userID, "error", err)
		s.render(w, "main", flash{Text: err.Error(), Err: true})

		return
	}

	s.render(w, "main", flash{Text: "Reservation updated"})
}

func (s *Server) handleCancelReservation(w http.ResponseWriter, _ *http.Request) {
	if err := s.engine.CancelReservation(); err != nil {
		s.logger.Warn("admin action failed", "action", "cancel_reservation", "error", err)
		s.render(w, "main", flash{Text: err.Error(), Err: true})

		return
	}

	s.render(w, "main", flash{Text: "Reservation canceled"})
}

func (s *Server) handleAbortStreams(w http.ResponseWriter, _ *http.Request) {
	snap := s.engine.Snapshot()
	exclude := ""
	if snap.ReservationState != policy.ReservationOpen {
		exclude = snap.ReservationHolderID
	}

	n := s.engine.AbortActiveStreams(exclude)
	s.render(w, "main", flash{Text: fmt.Sprintf("Aborted %d active request(s)", n)})
}

func (s *Server) handleUserPause(w http.ResponseWriter, r *http.Request) {
	userID := r.FormValue("user")
	durStr := r.FormValue("duration")

	var (
		dur time.Duration
		msg string
	)
	switch durStr {
	case "off":
		msg = "Access resumed"
	case "indef":
		msg = "User blocked indefinitely"
	default:
		var err error
		dur, err = time.ParseDuration(durStr)
		if err != nil || dur <= 0 {
			s.render(w, "main", flash{Text: "Invalid pause duration", Err: true})

			return
		}

		msg = "Paused for " + durStr
	}

	if err := s.engine.SetUserPause(userID, dur, durStr); err != nil {
		s.logger.Warn("admin action failed", "action", "user_pause", "user", userID, "error", err)
		s.render(w, "main", flash{Text: err.Error(), Err: true})

		return
	}

	s.render(w, "main", flash{Text: msg})
}

func (s *Server) handleUserAutoReserve(w http.ResponseWriter, r *http.Request) {
	userID := r.FormValue("user")
	enabled, err := strconv.ParseBool(r.FormValue("enabled"))
	if err != nil {
		s.render(w, "main", flash{Text: "Invalid enabled value", Err: true})

		return
	}

	if err := s.engine.SetUserAutoReserve(userID, enabled); err != nil {
		s.logger.Warn("admin action failed", "action", "user_auto_reserve", "user", userID, "error", err)
		s.render(w, "main", flash{Text: err.Error(), Err: true})

		return
	}

	s.render(w, "main", flash{Text: "Auto-Reserve updated"})
}

func (s *Server) handleModelToggle(w http.ResponseWriter, r *http.Request) {
	model := r.FormValue("model")
	enabled, err := strconv.ParseBool(r.FormValue("enabled"))
	if err != nil {
		s.render(w, "main", flash{Text: "Invalid enabled value", Err: true})

		return
	}

	if err := s.engine.SetModelMemberEnabled(model, enabled); err != nil {
		s.logger.Warn("admin action failed", "action", "model_toggle", "model", model, "error", err)
		s.render(w, "main", flash{Text: err.Error(), Err: true})

		return
	}

	s.render(w, "main", flash{Text: "Model access updated"})
}

func (s *Server) handleRefreshModels(w http.ResponseWriter, r *http.Request) {
	if s.refresher == nil {
		s.render(w, "main", flash{Text: "Model refresh unavailable", Err: true})

		return
	}

	ids, err := s.refresher.RefreshModels(r.Context())
	if err != nil {
		s.logger.Warn("admin action failed", "action", "refresh_models", "error", err)
		s.render(w, "main", flash{Text: "Failed to refresh models: " + err.Error(), Err: true})

		return
	}

	s.render(w, "main", flash{Text: fmt.Sprintf("Synced %d model(s)", len(ids))})
}
