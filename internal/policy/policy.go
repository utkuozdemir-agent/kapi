package policy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/utkuozdemir/kapi/internal/config"
)

// AccessState is the fixed-label enum exported by kapi_user_access_state{user}.
type AccessState int

const (
	AccessAllowed            AccessState = 0
	AccessHoldingReservation AccessState = 1
	AccessHoldingAutoReserve AccessState = 2
	AccessDeniedReservation  AccessState = 3
	AccessDeniedAutoReserve  AccessState = 4
	AccessDeniedBlocked      AccessState = 5
	AccessDeniedBlockedIndef AccessState = 6
)

// ReservationState is exported by kapi_reservation_state.
type ReservationState int

const (
	ReservationOpen        ReservationState = 0
	ReservationAutoReserve ReservationState = 1
	ReservationManual      ReservationState = 2

	minRetryAfterSecs = 3
	maxRetryAfterSecs = 15
)

// Reservation is an exclusive claim on the Upstream held by one User.
// A nil EndAt represents an indefinite Reservation.
type Reservation struct {
	UserID       string     `yaml:"user_id"`
	StartAt      time.Time  `yaml:"start_at"`
	EndAt        *time.Time `yaml:"end_at,omitempty"`
	Preset       string     `yaml:"preset,omitempty"`
	Reason       string     `yaml:"reason,omitempty"`
	SelfReserved bool       `yaml:"self_reserved,omitempty"`
}

// UserPause holds a User's pause state (timed or indefinite when Until is nil).
type UserPause struct {
	Until  *time.Time `yaml:"until,omitempty"`
	Preset string     `yaml:"preset,omitempty"`
	Reason string     `yaml:"reason,omitempty"`
}

// ModelAccess is the explicit per-user override state for one Model.
type ModelAccess string

const (
	ModelAccessInherit ModelAccess = "inherit"
	ModelAccessAllow   ModelAccess = "allow"
	ModelAccessDeny    ModelAccess = "deny"
)

// UserModelAccessRule overrides global member model access for one (User, Model) pair.
type UserModelAccessRule struct {
	User   string      `yaml:"user"`
	Model  string      `yaml:"model"`
	Access ModelAccess `yaml:"access"`
}

// PersistedState is atomically written to state.yaml.
type PersistedState struct {
	Maintenance                  bool                     `yaml:"maintenance,omitempty"`
	MaintenanceReason            string                   `yaml:"maintenance_reason,omitempty"`
	Reservation                  *Reservation             `yaml:"reservation,omitempty"`
	UserPauses                   map[string]*UserPause    `yaml:"user_pauses,omitempty"`
	ModelMemberEnabled           map[string]bool          `yaml:"model_member_enabled,omitempty"`
	UserModelAccess              []UserModelAccessRule    `yaml:"user_model_access,omitempty"`
	UserAutoReserveEnabled       map[string]bool          `yaml:"user_auto_reserve_enabled,omitempty"`
	UserAutoReserveCooldown      map[string]string        `yaml:"user_auto_reserve_cooldown,omitempty"`
	MemberReservationMaxDuration string                   `yaml:"member_reservation_max_duration,omitempty"`
	UserSelfReserveEnabled       map[string]bool          `yaml:"user_self_reserve_enabled,omitempty"`
	BudgetResetAt                map[string]time.Time     `yaml:"budget_reset_at,omitempty"`
	RuntimeUsers                 map[string]RuntimeUser   `yaml:"runtime_users,omitempty"`
	RuntimeClients               map[string]RuntimeClient `yaml:"runtime_clients,omitempty"`
}

type autoReserveState struct {
	userID        string
	role          config.Role
	startedAt     time.Time
	maxUntil      time.Time
	activeClients int
	until         time.Time
}

type activeReq struct {
	id                uint64
	userID            string
	userName          string
	clientID          string
	metricsClientID   string
	model             string
	autoReserve       *autoReserveState
	startedAt         time.Time
	cancel            context.CancelFunc
	exemptConcurrency bool
	firstTokenUnixNs  atomic.Int64
	streamedTokens    atomic.Int64
}

// AdmitOptions controls per-request admission behavior.
type AdmitOptions struct {
	ExemptConcurrency bool
}

// ActiveKey identifies a (user, client, model) tuple for active metrics.
type ActiveKey struct {
	User   string
	Client string
	Model  string
}

// Decision describes why an inference request was allowed or denied.
type Decision struct {
	Allowed              bool
	HTTPStatus           int
	Reason               string
	Message              string
	AvailableAt          int64 // 0 = now, -1 = indefinite, >0 = unix seconds
	RetryAfterSeconds    int   // >0 only for short retryable denials (always <= 60)
	NoRetry              bool  // true sets x-should-retry: false
	ConcurrencyLimit     int   // >0 when upstream concurrency cap applies to this request
	ConcurrencyAvailable int
}

// Lease tracks an admitted in-flight request. Call Release when upstream work finishes.
type Lease struct {
	engine       *Engine
	id           uint64
	req          *activeReq
	autoReserved bool
	released     bool
	mu           sync.Mutex
}

// UpdateStreamProgress records lock-free streaming progress for live UI indicators.
func (l *Lease) UpdateStreamProgress(firstTokenAt time.Time, streamedTokens int64) {
	if l == nil || l.req == nil {
		return
	}
	if !firstTokenAt.IsZero() && l.req.firstTokenUnixNs.Load() == 0 {
		l.req.firstTokenUnixNs.CompareAndSwap(0, firstTokenAt.UTC().UnixNano())
	}
	if streamedTokens > 0 {
		l.req.streamedTokens.Store(streamedTokens)
	}
}

// AutoReserved reports whether this admission acquired or extended Auto-Reserve.
func (l *Lease) AutoReserved() bool {
	if l == nil {
		return false
	}

	return l.autoReserved
}

// Release marks the in-flight request finished, records its elapsed active seconds,
// starts Auto-Reserve cooldown if eligible, and notifies any drain waiters.
func (l *Lease) Release() {
	if l == nil {
		return
	}

	l.mu.Lock()
	if l.released {
		l.mu.Unlock()

		return
	}

	l.released = true
	l.mu.Unlock()

	l.engine.release(l.id)
}

// ActiveRequestSnapshot describes one in-flight request for the admin UI.
type ActiveRequestSnapshot struct {
	ID             uint64
	UserID         string
	UserName       string
	ClientID       string
	Model          string
	StartedAt      time.Time
	FirstTokenAt   time.Time
	StreamedTokens int64
}

// ClientSummary describes one configured or runtime-created client belonging to a User.
type ClientSummary struct {
	ID          string
	AutoReserve bool
	Key         *ClientKeySummary
}

// UpstreamHealth summarizes the latest upstream /v1/models check.
type UpstreamHealth struct {
	Healthy    bool
	LastCheck  time.Time
	LastError  string
	ModelCount int
}

// NamedUpstreamHealth pairs an upstream's identity with its latest health check.
type NamedUpstreamHealth struct {
	UpstreamHealth

	ID   string
	Name string
	Type string
	URL  string
}

// UserSnapshot is the evaluated state of one User at snapshot time.
type UserSnapshot struct {
	ID                        string
	Name                      string
	Role                      config.Role
	AccessState               AccessState
	AvailableAt               int64 // 0 = now, -1 = indefinite, >0 = unix seconds
	PausePreset               string
	PauseUntil                *time.Time
	PauseReason               string
	AutoReserveEnabled        bool
	AutoReserveCooldown       time.Duration
	AutoReserveCustomCooldown time.Duration
	AutoReservePreset         string
	SelfReserveEnabled        bool
	Provisioned               bool
	ActiveModels              []string
	Clients                   []ClientSummary
	LastActive                time.Time
	SessionRequests           int64
	SessionTokens             int64
	Budgets                   []BudgetStatus
}

// ModelInfo holds optional display metadata for a model returned by GET /v1/kapi/status.
type ModelInfo struct {
	URL    string              `json:"url,omitempty"`
	Tags   []string            `json:"tags,omitempty"`
	Scores *config.ModelScores `json:"scores,omitempty"`
}

// UserStatus is the self-serve availability view returned by GET /v1/kapi/status.
type UserStatus struct {
	User                  string               `json:"user"`
	Client                string               `json:"client"`
	Role                  string               `json:"role"`
	Status                string               `json:"status"`
	Available             bool                 `json:"available"`
	Holder                string               `json:"holder,omitempty"`
	Reason                string               `json:"reason,omitempty"`
	AvailableAt           *string              `json:"available_at,omitempty"`
	Indefinite            bool                 `json:"indefinite,omitempty"`
	Models                []string             `json:"models"`
	ModelInfo             map[string]ModelInfo `json:"model_info,omitempty"`
	MaxConcurrentRequests int                  `json:"max_concurrent_requests,omitempty"`
	ActiveRequests        *int                 `json:"active_requests,omitempty"`
	Budgets               []BudgetStatus       `json:"budgets,omitempty"`
}

// DiscoveredModel describes a model returned by an upstream /v1/models endpoint.
type DiscoveredModel struct {
	ID            string
	Kind          string
	Upstream      string
	ContextWindow int
	Capabilities  config.ModelCapabilities
	LoadState     ModelLoadState
}

