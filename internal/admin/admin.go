package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

//go:embed page.html static/htmx.min.js static/idiomorph-ext.min.js static/logo.png static/favicon-32.png static/apple-touch-icon.png
var assets embed.FS

const (
	lazyRefreshCooldown  = 30 * time.Second
	defaultActivityLimit = 20
	activityPageStep     = 20
	maxActivityLimit     = 10000
	filterShowThreshold  = 6
)

// ModelRefresher refreshes the discovered model catalog from the upstream server.
type ModelRefresher interface {
	RefreshModels(ctx context.Context) ([]string, error)
}

// Meta holds optional display metadata shown in the admin UI header and footer.
type Meta struct {
	Version          string
	UpstreamName     string
	UpstreamType     string
	UpstreamURL      string
	DashboardURL     string
	ProxyURL         string
	ModelURLTemplate string
	Models           map[string]config.ModelConfig
	Config           *config.Config
}

// Server serves the loginless control UI, Prometheus /metrics, and /healthz on --admin-listen.
type Server struct {
	engine      *policy.Engine
	refresher   ModelRefresher
	gatherer    prometheus.Gatherer
	activity    *activity.Store
	logger      *slog.Logger
	tmpl        *template.Template
	api         http.Handler
	meta        Meta
	refreshMu   sync.Mutex
	lastRefresh time.Time
}

// SetMeta configures optional display metadata (version, links) for the admin UI.
func (s *Server) SetMeta(m Meta) {
	s.meta = m
}

// New constructs an admin Server.
func New(
	engine *policy.Engine,
	refresher ModelRefresher,
	gatherer prometheus.Gatherer,
	store *activity.Store,
	logger *slog.Logger,
) (*Server, error) {
	tmpl, err := template.New("").Funcs(template.FuncMap{"body": jsonBody}).ParseFS(assets, "page.html")
	if err != nil {
		return nil, fmt.Errorf("parse admin template: %w", err)
	}

	if logger == nil {
		logger = slog.Default()
	}

	s := &Server{
		engine:    engine,
		refresher: refresher,
		gatherer:  gatherer,
		activity:  store,
		logger:    logger,
		tmpl:      tmpl,
	}

	if s.api, err = s.apiHandler(); err != nil {
		return nil, err
	}

	return s, nil
}

// jsonBody builds the JSON request body of a UI button from key and value pairs.
func jsonBody(pairs ...any) (string, error) {
	if len(pairs)%2 != 0 {
		return "", errors.New("body needs key and value pairs")
	}

	m := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			return "", fmt.Errorf("body key %v is not a string", pairs[i])
		}

		m[key] = pairs[i+1]
	}

	b, err := json.Marshal(m)

	return string(b), err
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
	mux.Handle(apiPrefix+"/", s.api)
	mux.Handle("GET /static/", http.FileServerFS(assets))
	mux.HandleFunc("GET /apple-touch-icon.png", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "static/apple-touch-icon.png")
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "static/favicon-32.png")
	})

	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusForbidden, "cross-origin request rejected")
	}))

	protected := cop.Handler(mux)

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
					writeError(tw, r, http.StatusInternalServerError, "internal server error")
				}
			}
		}()

		protected.ServeHTTP(tw, r)
	})
}

// writeError answers with the Control API's JSON error shape under /api/v1, and with plain text elsewhere.
func writeError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if isAPIPath(r.URL.Path) {
		writeAPIError(w, status, codeForStatus(status), msg)

		return
	}

	http.Error(w, msg, status)
}

type clientView struct {
	ID          string
	AutoReserve bool
}

type userView struct {
	ID                         string
	Name                       string
	Role                       string
	BadgeTone                  string
	BadgeText                  string
	UntilText                  string
	ActiveText                 string
	ReservePreset              string
	IsReservationHolder        bool
	PausePreset                string
	PauseReason                string
	HasClientAutoReserveSubset bool
	AutoReserveEnabled         bool
	AutoReservePreset          string
	AutoReserveClients         string
	Clients                    []clientView
	LastActiveUnix             int64
	LastActiveText             string
	SessionRequests            int64
	SessionTokensText          string
}

type modelView struct {
	ID           string
	URL          string
	Enabled      bool
	LastUsedUnix int64
	LastUsedText string
	HasOverall   bool
	OverallScore int
	OverallTone  string
	HasCoding    bool
	CodingScore  int
	CodingTone   string
	HasGeneral   bool
	GeneralScore int
	GeneralTone  string
	ScoreTooltip string
	Tags         []string
}

type activeReqView struct {
	ID            uint64
	UserName      string
	ClientID      string
	Model         string
	StartedAtUnix int64
	ElapsedText   string
}