// Snapshot is a consistent point-in-time view used by both /metrics and the admin UI.
type Snapshot struct {
	Now                          time.Time
	Maintenance                  bool
	MaintenanceReason            string
	ReservationState             ReservationState
	ReservationHolderID          string
	ReservationHolder            string
	ReservationUntil             int64 // 0 = open, -1 = indefinite, >0 = unix seconds
	ReservationPreset            string
	ReservationReason            string
	ReservationCanExtend         bool
	ReservationStartAt           time.Time
	ReservationSelfReserved      bool
	AutoReserveActive            bool
	AutoReserveCooldown          time.Duration
	AutoReserveHolderCooldown    time.Duration
	MemberReservationMaxDuration time.Duration
	Users                        []UserSnapshot
	DiscoveredModels             []string
	StaleModels                  []string
	ModelMemberEnabled           map[string]bool
	ModelKinds                   map[string]string
	ModelContextWindows          map[string]int
	ModelCapabilities            map[string]config.ModelCapabilities
	ModelUpstreams               map[string]string
	UserModelAccess              []UserModelAccessRule
	ModelLastUsed                map[string]time.Time
	ActiveRequests               map[ActiveKey]int
	ActiveRequestList            []ActiveRequestSnapshot
	ActiveSecondsTotal           map[ActiveKey]float64
	TotalActiveInFlight          int
	CountedActiveInFlight        int
	MaxConcurrentRequests        int
	LiveStreamingRequests        int
	LiveStreamedTokens           int64
	Upstream                     UpstreamHealth
	Upstreams                    []NamedUpstreamHealth
	UpstreamRuntime              map[string]UpstreamRuntime
	ModelRuntime                 map[string]ModelRuntime
}

// Engine enforces all kapi access policies, persists runtime state, and tracks in-flight requests.
type Engine struct {
	mu        sync.Mutex
	cfg       config.Config
	stateFile string
	now       func() time.Time

	state                   PersistedState
	autoReserve             *autoReserveState
	memberAutoCooldownUntil map[string]time.Time
	discoveredModels        []string
	modelKinds              map[string]string
	modelContextWindows     map[string]int
	modelCapabilities       map[string]config.ModelCapabilities
	modelUpstreams          map[string]string
	upstreamDefaultKinds    map[string]string
	nextReqID               uint64
	active                  map[uint64]*activeReq
	completedSeconds        map[ActiveKey]float64
	drainCh                 chan struct{}

	userLastActive      map[string]time.Time
	userSessionReqs     map[string]int64
	userSessionToks     map[string]int64
	modelLastUsed       map[string]time.Time
	upstream            UpstreamHealth
	upstreamHealth      map[string]NamedUpstreamHealth
	upstreamRuntime     map[string]UpstreamRuntime
	budgetDefs          []budgetDef
	budgetBuckets       map[string][]budgetBucket
	startupWarnings     []string
	staticUsers         map[string]bool
	provisionedUsers    map[string]bool
	suppressedClientIDs map[string]bool
	runtimeKeyIndex     atomic.Pointer[map[[32]byte]RuntimeKeyIdentity]
}

// New creates a policy Engine from cfg, loading existing stateFile if present.
func New(cfg config.Config, stateFile string, now func() time.Time) (*Engine, error) {
	if now == nil {
		now = time.Now
	}

	if cfg.Users != nil {
		cfg.Users = maps.Clone(cfg.Users)
	} else {
		cfg.Users = make(map[string]config.UserConfig)
	}
	if cfg.Clients != nil {
		cfg.Clients = maps.Clone(cfg.Clients)
	} else {
		cfg.Clients = make(map[string]config.ClientConfig)
	}

	upstreamDefaultKinds := make(map[string]string)
	for _, nu := range cfg.ResolvedUpstreams() {
		if k := config.NormalizeModelKind(nu.Config.DefaultModelKind); k != "" {
			upstreamDefaultKinds[nu.ID] = k
		}
	}

	e := &Engine{
		cfg:                     cfg,
		stateFile:               stateFile,
		now:                     now,
		memberAutoCooldownUntil: make(map[string]time.Time),
		active:                  make(map[uint64]*activeReq),
		completedSeconds:        make(map[ActiveKey]float64),
		drainCh:                 make(chan struct{}),
		userLastActive:          make(map[string]time.Time),
		userSessionReqs:         make(map[string]int64),
		userSessionToks:         make(map[string]int64),
		modelLastUsed:           make(map[string]time.Time),
		modelKinds:              make(map[string]string),
		modelContextWindows:     make(map[string]int),
		modelUpstreams:          make(map[string]string),
		upstreamDefaultKinds:    upstreamDefaultKinds,
		upstreamHealth:          make(map[string]NamedUpstreamHealth),
		upstreamRuntime:         make(map[string]UpstreamRuntime),
		budgetDefs:              buildBudgetDefs(cfg),
		budgetBuckets:           make(map[string][]budgetBucket),
		state: PersistedState{
			UserPauses:              make(map[string]*UserPause),
			ModelMemberEnabled:      make(map[string]bool),
			UserAutoReserveCooldown: make(map[string]string),
			BudgetResetAt:           make(map[string]time.Time),
		},
	}

	if stateFile != "" {
		if err := e.loadState(); err != nil {
			return nil, err
		}
	}

	userWarnings := e.reconcileRuntimeUsers()
	e.ensureDefaults()
	clientWarnings := e.reconcileRuntimeClients()
	e.startupWarnings = slices.Concat(userWarnings, clientWarnings)

	return e, nil
}

func (e *Engine) ensureDefaults() {
	if e.state.UserPauses == nil {
		e.state.UserPauses = make(map[string]*UserPause)
	}

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	if e.state.UserAutoReserveCooldown == nil {
		e.state.UserAutoReserveCooldown = make(map[string]string)
	}

	if e.state.UserSelfReserveEnabled == nil {
		e.state.UserSelfReserveEnabled = make(map[string]bool)
	}

	for id := range e.cfg.Users {
		if raw, ok := e.state.UserAutoReserveCooldown[id]; ok {
			if strings.EqualFold(strings.TrimSpace(raw), "off") {
				e.state.UserAutoReserveCooldown[id] = "off"
			} else if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
				e.state.UserAutoReserveCooldown[id] = formatDurationPreset(d)
			} else {
				delete(e.state.UserAutoReserveCooldown, id)
			}

			continue
		}

		// Migrate legacy v0.3.0 explicit disable entries once; ignore legacy true defaults.
		if enabled, ok := e.state.UserAutoReserveEnabled[id]; ok && !enabled {
			e.state.UserAutoReserveCooldown[id] = "off"
		}
	}

	// UserAutoReserveCooldown is the single persisted override map; never write defaults back.
	e.state.UserAutoReserveEnabled = nil

	e.state.UserModelAccess = normalizeUserModelAccess(e.state.UserModelAccess)
}

type userModelKey struct {
	user  string
	model string
}

func normalizeUserModelAccess(rules []UserModelAccessRule) []UserModelAccessRule {
	if len(rules) == 0 {
		return nil
	}

	dedup := make(map[userModelKey]ModelAccess, len(rules))
	for _, r := range rules {
		user := strings.TrimSpace(r.User)
		model := strings.TrimSpace(r.Model)
		if user == "" || model == "" {
			continue
		}

		if r.Access != ModelAccessAllow && r.Access != ModelAccessDeny {
			continue
		}

		dedup[userModelKey{user: user, model: model}] = r.Access
	}

	if len(dedup) == 0 {
		return nil
	}

	out := make([]UserModelAccessRule, 0, len(dedup))
	for k, access := range dedup {
		out = append(out, UserModelAccessRule{User: k.user, Model: k.model, Access: access})
	}

	slices.SortFunc(out, func(a, b UserModelAccessRule) int {
		if cmp := strings.Compare(a.User, b.User); cmp != 0 {
			return cmp
		}

		return strings.Compare(a.Model, b.Model)
	})

	return out
}

func (e *Engine) isModelAllowedForUserLocked(userID, model string) bool {
	u, ok := e.cfg.Users[userID]
	if !ok {
		return false
	}

	if u.Role == config.RoleAdmin {
		return true
	}

	for _, rule := range e.state.UserModelAccess {
		if rule.User == userID && rule.Model == model {
			return rule.Access == ModelAccessAllow
		}
	}

	return e.isModelEnabledForMemberLocked(model)
}

func formatDurationPreset(d time.Duration) string {
	if d <= 0 {
		return "off"
	}

	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}

	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}

	return d.String()
}

func (e *Engine) userAutoReserveCooldownLocked(userID string) time.Duration {
	if !e.userHasAutoReserveClientLocked(userID) {
		return 0
	}

	raw := strings.TrimSpace(e.state.UserAutoReserveCooldown[userID])
	if strings.EqualFold(raw, "off") {
		return 0
	}

	if raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}

	return e.cfg.Policy.AutoReserveCooldown
}

func (e *Engine) userAutoReserveCustomCooldownLocked(userID string) time.Duration {
	if !e.userHasAutoReserveClientLocked(userID) {
		return 0
	}

	raw := strings.TrimSpace(e.state.UserAutoReserveCooldown[userID])
	if raw == "" || strings.EqualFold(raw, "off") {
		return 0
	}

	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}

	return 0
}

// StartupWarnings returns non-fatal warnings about persisted state that has no effect under the current config.
func (e *Engine) StartupWarnings() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	warnings := slices.Clone(e.startupWarnings)
	for _, uid := range e.cfg.SortedUserIDs() {
		raw := strings.TrimSpace(e.state.UserAutoReserveCooldown[uid])
		if raw == "" || strings.EqualFold(raw, "off") {
			continue
		}
		if !e.userHasAutoReserveClientLocked(uid) {
			warnings = append(
				warnings,
				fmt.Sprintf(
					"state.yaml sets an Auto-Reserve cooldown for %s, but no client of %s sets auto_reserve, so it has no effect",
					uid,
					uid,
				),
			)
		}
	}

	return warnings
}

func (e *Engine) loadState() error {
	raw, err := os.ReadFile(e.stateFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("read state file: %w", err)
	}

	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}

	var st PersistedState
	if err := yaml.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("parse state file: %w", err)
	}

	e.state = st

	return nil
}

func (e *Engine) saveStateLocked() error {
	if e.stateFile == "" {
		return nil
	}

	data, err := yaml.Marshal(&e.state)
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}

	dir := filepath.Dir(e.stateFile)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("mkdir state dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".kapi-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state: %w", err)
	}

	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)

		return fmt.Errorf("write temp state: %w", err)
	}

	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)

		return fmt.Errorf("close temp state: %w", err)
	}

	if err := os.Rename(tmpName, e.stateFile); err != nil {
		_ = os.Remove(tmpName)

		return fmt.Errorf("rename temp state: %w", err)
	}

	return nil
}