type activityView struct {
	AtUnix       int64
	AgeText      string
	UserName     string
	ClientID     string
	Model        string
	Status       int
	Denied       bool
	Reason       string
	DurationText string
	TokensText   string
}

type viewData struct {
	Version               string
	UpstreamName          string
	UpstreamType          string
	UpstreamTypeLabel     string
	UpstreamURL           string
	UpstreamHealthy       bool
	UpstreamChecked       bool
	UpstreamError         string
	UpstreamModelCount    int
	DashboardURL          string
	ProxyURL              string
	Maintenance           bool
	MaintenanceReason     string
	ReservationState      int
	ReservationHolder     string
	ReservationReason     string
	ReservationCanExtend  bool
	ReservationStartAt    string
	BannerDetail          string
	AutoReserveCooldown   string
	TotalActiveInFlight   int
	CountedActiveInFlight int
	MaxConcurrentRequests int
	ActiveRequests        []activeReqView
	Users                 []userView
	Models                []modelView
	StaleModels           []string
	ActivityFilter        string
	ActivityLimit         int
	ActivityFilteredCount int
	HasMoreActivity       bool
	NextActivityLimit     int
	Activity              []activityView
	TotalActivityCount    int
	DeniedActivityCount   int
	ShowUserFilter        bool
	ShowModelFilter       bool
	IsPoll                bool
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

func parseActivityLimit(raw string) int {
	if raw == "" {
		return defaultActivityLimit
	}

	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultActivityLimit
	}

	return min(n, maxActivityLimit)
}

func (s *Server) buildView(activityFilter string, activityLimit int, isPoll bool) viewData {
	if activityFilter != "denied" {
		activityFilter = "all"
	}

	if activityLimit <= 0 {
		activityLimit = defaultActivityLimit
	}

	snap := s.engine.Snapshot()
	cooldownStr := formatCooldown(snap.AutoReserveCooldown)
	ver := s.meta.Version
	if ver == "" {
		ver = "dev"
	}

	data := viewData{
		Version:               ver,
		UpstreamName:          s.meta.UpstreamName,
		UpstreamType:          s.meta.UpstreamType,
		UpstreamTypeLabel:     upstreamTypeLabel(s.meta.UpstreamType),
		UpstreamURL:           s.meta.UpstreamURL,
		UpstreamHealthy:       snap.Upstream.Healthy,
		UpstreamChecked:       !snap.Upstream.LastCheck.IsZero(),
		UpstreamError:         snap.Upstream.LastError,
		UpstreamModelCount:    snap.Upstream.ModelCount,
		DashboardURL:          s.meta.DashboardURL,
		ProxyURL:              s.meta.ProxyURL,
		Maintenance:           snap.Maintenance,
		MaintenanceReason:     snap.MaintenanceReason,
		ReservationState:      int(snap.ReservationState),
		ReservationHolder:     snap.ReservationHolder,
		ReservationReason:     snap.ReservationReason,
		ReservationCanExtend:  snap.ReservationCanExtend,
		AutoReserveCooldown:   cooldownStr,
		TotalActiveInFlight:   snap.TotalActiveInFlight,
		CountedActiveInFlight: snap.CountedActiveInFlight,
		MaxConcurrentRequests: snap.MaxConcurrentRequests,
		StaleModels:           snap.StaleModels,
		ActivityFilter:        activityFilter,
		ActivityLimit:         activityLimit,
		IsPoll:                isPoll,
	}

	if !snap.ReservationStartAt.IsZero() {
		data.ReservationStartAt = snap.ReservationStartAt.Format(time.RFC3339Nano)
	}

	data.BannerDetail = formatBannerDetail(snap, cooldownStr)
	data.ActiveRequests = buildActiveReqViews(snap)
	data.Users = buildUserViews(snap)
	data.Models = buildModelViews(snap, s.meta.Models, s.meta.ModelURLTemplate)
	data.ShowUserFilter = len(data.Users) >= filterShowThreshold
	data.ShowModelFilter = len(data.Models) >= filterShowThreshold
	var recent []activity.Record
	if s.activity != nil {
		recent = s.activity.Recent()
	}

	data.Activity, data.TotalActivityCount, data.DeniedActivityCount, data.ActivityFilteredCount = buildActivityViews(
		recent,
		snap.Now,
		activityFilter,
		activityLimit,
	)
	data.HasMoreActivity = len(data.Activity) < data.ActivityFilteredCount
	data.NextActivityLimit = min(activityLimit+activityPageStep, maxActivityLimit)

	return data
}

func upstreamTypeLabel(t string) string {
	switch t {
	case "omlx":
		return "oMLX"
	case "ollama":
		return "Ollama"
	case "vllm":
		return "vLLM"
	case "llamacpp":
		return "llama.cpp"
	case "lmstudio":
		return "LM Studio"
	case "sglang":
		return "SGLang"
	case "generic":
		return "Upstream"
	default:
		return ""
	}
}

func formatBannerDetail(snap policy.Snapshot, cooldownStr string) string {
	if snap.Maintenance {
		if snap.TotalActiveInFlight > 0 {
			return fmt.Sprintf(
				"Draining: %d active request(s) still running. New requests receive HTTP 503.",
				snap.TotalActiveInFlight,
			)
		}

		return "Drained (0 active requests). Safe to restart upstream or swap models."
	}

	switch snap.ReservationState {
	case policy.ReservationOpen:
		return "All allowed users can run inference."
	case policy.ReservationAutoReserve:
		if snap.AutoReserveActive {
			cd := cooldownStr
			if snap.AutoReserveHolderCooldown > 0 {
				cd = formatCooldown(snap.AutoReserveHolderCooldown)
			}

			return fmt.Sprintf(
				"In use by %s, releases %s after last request.",
				snap.ReservationHolder,
				cd,
			)
		}

		return fmt.Sprintf(
			"Auto-reserved for %s until %s.",
			snap.ReservationHolder,
			formatClockWithRemaining(snap.ReservationUntil, snap.Now),
		)
	case policy.ReservationManual:
		if snap.ReservationUntil < 0 {
			return fmt.Sprintf("Exclusively reserved for %s indefinitely.", snap.ReservationHolder)
		}

		return fmt.Sprintf(
			"Exclusively reserved for %s until %s.",
			snap.ReservationHolder,
			formatClockWithRemaining(snap.ReservationUntil, snap.Now),
		)
	default:
		return ""
	}
}

func buildActiveReqViews(snap policy.Snapshot) []activeReqView {
	out := make([]activeReqView, 0, len(snap.ActiveRequestList))
	for _, r := range snap.ActiveRequestList {
		elapsed := max(snap.Now.Sub(r.StartedAt), 0)

		out = append(out, activeReqView{
			ID:            r.ID,
			UserName:      r.UserName,
			ClientID:      r.ClientID,
			Model:         r.Model,
			StartedAtUnix: r.StartedAt.Unix(),
			ElapsedText:   formatElapsed(elapsed),
		})
	}

	return out
}

func buildUserViews(snap policy.Snapshot) []userView {
	out := make([]userView, 0, len(snap.Users))
	for _, u := range snap.Users {
		isHolder := snap.ReservationState != policy.ReservationOpen && snap.ReservationHolderID == u.ID
		reservePreset := "off"
		if snap.ReservationState == policy.ReservationManual && snap.ReservationHolderID == u.ID {
			reservePreset = snap.ReservationPreset
			if reservePreset == "" && snap.ReservationUntil < 0 {
				reservePreset = "indef"
			}
		}

		pausePreset := "off"
		if u.PausePreset != "" {
			pausePreset = u.PausePreset
		}

		clients := make([]clientView, 0, len(u.Clients))
		var autoClients []string
		allClients := make([]string, 0, len(u.Clients))
		for _, c := range u.Clients {
			clients = append(clients, clientView{ID: c.ID, AutoReserve: c.AutoReserve})
			allClients = append(allClients, c.ID)
			if c.AutoReserve {
				autoClients = append(autoClients, c.ID)
			}
		}

		hasSubset := len(autoClients) > 0
		if !hasSubset {
			autoClients = allClients
		}

		autoClientsLabel := strings.Join(autoClients, ", ")
		if autoClientsLabel == "" {
			autoClientsLabel = u.Name
		}

		uv := userView{
			ID:                         u.ID,
			Name:                       u.Name,
			Role:                       string(u.Role),
			ReservePreset:              reservePreset,
			IsReservationHolder:        isHolder,
			PausePreset:                pausePreset,
			PauseReason:                u.PauseReason,
			HasClientAutoReserveSubset: hasSubset,
			AutoReserveEnabled:         u.AutoReserveEnabled,
			AutoReservePreset:          u.AutoReservePreset,
			AutoReserveClients:         autoClientsLabel,
			Clients:                    clients,
			SessionRequests:            u.SessionRequests,
			SessionTokensText:          formatTokens(u.SessionTokens),
		}

		if !u.LastActive.IsZero() {
			uv.LastActiveUnix = u.LastActive.Unix()
			uv.LastActiveText = formatAge(u.LastActive, snap.Now)
		}

		uv.BadgeTone, uv.BadgeText = userBadge(u.AccessState, snap.ReservationHolder)
		if snap.Maintenance {
			uv.BadgeTone = "fail"
			uv.BadgeText = "MAINTENANCE"
		}

		if u.AvailableAt == -1 {
			uv.UntilText = "Unavailable indefinitely"
		} else if u.AvailableAt > 0 {
			uv.UntilText = "Available at " + formatClockWithRemaining(u.AvailableAt, snap.Now)
		}

		if len(u.ActiveModels) > 0 {
			uv.ActiveText = "Active: " + strings.Join(u.ActiveModels, ", ")
		}

		out = append(out, uv)
	}

	return out
}