func (e *Engine) notifyDrainLocked() {
	close(e.drainCh)
	e.drainCh = make(chan struct{})
}

func clampAutoReserveUntil(ar *autoReserveState, candidate time.Time) time.Time {
	if ar != nil && !ar.maxUntil.IsZero() && candidate.After(ar.maxUntil) {
		return ar.maxUntil
	}

	return candidate
}

func (e *Engine) releaseAutoReserveAtCapLocked(ar *autoReserveState, now time.Time) {
	uid := ar.userID
	e.autoReserve = nil
	if e.cfg.Policy.MemberAutoReserveReacquireCooldown > 0 {
		until := ar.maxUntil.Add(e.cfg.Policy.MemberAutoReserveReacquireCooldown)
		if now.Before(until) {
			e.memberAutoCooldownUntil[uid] = until
		}
	}
}

func (e *Engine) expireLocked(now time.Time) {
	if e.state.Reservation != nil && e.state.Reservation.EndAt != nil && !now.Before(*e.state.Reservation.EndAt) {
		e.state.Reservation = nil
	}

	for uid, until := range e.memberAutoCooldownUntil {
		if !now.Before(until) {
			delete(e.memberAutoCooldownUntil, uid)
		}
	}

	if e.autoReserve != nil {
		idleExpired := e.autoReserve.activeClients == 0 &&
			(e.autoReserve.maxUntil.IsZero() || e.autoReserve.until.Before(e.autoReserve.maxUntil)) &&
			!now.Before(e.autoReserve.until)
		switch {
		case idleExpired:
			e.autoReserve = nil
		case !e.autoReserve.maxUntil.IsZero() && !now.Before(e.autoReserve.maxUntil):
			e.releaseAutoReserveAtCapLocked(e.autoReserve, now)
		}
	}

	for id, p := range e.state.UserPauses {
		if p != nil && p.Until != nil && !now.Before(*p.Until) {
			delete(e.state.UserPauses, id)
		}
	}

	e.pruneBudgetResetsLocked(now)
}

func (e *Engine) blockedByAutoReserveLocked(userID string) bool {
	if e.autoReserve == nil || e.autoReserve.userID == userID {
		return false
	}

	if e.cfg.Users[userID].Role == config.RoleAdmin && e.autoReserve.role != config.RoleAdmin {
		return false
	}

	return true
}

func (e *Engine) autoReserveUntilLocked(now time.Time) time.Time {
	if e.autoReserve == nil {
		return time.Time{}
	}

	if e.autoReserve.activeClients > 0 {
		cooldown := e.userAutoReserveCooldownLocked(e.autoReserve.userID)
		if cooldown <= 0 {
			cooldown = e.cfg.Policy.AutoReserveCooldown
		}

		return clampAutoReserveUntil(e.autoReserve, now.Add(cooldown))
	}

	return e.autoReserve.until
}

func (e *Engine) isModelEnabledForMemberLocked(model string) bool {
	if enabled, ok := e.state.ModelMemberEnabled[model]; ok {
		return enabled
	}

	return e.cfg.Policy.DefaultMemberAccess == config.MemberAccessAllow
}

func (e *Engine) isUserBlockedLocked(userID string, now time.Time) (bool, *time.Time) {
	p := e.state.UserPauses[userID]
	if p == nil {
		return false, nil
	}

	if p.Until == nil {
		return true, nil
	}

	if now.Before(*p.Until) {
		return true, p.Until
	}

	return false, nil
}

func (e *Engine) userHasAutoReserveClientLocked(userID string) bool {
	for _, cl := range e.cfg.Clients {
		if cl.User == userID && cl.AutoReserve {
			return true
		}
	}

	return false
}

// Admit atomically evaluates Steps 0 to 4.5 and, only on success, acquires Auto-Reserve
// (if eligible) and registers the in-flight request.
func (e *Engine) Admit(
	userID, clientID, model string,
	cancel context.CancelFunc,
) (Decision, *Lease) {
	return e.AdmitWithOptions(userID, clientID, model, cancel, AdmitOptions{})
}

func (e *Engine) countedActiveLocked() int {
	n := 0
	for _, req := range e.active {
		if !req.exemptConcurrency {
			n++
		}
	}

	return n
}

func nextCapacityRetryAfterSecs() int {
	span := maxRetryAfterSecs - minRetryAfterSecs + 1
	return minRetryAfterSecs + rand.IntN(span) //nolint:gosec // Non-cryptographic retry jitter.
}

// AdmitWithOptions atomically evaluates access policy and upstream concurrency limits.
func (e *Engine) AdmitWithOptions(
	userID, clientID, model string,
	cancel context.CancelFunc,
	opts AdmitOptions,
) (Decision, *Lease) {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	user, ok := e.cfg.Users[userID]
	if !ok {
		return Decision{HTTPStatus: http.StatusUnauthorized, Reason: "unknown_user", Message: "unknown user"}, nil
	}

	clientOwner, clientAutoReserve, metricsClientID, ok := e.clientLocked(clientID)
	if !ok || clientOwner != userID {
		return Decision{HTTPStatus: http.StatusUnauthorized, Reason: "unknown_client", Message: "unknown client"}, nil
	}

	// Step 0: Maintenance drain mode stops all new admissions while letting in-flight requests finish.
	if e.state.Maintenance {
		return Decision{
			HTTPStatus:  http.StatusServiceUnavailable,
			Reason:      "maintenance",
			Message:     formatMaintenanceDenied(e.state.MaintenanceReason),
			AvailableAt: -1,
		}, nil
	}

	// Step 1: Active manual Reservation.
	var holdsManual bool
	if res := e.state.Reservation; res != nil && !now.Before(res.StartAt) {
		if res.UserID != userID {
			holderName := e.cfg.Users[res.UserID].Name
			avail := e.earliestAvailableLocked(userID, now)

			return Decision{
				HTTPStatus:  http.StatusServiceUnavailable,
				Reason:      "reservation",
				Message:     formatReservationDenied(holderName, res.EndAt, res.Reason),
				AvailableAt: avail,
			}, nil
		}

		holdsManual = true
	}

	// Step 2: Active Auto-Reserve (admins always preempt member-held Auto-Reserve once admitted).
	var preemptMemberAuto bool
	if !holdsManual && e.autoReserve != nil && e.autoReserve.userID != userID {
		if user.Role == config.RoleAdmin && e.autoReserve.role != config.RoleAdmin {
			preemptMemberAuto = true
		} else {
			holderName := e.cfg.Users[e.autoReserve.userID].Name
			avail := e.earliestAvailableLocked(userID, now)

			return Decision{
				HTTPStatus:  http.StatusServiceUnavailable,
				Reason:      "auto_reserve",
				Message:     fmt.Sprintf("Server is currently in use by %s (auto-reserved)", holderName),
				AvailableAt: avail,
			}, nil
		}
	}

	// Step 3: Pause (holder of manual Reservation is exempt).
	if !holdsManual {
		if blocked, until := e.isUserBlockedLocked(userID, now); blocked {
			avail := e.earliestAvailableLocked(userID, now)
			var pauseReason string
			if p := e.state.UserPauses[userID]; p != nil {
				pauseReason = p.Reason
			}

			return Decision{
				HTTPStatus:  http.StatusServiceUnavailable,
				Reason:      "paused",
				Message:     formatBlockedDenied(until, pauseReason),
				AvailableAt: avail,
			}, nil
		}
	}

	// Step 4: Model access (admins exempt; per-user overrides take precedence over global member toggle).
	if !e.isModelAllowedForUserLocked(userID, model) {
		return Decision{
			HTTPStatus: http.StatusForbidden,
			Reason:     "model_disabled",
			Message:    fmt.Sprintf("Model %q is not enabled for your account", model),
		}, nil
	}

	// Step 4.25: Rolling active-time budgets (admins exempt; applies even to manual reservation holders).
	if dec, denied := e.budgetDenialLocked(userID, now); denied {
		return dec, nil
	}

	// Step 4.5: Upstream concurrency cap (checked before mutating Auto-Reserve).
	maxConc := e.cfg.Upstream.MaxConcurrentRequests
	if !opts.ExemptConcurrency && maxConc > 0 && e.countedActiveLocked() >= maxConc {
		secs := nextCapacityRetryAfterSecs()

		return Decision{
			HTTPStatus:        http.StatusServiceUnavailable,
			Reason:            "server_busy",
			Message:           fmt.Sprintf("Server is at capacity, retry in %ds", secs),
			RetryAfterSeconds: secs,
			ConcurrencyLimit:  maxConc,
		}, nil
	}

	if preemptMemberAuto {
		e.autoReserve = nil
	}

	// Step 5: Post-admission Auto-Reserve acquisition / extension.
	acquiredAuto := e.acquireAutoReserveLocked(
		holdsManual,
		userID,
		user.Role,
		clientAutoReserve,
		now,
	)

	e.nextReqID++
	reqID := e.nextReqID
	req := &activeReq{
		id:                reqID,
		userID:            userID,
		clientID:          clientID,
		metricsClientID:   metricsClientID,
		model:             e.normalizeModelLocked(model),
		autoReserve:       acquiredAuto,
		startedAt:         now,
		userName:          e.cfg.Users[userID].Name,
		cancel:            cancel,
		exemptConcurrency: opts.ExemptConcurrency,
	}
	e.active[reqID] = req

	limit := 0
	avail := 0
	if !opts.ExemptConcurrency && maxConc > 0 {
		limit = maxConc
		avail = max(maxConc-e.countedActiveLocked(), 0)
	}

	return Decision{
		Allowed:              true,
		ConcurrencyLimit:     limit,
		ConcurrencyAvailable: avail,
	}, &Lease{
		engine:       e,
		id:           reqID,
		req:          req,
		autoReserved: acquiredAuto != nil,
	}
}