func userBadge(state policy.AccessState, holder string) (string, string) {
	switch state {
	case policy.AccessAllowed:
		return "ok", "ALLOWED"
	case policy.AccessHoldingReservation:
		return "info", "RESERVED"
	case policy.AccessHoldingAutoReserve:
		return "info", "AUTO-RESERVED"
	case policy.AccessDeniedReservation, policy.AccessDeniedAutoReserve:
		return "muted", "WAITING · " + holder
	case policy.AccessDeniedBlocked:
		return "warn", "PAUSED"
	case policy.AccessDeniedBlockedIndef:
		return "fail", "PAUSED"
	default:
		return "muted", "UNKNOWN"
	}
}

var hfRepoPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

func resolveModelURL(id, explicitURL, tmpl string) string {
	if u := strings.TrimSpace(explicitURL); u != "" {
		return u
	}

	if hfRepoPattern.MatchString(id) && !strings.Contains(id, "..") {
		return "https://huggingface.co/" + id
	}

	if tmpl != "" {
		esc := url.QueryEscape(id)
		candidate := strings.ReplaceAll(tmpl, "{{.ID}}", esc)
		candidate = strings.ReplaceAll(candidate, "{id}", esc)
		if parsed, err := url.Parse(candidate); err == nil &&
			(parsed.Scheme == "http" || parsed.Scheme == "https") &&
			parsed.Host != "" {
			return candidate
		}
	}

	return ""
}

func scoreTone(score int) string {
	switch {
	case score >= 80:
		return "ok"
	case score >= 65:
		return "info"
	case score >= 50:
		return "warn"
	default:
		return "muted"
	}
}

func buildScoreTooltip(sc config.ModelScores, rank, scoredTotal int) string {
	var parts []string
	if sc.Overall != nil {
		parts = append(parts, fmt.Sprintf("Overall %d/100", *sc.Overall))
	}

	if sc.Coding != nil {
		parts = append(parts, fmt.Sprintf("Coding %d/100", *sc.Coding))
	}

	if sc.General != nil {
		parts = append(parts, fmt.Sprintf("General %d/100", *sc.General))
	}

	if rank > 0 && scoredTotal >= 2 {
		parts = append(parts, fmt.Sprintf("Rank #%d of %d scored models", rank, scoredTotal))
	}

	if src := strings.TrimSpace(sc.Source); src != "" {
		parts = append(parts, "Source: "+src)
	}

	return strings.Join(parts, " · ")
}

func computeOverallRanks(discovered []string, models map[string]config.ModelConfig) (map[string]int, int) {
	if len(models) == 0 {
		return nil, 0
	}

	var scored []struct {
		id    string
		score int
	}
	for _, m := range discovered {
		if mc, ok := models[m]; ok && mc.Scores.Overall != nil {
			scored = append(scored, struct {
				id    string
				score int
			}{id: m, score: *mc.Scores.Overall})
		}
	}

	if len(scored) < 2 {
		return nil, len(scored)
	}

	ranks := make(map[string]int, len(scored))
	for _, cur := range scored {
		rank := 1
		for _, other := range scored {
			if other.score > cur.score {
				rank++
			}
		}

		ranks[cur.id] = rank
	}

	return ranks, len(scored)
}