func (e *Engine) budgetDenialLocked(userID string, now time.Time) (Decision, bool) {
	blocked, bs, availUnix := e.checkBudgetsLocked(userID, now)
	if !blocked {
		return Decision{}, false
	}

	if e.autoReserve != nil && e.autoReserve.userID == userID && e.autoReserve.activeClients == 0 {
		e.autoReserve = nil
	}

	retryAfter := 0
	msg := bs.Label + " exhausted"
	if availUnix > 0 {
		wait := time.Unix(availUnix, 0).Sub(now)
		if wait > 0 && wait <= 60*time.Second {
			retryAfter = min(max(int(math.Ceil(wait.Seconds())), 1), 60)
		}
		msg = fmt.Sprintf("%s exhausted, available again in %s", bs.Label, formatBudgetWait(availUnix, now))
	}

	return Decision{
		HTTPStatus:        http.StatusTooManyRequests,
		Reason:            "budget_exceeded",
		Message:           msg,
		AvailableAt:       availUnix,
		RetryAfterSeconds: retryAfter,
		NoRetry:           true,
	}, true
}

func (e *Engine) release(reqID uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	req, ok := e.active[reqID]
	if !ok {
		return
	}

	now := e.now()
	delete(e.active, reqID)

	elapsedDur := now.Sub(req.startedAt)
	elapsed := elapsedDur.Seconds()
	if elapsed > 0 {
		key := ActiveKey{
			User:   req.userName,
			Client: req.metricsClientID,
			Model:  req.model,
		}
		e.completedSeconds[key] += elapsed
		e.recordBudgetUsageLocked(req.userID, now, elapsedDur)
	}

	e.releaseAutoReserveLocked(req, now)
	if e.autoReserve != nil && e.autoReserve.userID == req.userID && e.autoReserve.activeClients == 0 {
		if blocked, _, _ := e.checkBudgetsLocked(req.userID, now); blocked {
			e.autoReserve = nil
		}
	}

	e.notifyDrainLocked()
}

func (e *Engine) acquireAutoReserveLocked(
	holdsManual bool,
	userID string,
	role config.Role,
	clientAutoReserve bool,
	now time.Time,
) *autoReserveState {
	if holdsManual || !clientAutoReserve {
		return nil
	}

	cooldown := e.userAutoReserveCooldownLocked(userID)
	if cooldown <= 0 {
		return nil
	}

	if role != config.RoleAdmin && now.Before(e.memberAutoCooldownUntil[userID]) {
		return nil
	}

	if e.autoReserve == nil || e.autoReserve.userID != userID {
		ar := &autoReserveState{
			userID:    userID,
			role:      role,
			startedAt: now,
		}
		if role != config.RoleAdmin && e.cfg.Policy.MemberAutoReserveMaxDuration > 0 {
			ar.maxUntil = now.Add(e.cfg.Policy.MemberAutoReserveMaxDuration)
		}
		e.autoReserve = ar
	}

	e.autoReserve.activeClients++
	e.autoReserve.until = clampAutoReserveUntil(e.autoReserve, now.Add(cooldown))

	return e.autoReserve
}

func (e *Engine) releaseAutoReserveLocked(req *activeReq, now time.Time) {
	if req.autoReserve == nil || e.autoReserve != req.autoReserve {
		return
	}

	if e.autoReserve.activeClients > 0 {
		e.autoReserve.activeClients--
	}

	if !e.autoReserve.maxUntil.IsZero() && !now.Before(e.autoReserve.maxUntil) {
		e.releaseAutoReserveAtCapLocked(e.autoReserve, now)

		return
	}

	cooldown := e.userAutoReserveCooldownLocked(req.userID)
	if cooldown <= 0 {
		cooldown = e.cfg.Policy.AutoReserveCooldown
	}

	e.autoReserve.until = clampAutoReserveUntil(e.autoReserve, now.Add(cooldown))
}

// normalizeModelLocked maps unrecognized model IDs to "unknown" to bound Prometheus cardinality.
func (e *Engine) normalizeModelLocked(model string) string {
	if model == "" {
		return "unknown"
	}

	if slices.Contains(e.discoveredModels, model) {
		return model
	}

	if _, ok := e.state.ModelMemberEnabled[model]; ok {
		return model
	}

	return "unknown"
}

// NormalizeModel returns the canonical model label (or "unknown" if unrecognized).
func (e *Engine) NormalizeModel(model string) string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.normalizeModelLocked(model)
}

// HasOtherActiveRequests reports whether any other User currently has an in-flight request.
func (e *Engine) HasOtherActiveRequests(excludeUserID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, req := range e.active {
		if req.userID != excludeUserID {
			return true
		}
	}

	return false
}

// WaitForDrain blocks until no other User has active requests, ctx cancels, or timeout expires.
func (e *Engine) WaitForDrain(ctx context.Context, excludeUserID string, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		e.mu.Lock()
		hasOther := false
		for _, req := range e.active {
			if req.userID != excludeUserID {
				hasOther = true

				break
			}
		}

		ch := e.drainCh
		e.mu.Unlock()

		if !hasOther {
			return true
		}

		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-ch:
		}
	}
}

// AbortRequests cancels in-flight requests and returns how many were canceled. During maintenance it
// cancels every request. Otherwise the requests of the Reservation or Auto-Reserve holder keep running.
func (e *Engine) AbortRequests() int {
	e.mu.Lock()
	now := e.now()
	e.expireLocked(now)

	exclude := ""
	if !e.state.Maintenance {
		switch {
		case e.state.Reservation != nil && !now.Before(e.state.Reservation.StartAt):
			exclude = e.state.Reservation.UserID
		case e.autoReserve != nil:
			exclude = e.autoReserve.userID
		}
	}

	cancels := make([]context.CancelFunc, 0, len(e.active))
	for _, req := range e.active {
		if req.cancel != nil && (exclude == "" || req.userID != exclude) {
			cancels = append(cancels, req.cancel)
		}
	}
	e.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	return len(cancels)
}

// CancelRequest cancels a single in-flight request by ID.
// It returns true if the request was found and had a cancel function.
func (e *Engine) CancelRequest(reqID uint64) bool {
	return e.cancelRequest(reqID, "")
}

// CancelUserRequest cancels a single in-flight request owned by userID.
// It returns true only if the request exists, belongs to userID, and has a cancel function.
func (e *Engine) CancelUserRequest(userID string, reqID uint64) bool {
	if userID == "" {
		return false
	}

	return e.cancelRequest(reqID, userID)
}

func (e *Engine) cancelRequest(reqID uint64, ownerUserID string) bool {
	e.mu.Lock()
	var cancelFn context.CancelFunc
	if req, ok := e.active[reqID]; ok && req.cancel != nil && (ownerUserID == "" || req.userID == ownerUserID) {
		cancelFn = req.cancel
	}
	e.mu.Unlock()

	if cancelFn == nil {
		return false
	}

	cancelFn()

	return true
}

// RecordSessionStats updates per-user and per-model session summaries for one completed or denied request.
func (e *Engine) RecordSessionStats(userID, model string, at time.Time, denied bool, tokens int64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if at.IsZero() {
		at = e.now()
	}

	if userID != "" {
		if _, exists := e.cfg.Users[userID]; exists {
			e.userLastActive[userID] = at
			if !denied {
				e.userSessionReqs[userID]++
				e.userSessionToks[userID] += tokens
			}
		}
	}

	if !denied && model != "" {
		e.modelLastUsed[model] = at
	}
}

// RecordUpstreamHealth stores the result of the latest upstream /v1/models check.
func (e *Engine) RecordUpstreamHealth(healthy bool, modelCount int, errMsg string) {
	e.RecordNamedUpstreamHealth(
		"default",
		e.cfg.Upstream.Name,
		e.cfg.Upstream.Type,
		e.cfg.Upstream.URL,
		healthy,
		modelCount,
		errMsg,
	)
}

// RecordNamedUpstreamHealth stores the health result for one named upstream.
func (e *Engine) RecordNamedUpstreamHealth(
	id, name, upType, rawURL string,
	healthy bool,
	modelCount int,
	errMsg string,
) {
	e.mu.Lock()
	defer e.mu.Unlock()

	h := UpstreamHealth{
		Healthy:    healthy,
		LastCheck:  e.now(),
		LastError:  errMsg,
		ModelCount: modelCount,
	}

	if id == "" || id == "default" {
		id = "default"
		e.upstream = h
	}

	e.upstreamHealth[id] = NamedUpstreamHealth{
		ID:             id,
		Name:           name,
		Type:           upType,
		URL:            rawURL,
		UpstreamHealth: h,
	}
}

// SetMaintenance toggles maintenance drain mode (persisted in state.yaml).
// When enabled, no new inference requests are admitted while active requests finish cleanly.
func (e *Engine) SetMaintenance(enabled bool, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	prevEnabled := e.state.Maintenance
	prevReason := e.state.MaintenanceReason

	e.state.Maintenance = enabled
	if enabled {
		e.state.MaintenanceReason = sanitizeReason(reason)
	} else {
		e.state.MaintenanceReason = ""
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.Maintenance = prevEnabled
		e.state.MaintenanceReason = prevReason

		return err
	}

	return nil
}

// SetReservation creates or replaces a manual Reservation and clears any active Auto-Reserve.
// Pass duration <= 0 for an indefinite Reservation.
func (e *Engine) SetReservation(userID string, duration time.Duration) error {
	return e.SetReservationWithReason(userID, duration, "")
}

// SetReservationWithReason creates or replaces a manual Reservation with an optional reason note.
func (e *Engine) SetReservationWithReason(userID string, duration time.Duration, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	now := e.now()
	preset := "indef"
	res := &Reservation{
		UserID: userID,
		// Milliseconds, so the start time survives clients that parse timestamps to milliseconds (JavaScript),
		// while two reservations made in the same second still differ.
		StartAt: now.Truncate(time.Millisecond),
		Reason:  sanitizeReason(reason),
	}
	if duration > 0 {
		end := now.Add(duration)
		res.EndAt = &end
		preset = formatPreset(duration)
	}
	res.Preset = preset

	prevRes := e.state.Reservation
	prevAuto := e.autoReserve
	e.state.Reservation = res
	e.autoReserve = nil

	if err := e.saveStateLocked(); err != nil {
		e.state.Reservation = prevRes
		e.autoReserve = prevAuto

		return err
	}

	return nil
}

// Errors returned by Engine methods, so callers can tell the reasons apart.
var (
	// ErrUnknownUser is returned when a User ID is not configured.
	ErrUnknownUser = errors.New("unknown user")
	// ErrNoReservation is returned when an edit needs an active manual Reservation and there is none.
	ErrNoReservation = errors.New("no active manual reservation")
	// ErrIndefiniteReservation is returned when extending a Reservation that has no end.
	ErrIndefiniteReservation = errors.New("indefinite reservation cannot be extended")
	// ErrStaleReservation is returned when an edit targets a reservation that has since been replaced.
	ErrStaleReservation = errors.New("reservation changed in another session")
	// ErrUnknownModel is returned when pruning a Model that is not stored.
	ErrUnknownModel = errors.New("unknown model")
	// ErrModelInUse is returned when pruning a Model that the Upstream still advertises.
	ErrModelInUse = errors.New("model is currently active upstream")
	// ErrSelfReservationDisabled is returned when the global self-reservation cap is <= 0
	// or the user does not have self-reservation enabled.
	ErrSelfReservationDisabled = errors.New("self-reservations are disabled")
	// ErrSelfReservationDuration is returned when a self-reservation duration is non-positive or exceeds the cap.
	ErrSelfReservationDuration = errors.New("self-reservation duration out of bounds")
	// ErrMaintenanceActive is returned when a self-reservation is attempted during maintenance mode.
	ErrMaintenanceActive = errors.New("maintenance mode is active")
	// ErrCallerPaused is returned when a paused user attempts to create a self-reservation.
	ErrCallerPaused = errors.New("caller is paused")
	// ErrBudgetExhausted is returned when a user with an exhausted budget attempts to create a self-reservation.
	ErrBudgetExhausted = errors.New("budget exhausted")
	// ErrReservationConflict is returned when another reservation blocks a self-reservation.
	ErrReservationConflict = errors.New("another reservation is active")
	// ErrNoAutoReserveClient is returned when enabling Auto-Reserve for a User with no opted-in Client.
	ErrNoAutoReserveClient = errors.New("no client of user sets auto_reserve")
)

// SetSelfReservation creates a bounded immediate manual Reservation for userID.
// Unlike SetReservationWithReason, it refuses to override maintenance, pauses,
// any active manual reservation, or another user's auto-reserve.
func (e *Engine) SetSelfReservation(userID string, duration time.Duration, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	now := e.now()
	e.expireLocked(now)

	maxDur := e.effectiveMemberReservationMaxDurationLocked()
	if maxDur <= 0 || !e.userSelfReserveEnabledLocked(userID) {
		return ErrSelfReservationDisabled
	}

	if duration <= 0 || duration > maxDur {
		return ErrSelfReservationDuration
	}

	if e.state.Maintenance {
		return ErrMaintenanceActive
	}

	if blocked, _ := e.isUserBlockedLocked(userID, now); blocked {
		return ErrCallerPaused
	}

	if blocked, _, _ := e.checkBudgetsLocked(userID, now); blocked {
		return ErrBudgetExhausted
	}

	if e.state.Reservation != nil {
		return ErrReservationConflict
	}

	if e.autoReserve != nil && e.autoReserve.userID != userID {
		return ErrReservationConflict
	}

	end := now.Add(duration)
	res := &Reservation{
		UserID:       userID,
		StartAt:      now.Truncate(time.Millisecond),
		EndAt:        &end,
		Preset:       formatPreset(duration),
		Reason:       sanitizeReason(reason),
		SelfReserved: true,
	}

	prevRes := e.state.Reservation
	prevAuto := e.autoReserve
	e.state.Reservation = res
	e.autoReserve = nil

	if err := e.saveStateLocked(); err != nil {
		e.state.Reservation = prevRes
		e.autoReserve = prevAuto

		return err
	}

	return nil
}

// CancelSelfReservation clears an active self-reserved manual Reservation held by userID.
// It refuses to clear Auto-Reserve (so callers cannot bypass the Auto-Reserve time cap)
// or admin-placed manual reservations.
func (e *Engine) CancelSelfReservation(userID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.expireLocked(e.now())

	if e.state.Reservation == nil || e.state.Reservation.UserID != userID || !e.state.Reservation.SelfReserved {
		return ErrNoReservation
	}

	prevRes := e.state.Reservation
	e.state.Reservation = nil

	if err := e.saveStateLocked(); err != nil {
		e.state.Reservation = prevRes

		return err
	}

	return nil
}

// ModelAccessChecker returns a thread-safe snapshot predicate that evaluates whether userID
// may access any model ID, including historical models no longer currently advertised.
func (e *Engine) ModelAccessChecker(userID string) func(model string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	u, ok := e.cfg.Users[userID]
	if !ok {
		return func(string) bool { return false }
	}

	if u.Role == config.RoleAdmin {
		return func(string) bool { return true }
	}

	memberEnabled := maps.Clone(e.state.ModelMemberEnabled)
	defaultAllow := e.cfg.Policy.DefaultMemberAccess == config.MemberAccessAllow
	overrides := make(map[string]ModelAccess)
	for _, rule := range e.state.UserModelAccess {
		if rule.User == userID {
			overrides[rule.Model] = rule.Access
		}
	}

	return func(model string) bool {
		if access, hasOverride := overrides[model]; hasOverride {
			return access == ModelAccessAllow
		}
		if enabled, hasEntry := memberEnabled[model]; hasEntry {
			return enabled
		}

		return defaultAllow
	}
}

// AllowedModelsForUser returns the subset of discovered models that userID may access.
func (e *Engine) AllowedModelsForUser(userID string) map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	allowed := make(map[string]bool, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		if e.isModelAllowedForUserLocked(userID, m) {
			allowed[m] = true
		}
	}

	return allowed
}

// ExtendReservation adds delta to the active timed manual Reservation's EndAt.
func (e *Engine) ExtendReservation(delta time.Duration) error {
	return e.ExtendReservationAt(delta, time.Time{})
}

// ExtendReservationAt adds delta to the active timed manual Reservation if expectedStart is zero
// or equals the active reservation's StartAt.
func (e *Engine) ExtendReservationAt(delta time.Duration, expectedStart time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if delta <= 0 {
		return errors.New("extension duration must be positive")
	}

	now := e.now()
	e.expireLocked(now)

	res := e.state.Reservation
	if res == nil || now.Before(res.StartAt) {
		return ErrNoReservation
	}

	if !expectedStart.IsZero() && !res.StartAt.Equal(expectedStart) {
		return ErrStaleReservation
	}

	if res.EndAt == nil {
		return ErrIndefiniteReservation
	}

	prevEnd := *res.EndAt
	prevPreset := res.Preset
	prevSelfReserved := res.SelfReserved
	nextEnd := prevEnd.Add(delta)
	res.EndAt = &nextEnd
	res.Preset = ""
	res.SelfReserved = false

	if err := e.saveStateLocked(); err != nil {
		res.EndAt = &prevEnd
		res.Preset = prevPreset
		res.SelfReserved = prevSelfReserved

		return err
	}

	return nil
}

// SetReservationReason updates the optional reason note on the active manual Reservation.
func (e *Engine) SetReservationReason(reason string) error {
	return e.SetReservationReasonAt(reason, time.Time{})
}

// SetReservationReasonAt updates the reason note on the active manual Reservation if expectedStart
// is zero or equals the active reservation's StartAt.
func (e *Engine) SetReservationReasonAt(reason string, expectedStart time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	res := e.state.Reservation
	if res == nil || now.Before(res.StartAt) {
		return ErrNoReservation
	}

	if !expectedStart.IsZero() && !res.StartAt.Equal(expectedStart) {
		return ErrStaleReservation
	}

	prev := res.Reason
	res.Reason = sanitizeReason(reason)

	if err := e.saveStateLocked(); err != nil {
		res.Reason = prev

		return err
	}

	return nil
}

func formatPreset(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}

	return d.String()
}

// CancelReservation clears whichever of manual Reservation or Auto-Reserve is active.
func (e *Engine) CancelReservation() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	prevRes := e.state.Reservation
	prevAuto := e.autoReserve
	e.state.Reservation = nil
	e.autoReserve = nil

	if err := e.saveStateLocked(); err != nil {
		e.state.Reservation = prevRes
		e.autoReserve = prevAuto

		return err
	}

	return nil
}

// CancelReservationForUser clears the active manual Reservation or Auto-Reserve only if
// userID is the current holder. It is a no-op when another user holds the reservation.
func (e *Engine) CancelReservationForUser(userID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.expireLocked(e.now())

	holdsManual := e.state.Reservation != nil && e.state.Reservation.UserID == userID
	holdsAuto := e.autoReserve != nil && e.autoReserve.userID == userID
	if !holdsManual && !holdsAuto {
		return nil
	}

	prevRes := e.state.Reservation
	prevAuto := e.autoReserve
	if holdsManual {
		e.state.Reservation = nil
	}

	if holdsAuto {
		e.autoReserve = nil
	}

	if !holdsManual {
		return nil
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.Reservation = prevRes
		e.autoReserve = prevAuto

		return err
	}

	return nil
}

// SetUserPause sets or clears a user's pause state.
// Pass preset == "off" to resume immediately, duration > 0 for a timed pause,
// or duration <= 0 for an indefinite pause.
func (e *Engine) SetUserPause(userID string, duration time.Duration, preset string) error {
	return e.SetUserPauseWithReason(userID, duration, preset, "")
}