func buildModelViews(
	snap policy.Snapshot,
	models map[string]config.ModelConfig,
	tmpl string,
) []modelView {
	ranks, scoredTotal := computeOverallRanks(snap.DiscoveredModels, models)

	out := make([]modelView, 0, len(snap.DiscoveredModels))
	for _, m := range snap.DiscoveredModels {
		mc := models[m]
		tags := make([]string, 0, len(mc.Tags))
		for _, raw := range mc.Tags {
			if t := strings.TrimSpace(raw); t != "" {
				tags = append(tags, t)
			}
		}

		mv := modelView{
			ID:      m,
			URL:     resolveModelURL(m, mc.URL, tmpl),
			Enabled: snap.ModelMemberEnabled[m],
			Tags:    tags,
		}
		if mc.Scores.Overall != nil {
			mv.HasOverall = true
			mv.OverallScore = *mc.Scores.Overall
			mv.OverallTone = scoreTone(*mc.Scores.Overall)
		}

		if mc.Scores.Coding != nil {
			mv.HasCoding = true
			mv.CodingScore = *mc.Scores.Coding
			mv.CodingTone = scoreTone(*mc.Scores.Coding)
		}

		if mc.Scores.General != nil {
			mv.HasGeneral = true
			mv.GeneralScore = *mc.Scores.General
			mv.GeneralTone = scoreTone(*mc.Scores.General)
		}

		if mc.Scores.HasAny() {
			mv.ScoreTooltip = buildScoreTooltip(mc.Scores, ranks[m], scoredTotal)
		}

		if t, ok := snap.ModelLastUsed[m]; ok && !t.IsZero() {
			mv.LastUsedUnix = t.Unix()
			mv.LastUsedText = formatAge(t, snap.Now)
		}

		out = append(out, mv)
	}

	return out
}

func buildActivityViews(
	events []activity.Record,
	now time.Time,
	filter string,
	limit int,
) ([]activityView, int, int, int) {
	total := len(events)
	denied := 0
	filteredTotal := 0
	out := make([]activityView, 0, min(total, limit))

	for _, ev := range events {
		if ev.Denied {
			denied++
		}

		if filter == "denied" && !ev.Denied {
			continue
		}

		filteredTotal++
		if len(out) >= limit {
			continue
		}

		tokText := ""
		if ev.InputTokens > 0 || ev.OutputTokens > 0 {
			tokText = formatTokens(ev.InputTokens) + " / " + formatTokens(ev.OutputTokens)
		}

		durText := ""
		if ev.Duration > 0 {
			durText = formatElapsed(ev.Duration)
		}

		out = append(out, activityView{
			AtUnix:       ev.At.Unix(),
			AgeText:      formatAge(ev.At, now),
			UserName:     ev.UserName,
			ClientID:     ev.ClientID,
			Model:        ev.Model,
			Status:       ev.Status,
			Denied:       ev.Denied,
			Reason:       ev.Reason,
			DurationText: durText,
			TokensText:   tokText,
		})
	}

	return out, total, denied, filteredTotal
}

func formatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func formatElapsed(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}

	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}

	return fmt.Sprintf("%dm%02ds", secs/60, secs%60)
}

func formatAge(t, now time.Time) string {
	d := max(now.Sub(t), 0)

	secs := int(d.Seconds())
	switch {
	case secs < 60:
		return fmt.Sprintf("%ds ago", secs)
	case secs < 3600:
		return fmt.Sprintf("%dm ago", secs/60)
	case secs < 86400:
		return fmt.Sprintf("%dh ago", secs/3600)
	default:
		return fmt.Sprintf("%dd ago", secs/86400)
	}
}

func formatCompactDuration(d time.Duration) string {
	mins := max(int(d.Round(time.Minute)/time.Minute), 1)
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}

	hours := mins / 60
	remMins := mins % 60
	if remMins == 0 {
		return fmt.Sprintf("%dh", hours)
	}

	return fmt.Sprintf("%dh %dm", hours, remMins)
}

func formatClockWithRemaining(ts int64, now time.Time) string {
	if ts < 0 {
		return "indefinitely"
	}

	if ts == 0 {
		return "now"
	}

	t := time.Unix(ts, 0)
	rem := time.Until(t)
	if !now.IsZero() {
		rem = t.Sub(now)
	}

	clock := t.Local().Format("15:04 MST")
	if rem < time.Minute {
		return clock
	}

	return fmt.Sprintf("%s (in %s)", clock, formatCompactDuration(rem))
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

func (s *Server) handlePage(w http.ResponseWriter, r *http.Request) {
	s.maybeLazyRefresh(r.Context())

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	view := s.buildView(r.FormValue("activity"), parseActivityLimit(r.FormValue("activity_limit")), false)
	if err := s.tmpl.ExecuteTemplate(w, "page", view); err != nil {
		s.logger.Error("render admin page failed", "error", err)
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	filter := r.FormValue("activity")
	limit := parseActivityLimit(r.FormValue("activity_limit"))

	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, "status", s.buildView(filter, limit, true)); err != nil {
		s.logger.Error("render admin status template failed", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)

		return
	}

	sum := sha256.Sum256(buf.Bytes())
	etag := fmt.Sprintf(`"%x"`, sum[:8])

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)

	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNoContent)

		return
	}

	_, _ = w.Write(buf.Bytes())
}