// SetUserPauseWithReason sets or clears a user's pause state with an optional reason note.
func (e *Engine) SetUserPauseWithReason(userID string, duration time.Duration, preset, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	cleanReason := sanitizeReason(reason)
	prev, existed := e.state.UserPauses[userID]
	prevRes := e.state.Reservation
	prevAuto := e.autoReserve
	switch {
	case preset == "off":
		delete(e.state.UserPauses, userID)
	case duration > 0:
		until := e.now().Add(duration)
		p := preset
		if p == "" {
			p = formatPreset(duration)
		}
		e.state.UserPauses[userID] = &UserPause{Until: &until, Preset: p, Reason: cleanReason}
	default:
		e.state.UserPauses[userID] = &UserPause{Preset: "indef", Reason: cleanReason}
	}

	if preset != "off" && e.autoReserve != nil && e.autoReserve.userID == userID {
		e.autoReserve = nil
	}

	if preset != "off" && e.state.Reservation != nil &&
		e.state.Reservation.UserID == userID && e.state.Reservation.SelfReserved {
		e.state.Reservation = nil
	}

	if err := e.saveStateLocked(); err != nil {
		if existed {
			e.state.UserPauses[userID] = prev
		} else {
			delete(e.state.UserPauses, userID)
		}
		e.state.Reservation = prevRes
		e.autoReserve = prevAuto

		return err
	}

	return nil
}

// SetUserAutoReserve toggles Auto-Reserve for a User.
// Enabling clears any stored cooldown override so the User follows policy.auto_reserve_cooldown.
// Disabling stores "off" and releases any active Auto-Reserve held by the User.
func (e *Engine) SetUserAutoReserve(userID string, enabled bool) error {
	if !enabled {
		return e.SetUserAutoReserveCooldown(userID, 0)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	if !e.userHasAutoReserveClientLocked(userID) {
		return fmt.Errorf("%w: %s", ErrNoAutoReserveClient, userID)
	}

	now := e.now()
	e.expireLocked(now)

	prevCooldown, existedCooldown := e.state.UserAutoReserveCooldown[userID]
	delete(e.state.UserAutoReserveCooldown, userID)

	if err := e.saveStateLocked(); err != nil {
		if existedCooldown {
			e.state.UserAutoReserveCooldown[userID] = prevCooldown
		}

		return err
	}

	return nil
}

// SetUserAutoReserveCooldown sets a User's Auto-Reserve cooldown override (<= 0 disables Auto-Reserve).
// When cooldown <= 0 for a User with no opted-in Client, any stale override entry is deleted instead of storing "off".
// Changing an enabled cooldown applies on the next triggering request release without extending an idle reservation.
func (e *Engine) SetUserAutoReserveCooldown(userID string, cooldown time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	hasClient := e.userHasAutoReserveClientLocked(userID)
	if cooldown > 0 && !hasClient {
		return fmt.Errorf("%w: %s", ErrNoAutoReserveClient, userID)
	}

	now := e.now()
	e.expireLocked(now)

	prevCooldown, existedCooldown := e.state.UserAutoReserveCooldown[userID]

	switch {
	case cooldown <= 0 && !hasClient:
		delete(e.state.UserAutoReserveCooldown, userID)
	case cooldown <= 0:
		e.state.UserAutoReserveCooldown[userID] = "off"
	default:
		e.state.UserAutoReserveCooldown[userID] = formatDurationPreset(cooldown)
	}

	if err := e.saveStateLocked(); err != nil {
		if existedCooldown {
			e.state.UserAutoReserveCooldown[userID] = prevCooldown
		} else {
			delete(e.state.UserAutoReserveCooldown, userID)
		}

		return err
	}

	if cooldown <= 0 && e.autoReserve != nil && e.autoReserve.userID == userID {
		e.autoReserve = nil
	}

	return nil
}

func (e *Engine) effectiveMemberReservationMaxDurationLocked() time.Duration {
	if raw := strings.TrimSpace(e.state.MemberReservationMaxDuration); raw != "" {
		if strings.EqualFold(raw, "off") || raw == "0s" || raw == "0" {
			return 0
		}

		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}

	return e.cfg.Policy.MemberReservationMaxDuration
}

func (e *Engine) userSelfReserveEnabledLocked(userID string) bool {
	if enabled, ok := e.state.UserSelfReserveEnabled[userID]; ok {
		return enabled
	}

	return e.cfg.Users[userID].SelfReserve
}

// SetMemberReservationMaxDuration overrides the global cap for portal self-reservations.
// Passing a duration <= 0 disables self-reservations for every user.
func (e *Engine) SetMemberReservationMaxDuration(d time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	prev := e.state.MemberReservationMaxDuration
	if d <= 0 {
		e.state.MemberReservationMaxDuration = "off"
	} else {
		e.state.MemberReservationMaxDuration = formatDurationPreset(d)
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.MemberReservationMaxDuration = prev

		return err
	}

	return nil
}

// SetUserSelfReserve toggles whether userID may place portal self-reservations when globally enabled.
func (e *Engine) SetUserSelfReserve(userID string, enabled bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	prev, existed := e.state.UserSelfReserveEnabled[userID]
	e.state.UserSelfReserveEnabled[userID] = enabled

	if err := e.saveStateLocked(); err != nil {
		if existed {
			e.state.UserSelfReserveEnabled[userID] = prev
		} else {
			delete(e.state.UserSelfReserveEnabled, userID)
		}

		return err
	}

	return nil
}

// SetModelMemberEnabled toggles member access for one discovered Model.
func (e *Engine) SetModelMemberEnabled(model string, enabled bool) error {
	return e.SetModelMemberEnabledWithOptions(model, enabled, false)
}

// SetModelMemberEnabledWithOptions toggles member access for one discovered Model and optionally clears per-user overrides.
func (e *Engine) SetModelMemberEnabledWithOptions(model string, enabled, clearOverrides bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Only discovered models can be toggled, so a typo is an error instead of a stored stale entry.
	if !slices.Contains(e.discoveredModels, model) {
		return fmt.Errorf("%w %q", ErrUnknownModel, model)
	}

	prev, existed := e.state.ModelMemberEnabled[model]
	prevRules := slices.Clone(e.state.UserModelAccess)
	e.state.ModelMemberEnabled[model] = enabled
	if clearOverrides && len(e.state.UserModelAccess) > 0 {
		e.state.UserModelAccess = slices.DeleteFunc(
			slices.Clone(e.state.UserModelAccess),
			func(r UserModelAccessRule) bool {
				return r.Model == model
			},
		)
	}

	if err := e.saveStateLocked(); err != nil {
		if existed {
			e.state.ModelMemberEnabled[model] = prev
		} else {
			delete(e.state.ModelMemberEnabled, model)
		}
		e.state.UserModelAccess = prevRules

		return err
	}

	return nil
}

// SetAllModelsMemberEnabled sets member access for every currently discovered model at once.
func (e *Engine) SetAllModelsMemberEnabled(enabled bool) error {
	return e.SetAllModelsMemberEnabledWithOptions(enabled, false)
}

// SetAllModelsMemberEnabledWithOptions sets member access for all discovered models and optionally clears overrides.
func (e *Engine) SetAllModelsMemberEnabledWithOptions(enabled, clearOverrides bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.discoveredModels) == 0 {
		return nil
	}

	prev := maps.Clone(e.state.ModelMemberEnabled)
	prevRules := slices.Clone(e.state.UserModelAccess)
	discovered := make(map[string]struct{}, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		e.state.ModelMemberEnabled[m] = enabled
		discovered[m] = struct{}{}
	}
	if clearOverrides && len(e.state.UserModelAccess) > 0 {
		e.state.UserModelAccess = slices.DeleteFunc(
			slices.Clone(e.state.UserModelAccess),
			func(r UserModelAccessRule) bool {
				_, ok := discovered[r.Model]
				return ok
			},
		)
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.ModelMemberEnabled = prev
		e.state.UserModelAccess = prevRules

		return err
	}

	return nil
}

// SetUserModelAccessBatch atomically applies one or more per-user per-model allow/deny/inherit rules.
func (e *Engine) SetUserModelAccessBatch(rules []UserModelAccessRule) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(rules) == 0 {
		return nil
	}

	merged := make(map[userModelKey]ModelAccess, len(e.state.UserModelAccess)+len(rules))
	for _, r := range e.state.UserModelAccess {
		merged[userModelKey{user: r.User, model: r.Model}] = r.Access
	}

	for _, r := range rules {
		user := strings.TrimSpace(r.User)
		model := strings.TrimSpace(r.Model)
		if _, ok := e.cfg.Users[user]; !ok {
			return fmt.Errorf("%w %q", ErrUnknownUser, user)
		}

		if model == "" {
			return errors.New("model must not be empty")
		}

		if _, known := e.state.ModelMemberEnabled[model]; !known && !slices.Contains(e.discoveredModels, model) {
			return fmt.Errorf("%w %q", ErrUnknownModel, model)
		}

		key := userModelKey{user: user, model: model}
		switch r.Access {
		case ModelAccessInherit:
			delete(merged, key)
		case ModelAccessAllow, ModelAccessDeny:
			merged[key] = r.Access
		default:
			return fmt.Errorf("invalid model access %q", r.Access)
		}
	}

	next := make([]UserModelAccessRule, 0, len(merged))
	for k, access := range merged {
		next = append(next, UserModelAccessRule{User: k.user, Model: k.model, Access: access})
	}

	prevRules := e.state.UserModelAccess
	e.state.UserModelAccess = normalizeUserModelAccess(next)

	if err := e.saveStateLocked(); err != nil {
		e.state.UserModelAccess = prevRules

		return err
	}

	return nil
}

// PruneModel removes a stale (no longer discovered) model from persisted state.
func (e *Engine) PruneModel(model string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if strings.TrimSpace(model) == "" {
		return errors.New("model must not be empty")
	}

	if slices.Contains(e.discoveredModels, model) {
		return fmt.Errorf("%w: %q", ErrModelInUse, model)
	}

	prev, existed := e.state.ModelMemberEnabled[model]
	if !existed {
		return fmt.Errorf("%w %q", ErrUnknownModel, model)
	}

	prevRules := slices.Clone(e.state.UserModelAccess)
	delete(e.state.ModelMemberEnabled, model)
	if len(e.state.UserModelAccess) > 0 {
		e.state.UserModelAccess = slices.DeleteFunc(
			slices.Clone(e.state.UserModelAccess),
			func(r UserModelAccessRule) bool {
				return r.Model == model
			},
		)
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.ModelMemberEnabled[model] = prev
		e.state.UserModelAccess = prevRules

		return err
	}

	return nil
}

// UpdateDiscoveredModels replaces the upstream-present model list while keeping defaults for new models.
func (e *Engine) UpdateDiscoveredModels(models []string) {
	meta := make([]DiscoveredModel, 0, len(models))
	for _, id := range models {
		meta = append(meta, DiscoveredModel{ID: id})
	}

	e.UpdateDiscoveredModelsWithMeta(meta)
}

// UpdateDiscoveredModelsWithMeta replaces discovered models and stores their normalized kind and upstream metadata.
func (e *Engine) UpdateDiscoveredModelsWithMeta(models []DiscoveredModel) {
	e.mu.Lock()
	defer e.mu.Unlock()

	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	kinds := make(map[string]string, len(models))
	upstreams := make(map[string]string, len(models))
	contextWindows := make(map[string]int, len(models))
	capabilities := make(map[string]config.ModelCapabilities)

	for _, dm := range models {
		id := strings.TrimSpace(dm.ID)
		if id == "" {
			continue
		}

		if _, exists := seen[id]; exists {
			continue
		}

		seen[id] = struct{}{}
		out = append(out, id)

		if k := config.NormalizeModelKind(dm.Kind); k != "" {
			kinds[id] = k
		}

		if u := strings.TrimSpace(dm.Upstream); u != "" {
			upstreams[id] = u
		}

		if dm.ContextWindow > 0 {
			contextWindows[id] = dm.ContextWindow
		}

		if dm.Capabilities.HasAny() {
			capabilities[id] = dm.Capabilities
		}
	}

	slices.Sort(out)
	e.discoveredModels = out
	e.modelKinds = kinds
	e.modelUpstreams = upstreams
	e.modelContextWindows = contextWindows
	e.modelCapabilities = capabilities

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	defaultAllow := e.cfg.Policy.DefaultMemberAccess == config.MemberAccessAllow
	changed := false

	for _, m := range out {
		if _, exists := e.state.ModelMemberEnabled[m]; !exists {
			e.state.ModelMemberEnabled[m] = defaultAllow
			changed = true
		}
	}

	if changed {
		_ = e.saveStateLocked()
	}
}

// IsModelAllowedForUser reports whether a model should be visible in GET /v1/models for userID.
func (e *Engine) IsModelAllowedForUser(userID, model string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.isModelAllowedForUserLocked(userID, model)
}

func (e *Engine) earliestAvailableLocked(userID string, now time.Time) int64 {
	if e.state.Maintenance {
		return -1
	}

	// If the user holds an active manual Reservation, they are allowed now.
	if res := e.state.Reservation; res != nil && !now.Before(res.StartAt) && res.UserID == userID {
		return 0
	}

	var maxUntil int64

	if res := e.state.Reservation; res != nil && !now.Before(res.StartAt) && res.UserID != userID {
		if res.EndAt == nil {
			return -1
		}

		maxUntil = max(maxUntil, res.EndAt.Unix())
	}

	if e.blockedByAutoReserveLocked(userID) {
		maxUntil = max(maxUntil, e.autoReserveUntilLocked(now).Unix())
	}

	if blocked, until := e.isUserBlockedLocked(userID, now); blocked {
		if until == nil {
			return -1
		}

		maxUntil = max(maxUntil, until.Unix())
	}

	return maxUntil
}

// Snapshot returns a consistent point-in-time view of all policy and activity state.
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	snap := Snapshot{
		Now:                          now,
		AutoReserveCooldown:          e.cfg.Policy.AutoReserveCooldown,
		MemberReservationMaxDuration: e.effectiveMemberReservationMaxDurationLocked(),
		DiscoveredModels:             slices.Clone(e.discoveredModels),
		StaleModels:                  e.staleModelsLocked(),
		ModelMemberEnabled:           make(map[string]bool, len(e.discoveredModels)),
		ModelKinds:                   maps.Clone(e.modelKinds),
		ModelContextWindows:          maps.Clone(e.modelContextWindows),
		ModelCapabilities:            maps.Clone(e.modelCapabilities),
		ModelUpstreams:               maps.Clone(e.modelUpstreams),
		UserModelAccess:              slices.Clone(e.state.UserModelAccess),
		ModelLastUsed:                maps.Clone(e.modelLastUsed),
		ActiveRequests:               make(map[ActiveKey]int),
		ActiveSecondsTotal:           make(map[ActiveKey]float64, len(e.completedSeconds)+len(e.active)),
		TotalActiveInFlight:          len(e.active),
		CountedActiveInFlight:        e.countedActiveLocked(),
		MaxConcurrentRequests:        e.cfg.Upstream.MaxConcurrentRequests,
		Upstream:                     e.upstream,
	}

	for _, m := range e.discoveredModels {
		snap.ModelMemberEnabled[m] = e.isModelEnabledForMemberLocked(m)
	}

	maps.Copy(snap.ActiveSecondsTotal, e.completedSeconds)
	activeByUser := e.populateActiveLocked(&snap, now)
	e.populateReservationLocked(&snap, now)
	e.populateUsersLocked(&snap, activeByUser, now)
	e.populateUpstreamsLocked(&snap)
	e.populateRuntimeLocked(&snap)
	if len(e.upstreamDefaultKinds) > 0 {
		for _, m := range snap.DiscoveredModels {
			if snap.ModelKinds[m] != "" {
				continue
			}
			if dk := e.upstreamDefaultKinds[snap.ModelUpstreams[m]]; dk != "" {
				if snap.ModelKinds == nil {
					snap.ModelKinds = make(map[string]string)
				}
				snap.ModelKinds[m] = dk
			}
		}
	}

	return snap
}

func (e *Engine) populateUpstreamsLocked(snap *Snapshot) {
	if len(e.upstreamHealth) == 0 {
		return
	}

	ids := make([]string, 0, len(e.upstreamHealth))
	for id := range e.upstreamHealth {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		if a == "default" {
			return -1
		}
		if b == "default" {
			return 1
		}

		return strings.Compare(a, b)
	})

	snap.Upstreams = make([]NamedUpstreamHealth, 0, len(ids))
	allHealthy := true
	totalModels := 0
	var latest time.Time
	var errs []string

	for _, id := range ids {
		entry := e.upstreamHealth[id]
		snap.Upstreams = append(snap.Upstreams, entry)
		if !entry.Healthy {
			allHealthy = false
			if entry.LastError != "" {
				label := entry.Name
				if label == "" {
					label = id
				}
				errs = append(errs, label+": "+entry.LastError)
			}
		}
		totalModels += entry.ModelCount
		if entry.LastCheck.After(latest) {
			latest = entry.LastCheck
		}
	}

	snap.Upstream = UpstreamHealth{
		Healthy:    allHealthy,
		LastCheck:  latest,
		LastError:  strings.Join(errs, " | "),
		ModelCount: totalModels,
	}
}

func (e *Engine) staleModelsLocked() []string {
	discovered := make(map[string]struct{}, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		discovered[m] = struct{}{}
	}

	var stale []string
	for m := range e.state.ModelMemberEnabled {
		if _, ok := discovered[m]; !ok {
			stale = append(stale, m)
		}
	}

	slices.Sort(stale)

	return stale
}

func (e *Engine) populateActiveLocked(snap *Snapshot, now time.Time) map[string]map[string]struct{} {
	activeByUser := make(map[string]map[string]struct{})
	reqList := make([]ActiveRequestSnapshot, 0, len(e.active))

	for _, req := range e.active {
		uName := req.userName
		key := ActiveKey{User: uName, Client: req.metricsClientID, Model: req.model}
		snap.ActiveRequests[key]++

		if elapsed := now.Sub(req.startedAt).Seconds(); elapsed > 0 {
			snap.ActiveSecondsTotal[key] += elapsed
		}

		if activeByUser[req.userID] == nil {
			activeByUser[req.userID] = make(map[string]struct{})
		}

		activeByUser[req.userID][req.model] = struct{}{}
		var firstTokAt time.Time
		if ns := req.firstTokenUnixNs.Load(); ns > 0 {
			firstTokAt = time.Unix(0, ns).UTC()
		}
		streamed := req.streamedTokens.Load()
		if streamed > 0 || !firstTokAt.IsZero() {
			snap.LiveStreamingRequests++
			snap.LiveStreamedTokens += streamed
		}
		reqList = append(reqList, ActiveRequestSnapshot{
			ID:             req.id,
			UserID:         req.userID,
			UserName:       uName,
			ClientID:       req.clientID,
			Model:          req.model,
			StartedAt:      req.startedAt,
			FirstTokenAt:   firstTokAt,
			StreamedTokens: streamed,
		})
	}

	slices.SortFunc(reqList, func(a, b ActiveRequestSnapshot) int {
		if a.StartedAt.Before(b.StartedAt) {
			return -1
		}

		if a.StartedAt.After(b.StartedAt) {
			return 1
		}

		if a.ID < b.ID {
			return -1
		}

		if a.ID > b.ID {
			return 1
		}

		return 0
	})
	snap.ActiveRequestList = reqList

	return activeByUser
}

func (e *Engine) populateReservationLocked(snap *Snapshot, now time.Time) {
	snap.Maintenance = e.state.Maintenance
	snap.MaintenanceReason = e.state.MaintenanceReason

	if res := e.state.Reservation; res != nil && !now.Before(res.StartAt) {
		snap.ReservationState = ReservationManual
		snap.ReservationHolderID = res.UserID
		snap.ReservationHolder = e.cfg.Users[res.UserID].Name
		snap.ReservationPreset = res.Preset
		snap.ReservationReason = res.Reason
		snap.ReservationStartAt = res.StartAt
		snap.ReservationSelfReserved = res.SelfReserved
		snap.ReservationUntil = -1
		if res.EndAt != nil {
			snap.ReservationUntil = res.EndAt.Unix()
			snap.ReservationCanExtend = true
		}

		return
	}

	if e.autoReserve == nil {
		return
	}

	snap.ReservationState = ReservationAutoReserve
	snap.ReservationHolderID = e.autoReserve.userID
	snap.ReservationHolder = e.cfg.Users[e.autoReserve.userID].Name
	snap.AutoReserveActive = e.autoReserve.activeClients > 0
	snap.AutoReserveHolderCooldown = e.userAutoReserveCooldownLocked(e.autoReserve.userID)
	snap.ReservationUntil = e.autoReserveUntilLocked(now).Unix()
}

func (e *Engine) populateUsersLocked(
	snap *Snapshot,
	activeByUser map[string]map[string]struct{},
	now time.Time,
) {
	clientsByUser := make(map[string][]ClientSummary)
	for cid, cl := range e.cfg.Clients {
		clientsByUser[cl.User] = append(clientsByUser[cl.User], ClientSummary{
			ID:          cid,
			AutoReserve: cl.AutoReserve,
		})
	}
	for cid, rc := range e.state.RuntimeClients {
		if e.suppressedClientIDs[cid] {
			continue
		}
		clientsByUser[rc.User] = append(clientsByUser[rc.User], ClientSummary{
			ID:          cid,
			AutoReserve: false,
			Key: &ClientKeySummary{
				Name:      rc.Name,
				Prefix:    rc.Prefix,
				CreatedAt: rc.CreatedAt,
			},
		})
	}

	for uid := range clientsByUser {
		slices.SortFunc(clientsByUser[uid], func(a, b ClientSummary) int {
			return strings.Compare(a.ID, b.ID)
		})
	}

	for _, uid := range e.cfg.SortedUserIDs() {
		u := e.cfg.Users[uid]
		p := e.state.UserPauses[uid]
		state := e.userAccessStateLocked(uid, *snap, now)

		models := make([]string, 0, len(activeByUser[uid]))
		for m := range activeByUser[uid] {
			models = append(models, m)
		}

		slices.Sort(models)

		var pausePreset string
		var pauseUntil *time.Time
		var pauseReason string
		if p != nil {
			pausePreset = p.Preset
			pauseUntil = p.Until
			pauseReason = p.Reason
		}

		cooldown := e.userAutoReserveCooldownLocked(uid)
		snap.Users = append(snap.Users, UserSnapshot{
			ID:                        uid,
			Name:                      u.Name,
			Role:                      u.Role,
			AccessState:               state,
			AvailableAt:               e.earliestAvailableLocked(uid, now),
			PausePreset:               pausePreset,
			PauseUntil:                pauseUntil,
			PauseReason:               pauseReason,
			AutoReserveEnabled:        cooldown > 0,
			AutoReserveCooldown:       cooldown,
			AutoReserveCustomCooldown: e.userAutoReserveCustomCooldownLocked(uid),
			AutoReservePreset:         formatDurationPreset(cooldown),
			SelfReserveEnabled:        e.userSelfReserveEnabledLocked(uid),
			Provisioned:               e.provisionedUsers[uid],
			ActiveModels:              models,
			Clients:                   clientsByUser[uid],
			LastActive:                e.userLastActive[uid],
			SessionRequests:           e.userSessionReqs[uid],
			SessionTokens:             e.userSessionToks[uid],
			Budgets:                   e.userBudgetStatusesLocked(uid, now, true),
		})
	}
}

func (e *Engine) userAccessStateLocked(uid string, snap Snapshot, now time.Time) AccessState {
	if snap.ReservationState == ReservationManual {
		if snap.ReservationHolderID == uid {
			return AccessHoldingReservation
		}

		return AccessDeniedReservation
	}

	if snap.ReservationState == ReservationAutoReserve && snap.ReservationHolderID != uid {
		if e.blockedByAutoReserveLocked(uid) {
			return AccessDeniedAutoReserve
		}
	}

	if blocked, until := e.isUserBlockedLocked(uid, now); blocked {
		if until != nil {
			return AccessDeniedBlocked
		}

		return AccessDeniedBlockedIndef
	}

	if snap.ReservationState == ReservationAutoReserve && snap.ReservationHolderID == uid {
		return AccessHoldingAutoReserve
	}

	return AccessAllowed
}

func buildModelInfo(mc config.ModelConfig) (ModelInfo, bool) {
	if mc.URL == "" && len(mc.Tags) == 0 && !mc.Scores.HasAny() {
		return ModelInfo{}, false
	}

	mi := ModelInfo{URL: config.RedactURLKeepQuery(mc.URL)}
	if len(mc.Tags) > 0 {
		mi.Tags = slices.Clone(mc.Tags)
	}

	if mc.Scores.HasAny() {
		sc := mc.Scores
		mi.Scores = &sc
	}

	return mi, true
}

// StatusForUser returns the caller's own effective availability and allowed models.
func (e *Engine) StatusForUser(userID, clientID string) UserStatus {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	u := e.cfg.Users[userID]
	var snap Snapshot
	e.populateReservationLocked(&snap, now)
	access := e.userAccessStateLocked(userID, snap, now)
	availUnix := e.earliestAvailableLocked(userID, now)

	models := make([]string, 0, len(e.discoveredModels))
	var modelInfo map[string]ModelInfo
	for _, m := range e.discoveredModels {
		if !e.isModelAllowedForUserLocked(userID, m) {
			continue
		}

		models = append(models, m)
		if mi, ok := buildModelInfo(e.cfg.Models[m]); ok {
			if modelInfo == nil {
				modelInfo = make(map[string]ModelInfo)
			}

			modelInfo[m] = mi
		}
	}

	out := UserStatus{
		User:      u.Name,
		Client:    clientID,
		Role:      string(u.Role),
		Models:    models,
		ModelInfo: modelInfo,
		Budgets:   e.userBudgetStatusesLocked(userID, now, true),
	}
	if maxConc := e.cfg.Upstream.MaxConcurrentRequests; maxConc > 0 {
		active := e.countedActiveLocked()
		out.MaxConcurrentRequests = maxConc
		out.ActiveRequests = &active
	}

	if e.state.Maintenance {
		out.Status = "maintenance"
		out.Available = false
		out.Reason = e.state.MaintenanceReason
		out.Indefinite = true

		return out
	}

	switch access {
	case AccessAllowed:
		out.Status = "available"
		out.Available = true
	case AccessHoldingReservation:
		out.Status = "holding_reservation"
		out.Available = true
		out.Holder = snap.ReservationHolder
		out.Reason = snap.ReservationReason
	case AccessHoldingAutoReserve:
		out.Status = "holding_auto_reserve"
		out.Available = true
		out.Holder = snap.ReservationHolder
	case AccessDeniedReservation:
		out.Status = "reserved"
		out.Holder = snap.ReservationHolder
		out.Reason = snap.ReservationReason
	case AccessDeniedAutoReserve:
		out.Status = "auto_reserved"
		out.Holder = snap.ReservationHolder
	case AccessDeniedBlocked, AccessDeniedBlockedIndef:
		out.Status = "paused"
		if p := e.state.UserPauses[userID]; p != nil {
			out.Reason = p.Reason
		}
	}

	if out.Available {
		if blocked, bs, bAvail := e.checkBudgetsLocked(userID, now); blocked {
			out.Status = "budget_exhausted"
			out.Available = false
			out.Reason = bs.Label + " exhausted"
			if bAvail > 0 {
				ts := time.Unix(bAvail, 0).UTC().Format(time.RFC3339)
				out.AvailableAt = &ts
			}

			return out
		}
	}

	if !out.Available {
		if availUnix > 0 {
			if blocked, _, bAvail := e.checkBudgetsLocked(userID, now); blocked && bAvail > availUnix {
				availUnix = bAvail
			}
		}
		switch {
		case availUnix < 0:
			out.Indefinite = true
		case availUnix > 0:
			ts := time.Unix(availUnix, 0).UTC().Format(time.RFC3339)
			out.AvailableAt = &ts
		}
	}

	return out
}

func sanitizeReason(raw string) string {
	var b strings.Builder
	prevSpace := true
	runes := 0

	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			r = ' '
		}

		if r == ' ' {
			if prevSpace {
				continue
			}

			prevSpace = true
		} else {
			prevSpace = false
		}

		if runes >= 120 {
			break
		}

		b.WriteRune(r)
		runes++
	}

	return strings.TrimSpace(b.String())
}

func formatMaintenanceDenied(reason string) string {
	if reason != "" {
		return fmt.Sprintf("Server is in maintenance mode (%s)", reason)
	}

	return "Server is in maintenance mode"
}

func formatReservationDenied(holder string, endAt *time.Time, reason string) string {
	var base string
	if endAt == nil {
		base = fmt.Sprintf("Server is reserved for %s indefinitely", holder)
	} else {
		base = fmt.Sprintf("Server is reserved for %s until %s", holder, endAt.UTC().Format(time.RFC3339))
	}

	if reason != "" {
		return fmt.Sprintf("%s (%s)", base, reason)
	}

	return base
}

func formatBlockedDenied(until *time.Time, reason string) string {
	var base string
	if until == nil {
		base = "Access is currently paused"
	} else {
		base = "Access is paused until " + until.UTC().Format(time.RFC3339)
	}

	if reason != "" {
		return fmt.Sprintf("%s (%s)", base, reason)
	}

	return base
}
