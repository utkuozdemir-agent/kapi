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

// GroupCapacityOverride stores persisted runtime concurrency and fair-queue overrides for one group.
type GroupCapacityOverride struct {
	MaxConcurrentRequests int    `yaml:"max_concurrent_requests"`
	MaxQueuedRequests     int    `yaml:"max_queued_requests"`
	QueueTimeout          string `yaml:"queue_timeout,omitempty"`
}

// PersistedState is atomically written to state.yaml.
type PersistedState struct {
	Maintenance                  bool                             `yaml:"maintenance,omitempty"`
	MaintenanceReason            string                           `yaml:"maintenance_reason,omitempty"`
	Reservation                  *Reservation                     `yaml:"reservation,omitempty"`
	Reservations                 map[string]*Reservation          `yaml:"reservations,omitempty"`
	GroupCapacityOverrides       map[string]GroupCapacityOverride `yaml:"group_capacity_overrides,omitempty"`
	UserPauses                   map[string]*UserPause            `yaml:"user_pauses,omitempty"`
	ModelMemberEnabled           map[string]bool                  `yaml:"model_member_enabled,omitempty"`
	ModelMemberChangedAt         map[string]time.Time             `yaml:"model_member_changed_at,omitempty"`
	UserModelAccess              []UserModelAccessRule            `yaml:"user_model_access,omitempty"`
	UserAutoReserveEnabled       map[string]bool                  `yaml:"user_auto_reserve_enabled,omitempty"`
	UserAutoReserveCooldown      map[string]string                `yaml:"user_auto_reserve_cooldown,omitempty"`
	MemberReservationMaxDuration string                           `yaml:"member_reservation_max_duration,omitempty"`
	UserSelfReserveEnabled       map[string]bool                  `yaml:"user_self_reserve_enabled,omitempty"`
	BudgetResetAt                map[string]time.Time             `yaml:"budget_reset_at,omitempty"`
	RuntimeUsers                 map[string]RuntimeUser           `yaml:"runtime_users,omitempty"`
	RuntimeClients               map[string]RuntimeClient         `yaml:"runtime_clients,omitempty"`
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
	groupID           string
	upstreamID        string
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
	Group             string
	Upstream          string
	Kind              string
	BodyBytes         int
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
	AdminMessage         string // Optional internal/admin detail (e.g. reservation holder name). Never sent to denied clients.
	AvailableAt          int64  // 0 = now, -1 = indefinite, >0 = unix seconds
	RetryAfterSeconds    int    // >0 only for short retryable denials (always <= 60)
	NoRetry              bool   // true sets x-should-retry: false
	ConcurrencyLimit     int    // >0 when upstream concurrency cap applies to this request
	ConcurrencyAvailable int
}

// Lease tracks an admitted in-flight request. Call Release when upstream work finishes.
type Lease struct {
	engine       *Engine
	id           uint64
	req          *activeReq
	startedAt    time.Time
	autoReserved bool
	released     bool
	mu           sync.Mutex
}

// StartedAt returns when the request was admitted under the policy lock.
func (l *Lease) StartedAt() time.Time {
	if l == nil {
		return time.Time{}
	}

	return l.startedAt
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
	Group          string
	Upstream       string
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

// UserGroupStatus summarizes one contention group in GET /v1/kapi/status.
type UserGroupStatus struct {
	ID                    string  `json:"id"`
	Name                  string  `json:"name"`
	Status                string  `json:"status"`
	Available             bool    `json:"available"`
	Holder                string  `json:"holder,omitempty"`
	Reason                string  `json:"reason,omitempty"`
	AvailableAt           *string `json:"available_at,omitempty"`
	Indefinite            bool    `json:"indefinite,omitempty"`
	MaxConcurrentRequests int     `json:"max_concurrent_requests,omitempty"`
	ActiveRequests        *int    `json:"active_requests,omitempty"`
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
	Groups                []UserGroupStatus    `json:"groups,omitempty"`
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

// QueuedRequestSnapshot captures one request waiting in a group's fair queue.
type QueuedRequestSnapshot struct {
	ID        uint64
	UserID    string
	UserName  string
	ClientID  string
	Model     string
	Group     string
	Upstream  string
	QueuedAt  time.Time
	TimeoutAt time.Time
}

// GroupSnapshot is the point-in-time state of one contention group.
type GroupSnapshot struct {
	ID                        string
	Name                      string
	AutoReserve               bool
	MaxConcurrentRequests     int
	MaxQueuedRequests         int
	QueueTimeout              time.Duration
	CapacityOverridden        bool
	CountedActiveInFlight     int
	TotalActiveInFlight       int
	QueuedRequests            int
	AutoReserveMaxUntil       *time.Time
	ReservationState          ReservationState
	ReservationHolderID       string
	ReservationHolder         string
	ReservationUntil          int64
	ReservationPreset         string
	ReservationReason         string
	ReservationCanExtend      bool
	ReservationStartAt        time.Time
	ReservationSelfReserved   bool
	AutoReserveActive         bool
	AutoReserveHolderCooldown time.Duration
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
	AutoReserveMaxUntil          *time.Time
	MemberReservationMaxDuration time.Duration
	Groups                       []GroupSnapshot
	GroupUserAccess              map[string]map[string]AccessState
	Users                        []UserSnapshot
	DiscoveredModels             []string
	StaleModels                  []string
	ModelMemberEnabled           map[string]bool
	ModelMemberChangedAt         map[string]time.Time
	ModelKinds                   map[string]string
	ModelContextWindows          map[string]int
	ModelCapabilities            map[string]config.ModelCapabilities
	ModelUpstreams               map[string]string
	ModelUpstreamLists           map[string][]string
	UserModelAccess              []UserModelAccessRule
	ModelLastUsed                map[string]time.Time
	ActiveRequests               map[ActiveKey]int
	ActiveRequestList            []ActiveRequestSnapshot
	QueuedRequests               []QueuedRequestSnapshot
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
	UpstreamModelRuntime         map[string]map[string]ModelRuntime
}

type groupUserKey struct {
	group string
	user  string
}

// Engine enforces all kapi access policies, persists runtime state, and tracks in-flight requests.
type Engine struct {
	mu        sync.Mutex
	cfg       config.Config
	stateFile string
	now       func() time.Time

	groups                  []config.NamedGroup
	groupMap                map[string]config.NamedGroup
	upstreamGroups          map[string]string
	state                   PersistedState
	autoReserve             map[string]*autoReserveState
	memberAutoCooldownUntil map[groupUserKey]time.Time
	discoveredModels        []string
	modelKinds              map[string]string
	modelContextWindows     map[string]int
	modelCapabilities       map[string]config.ModelCapabilities
	modelUpstreams          map[string]string
	modelUpstreamLists      map[string][]string
	upstreamDefaultKinds    map[string]string
	nextReqID               uint64
	active                  map[uint64]*activeReq
	completedSeconds        map[ActiveKey]float64
	drainCh                 chan struct{}
	waiters                 map[string][]*queueWaiter
	queuedBodyBytes         int64
	groupEWMA               map[string]*ewmaDuration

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

	groups := cfg.ResolvedGroups()
	groupMap := make(map[string]config.NamedGroup, len(groups))
	for _, g := range groups {
		groupMap[g.ID] = g
	}
	upstreamGroups := make(map[string]string)
	upstreamDefaultKinds := make(map[string]string)
	for _, nu := range cfg.ResolvedUpstreams() {
		upstreamGroups[nu.ID] = nu.Config.Group
		if k := config.NormalizeModelKind(nu.Config.DefaultModelKind); k != "" {
			upstreamDefaultKinds[nu.ID] = k
		}
	}

	e := &Engine{
		cfg:                     cfg,
		stateFile:               stateFile,
		now:                     now,
		groups:                  groups,
		groupMap:                groupMap,
		upstreamGroups:          upstreamGroups,
		autoReserve:             make(map[string]*autoReserveState),
		memberAutoCooldownUntil: make(map[groupUserKey]time.Time),
		active:                  make(map[uint64]*activeReq),
		completedSeconds:        make(map[ActiveKey]float64),
		drainCh:                 make(chan struct{}),
		waiters:                 make(map[string][]*queueWaiter),
		groupEWMA:               make(map[string]*ewmaDuration),
		userLastActive:          make(map[string]time.Time),
		userSessionReqs:         make(map[string]int64),
		userSessionToks:         make(map[string]int64),
		modelLastUsed:           make(map[string]time.Time),
		modelKinds:              make(map[string]string),
		modelContextWindows:     make(map[string]int),
		modelUpstreams:          make(map[string]string),
		modelUpstreamLists:      make(map[string][]string),
		upstreamDefaultKinds:    upstreamDefaultKinds,
		upstreamHealth:          make(map[string]NamedUpstreamHealth),
		upstreamRuntime:         make(map[string]UpstreamRuntime),
		budgetDefs:              buildBudgetDefs(cfg),
		budgetBuckets:           make(map[string][]budgetBucket),
		state: PersistedState{
			Reservations:            make(map[string]*Reservation),
			UserPauses:              make(map[string]*UserPause),
			ModelMemberEnabled:      make(map[string]bool),
			ModelMemberChangedAt:    make(map[string]time.Time),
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
	groupWarnings := e.ensureDefaults()
	clientWarnings := e.reconcileRuntimeClients()
	e.startupWarnings = slices.Concat(userWarnings, groupWarnings, clientWarnings)

	return e, nil
}

func (e *Engine) isMultiGroup() bool {
	return len(e.groups) > 1
}

func (e *Engine) soleGroupID() string {
	if len(e.groups) > 0 {
		return e.groups[0].ID
	}

	return "default"
}

func (e *Engine) resolveGroupIDLocked(raw string) (string, error) {
	gid := strings.ToLower(strings.TrimSpace(raw))
	if gid == "" {
		if e.isMultiGroup() {
			return "", ErrGroupRequired
		}

		return e.soleGroupID(), nil
	}
	if len(e.groupMap) == 0 && gid == "default" {
		return gid, nil
	}
	if _, ok := e.groupMap[gid]; !ok {
		return "", fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	return gid, nil
}

func (e *Engine) groupNameLocked(gid string) string {
	if g, ok := e.groupMap[gid]; ok && g.Name != "" {
		return g.Name
	}

	return gid
}

func (e *Engine) groupTargetLabelLocked(gid string) string {
	if !e.isMultiGroup() {
		return "Server"
	}

	return "Group " + e.groupNameLocked(gid)
}

func (e *Engine) migrateLegacyReservationsLocked() []string {
	var warnings []string

	if e.state.Reservations == nil {
		e.state.Reservations = make(map[string]*Reservation)
	}
	if len(e.state.Reservations) == 0 && e.state.Reservation != nil {
		if _, hasDefault := e.groupMap["default"]; hasDefault || len(e.groups) == 0 {
			e.state.Reservations["default"] = e.state.Reservation
		} else if !e.isMultiGroup() {
			e.state.Reservations[e.groups[0].ID] = e.state.Reservation
		} else {
			warnings = append(
				warnings,
				"state.yaml contained a legacy singular reservation, which was dropped because multiple non-default groups are configured",
			)
		}
	}
	e.state.Reservation = nil

	if len(e.groupMap) == 0 {
		return warnings
	}

	for gid := range e.state.Reservations {
		if _, ok := e.groupMap[gid]; !ok {
			delete(e.state.Reservations, gid)
			warnings = append(
				warnings,
				fmt.Sprintf("state.yaml contained a reservation for unknown group %q, which was dropped", gid),
			)
		}
	}

	return warnings
}

func (e *Engine) ensureDefaults() []string {
	warnings := e.migrateLegacyReservationsLocked()

	if e.state.UserPauses == nil {
		e.state.UserPauses = make(map[string]*UserPause)
	}

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	if e.state.ModelMemberChangedAt == nil {
		e.state.ModelMemberChangedAt = make(map[string]time.Time)
	}

	if e.state.UserAutoReserveCooldown == nil {
		e.state.UserAutoReserveCooldown = make(map[string]string)
	}

	if e.state.UserSelfReserveEnabled == nil {
		e.state.UserSelfReserveEnabled = make(map[string]bool)
	}

	warnings = append(warnings, e.validateGroupCapacityOverridesLocked()...)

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

	return warnings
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

	out := e.state
	out.Reservation = nil

	data, err := yaml.Marshal(&out)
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

func (e *Engine) releaseAutoReserveAtCapLocked(groupID string, ar *autoReserveState, now time.Time) {
	uid := ar.userID
	delete(e.autoReserve, groupID)
	if e.cfg.Policy.MemberAutoReserveReacquireCooldown > 0 {
		until := ar.maxUntil.Add(e.cfg.Policy.MemberAutoReserveReacquireCooldown)
		if now.Before(until) {
			e.memberAutoCooldownUntil[groupUserKey{group: groupID, user: uid}] = until
		}
	}
}

func (e *Engine) expireLocked(now time.Time) {
	for gid, res := range e.state.Reservations {
		if res != nil && res.EndAt != nil && !now.Before(*res.EndAt) {
			delete(e.state.Reservations, gid)
		}
	}

	for key, until := range e.memberAutoCooldownUntil {
		if !now.Before(until) {
			delete(e.memberAutoCooldownUntil, key)
		}
	}

	for gid, ar := range e.autoReserve {
		if ar == nil {
			delete(e.autoReserve, gid)
			continue
		}
		idleExpired := ar.activeClients == 0 &&
			(ar.maxUntil.IsZero() || ar.until.Before(ar.maxUntil)) &&
			!now.Before(ar.until)
		switch {
		case idleExpired:
			delete(e.autoReserve, gid)
		case !ar.maxUntil.IsZero() && !now.Before(ar.maxUntil):
			e.releaseAutoReserveAtCapLocked(gid, ar, now)
		}
	}

	for id, p := range e.state.UserPauses {
		if p != nil && p.Until != nil && !now.Before(*p.Until) {
			delete(e.state.UserPauses, id)
		}
	}

	e.pruneBudgetResetsLocked(now)
}

func (e *Engine) blockedByAutoReserveInGroupLocked(groupID, userID string) bool {
	ar := e.autoReserve[groupID]
	if ar == nil || ar.userID == userID {
		return false
	}

	if e.cfg.Users[userID].Role == config.RoleAdmin && ar.role != config.RoleAdmin {
		return false
	}

	return true
}

func (e *Engine) autoReserveUntilInGroupLocked(groupID string, now time.Time) time.Time {
	ar := e.autoReserve[groupID]
	if ar == nil {
		return time.Time{}
	}

	if ar.activeClients > 0 {
		cooldown := e.userAutoReserveCooldownLocked(ar.userID)
		if cooldown <= 0 {
			cooldown = e.cfg.Policy.AutoReserveCooldown
		}

		return clampAutoReserveUntil(ar, now.Add(cooldown))
	}

	return ar.until
}

func (e *Engine) releaseIdleAutoReservesForUserLocked(userID, exceptGroup string) {
	for gid, ar := range e.autoReserve {
		if gid == exceptGroup || ar == nil {
			continue
		}
		if ar.userID == userID && ar.activeClients == 0 {
			delete(e.autoReserve, gid)
		}
	}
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

func (e *Engine) totalActiveInGroupLocked(groupID string) int {
	n := 0
	for _, req := range e.active {
		if groupID == "" || req.groupID == groupID {
			n++
		}
	}

	return n
}

func (e *Engine) countedActiveInGroupLocked(groupID string) int {
	n := 0
	for _, req := range e.active {
		if !req.exemptConcurrency && (groupID == "" || req.groupID == groupID) {
			n++
		}
	}

	return n
}

func (e *Engine) groupAutoReserveAllowedLocked(groupID string) bool {
	if g, ok := e.groupMap[groupID]; ok {
		return g.AutoReserve
	}

	return true
}

func (e *Engine) validateGroupCapacityOverridesLocked() []string {
	if e.state.GroupCapacityOverrides == nil {
		e.state.GroupCapacityOverrides = make(map[string]GroupCapacityOverride)

		return nil
	}

	var warnings []string
	for gid, ov := range e.state.GroupCapacityOverrides {
		cfgGroup, ok := e.groupMap[gid]
		if !ok {
			delete(e.state.GroupCapacityOverrides, gid)
			warnings = append(warnings, fmt.Sprintf("ignoring state.yaml capacity override for unknown group %q", gid))

			continue
		}

		var parsedTimeout time.Duration
		if raw := strings.TrimSpace(ov.QueueTimeout); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				delete(e.state.GroupCapacityOverrides, gid)
				warnings = append(
					warnings,
					fmt.Sprintf(
						"ignoring state.yaml capacity override for group %q: invalid queue_timeout %q",
						gid,
						ov.QueueTimeout,
					),
				)

				continue
			}
			parsedTimeout = d
		}

		if err := validateGroupCapacity(ov.MaxConcurrentRequests, ov.MaxQueuedRequests, parsedTimeout); err != nil {
			delete(e.state.GroupCapacityOverrides, gid)
			warnings = append(warnings, fmt.Sprintf("ignoring state.yaml capacity override for group %q: %v", gid, err))

			continue
		}

		cfgTimeout := normalizeQueueTimeout(cfgGroup.MaxQueuedRequests, cfgGroup.QueueTimeout)
		effTimeout := normalizeQueueTimeout(ov.MaxQueuedRequests, parsedTimeout)
		if ov.MaxConcurrentRequests == cfgGroup.MaxConcurrentRequests &&
			ov.MaxQueuedRequests == cfgGroup.MaxQueuedRequests &&
			effTimeout == cfgTimeout {
			delete(e.state.GroupCapacityOverrides, gid)

			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"state.yaml capacity override is active for group %q (max_concurrent=%d, max_queued=%d, queue_timeout=%s)",
			gid,
			ov.MaxConcurrentRequests,
			ov.MaxQueuedRequests,
			effTimeout,
		))
	}

	return warnings
}

func normalizeQueueTimeout(maxQueued int, timeout time.Duration) time.Duration {
	if maxQueued <= 0 {
		return 0
	}
	if timeout <= 0 {
		return defaultQueueTimeout
	}

	return timeout
}

func validateGroupCapacity(maxConc, maxQueued int, queueTimeout time.Duration) error {
	if maxConc < 0 {
		return fmt.Errorf("%w: max_concurrent_requests must be >= 0", ErrInvalidCapacity)
	}
	if maxQueued < 0 {
		return fmt.Errorf("%w: max_queued_requests must be >= 0", ErrInvalidCapacity)
	}
	if maxQueued > 0 && maxConc <= 0 {
		return fmt.Errorf("%w: max_queued_requests requires max_concurrent_requests > 0", ErrInvalidCapacity)
	}
	if queueTimeout < 0 {
		return fmt.Errorf("%w: queue_timeout must be >= 0", ErrInvalidCapacity)
	}

	return nil
}

func parseOverrideTimeout(raw string) time.Duration {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d <= 0 {
		return 0
	}

	return d
}

func (e *Engine) effectiveGroupLocked(groupID string) (config.NamedGroup, bool) {
	g, ok := e.groupMap[groupID]
	if !ok {
		return config.NamedGroup{}, false
	}
	if ov, hasOv := e.state.GroupCapacityOverrides[groupID]; hasOv {
		g.MaxConcurrentRequests = ov.MaxConcurrentRequests
		g.MaxQueuedRequests = ov.MaxQueuedRequests
		g.QueueTimeout = normalizeQueueTimeout(ov.MaxQueuedRequests, parseOverrideTimeout(ov.QueueTimeout))

		return g, true
	}

	g.QueueTimeout = normalizeQueueTimeout(g.MaxQueuedRequests, g.QueueTimeout)

	return g, true
}

func (e *Engine) allocateReqIDLocked(reuseReqID uint64) uint64 {
	if reuseReqID > 0 {
		return reuseReqID
	}
	e.nextReqID++

	return e.nextReqID
}

func (e *Engine) groupMaxConcurrentLocked(groupID string) int {
	if g, ok := e.effectiveGroupLocked(groupID); ok {
		return g.MaxConcurrentRequests
	}

	return e.cfg.Upstream.MaxConcurrentRequests
}

func isUtilityModelKind(kind string) bool {
	switch config.NormalizeModelKind(kind) {
	case string(config.ModelKindEmbedding), string(config.ModelKindRerank), string(config.ModelKindDecision):
		return true
	default:
		return false
	}
}

// ResolvedModelKind returns the effective kind for a model on the given upstream,
// falling back to "chat" when no kind is configured or discovered.
func (e *Engine) ResolvedModelKind(model, upstreamID string) string {
	e.mu.Lock()
	defer e.mu.Unlock()

	if k := e.resolvedModelKindLocked(model, upstreamID); k != "" {
		return k
	}

	return string(config.ModelKindChat)
}

func (e *Engine) resolvedModelKindLocked(model, upstreamID string) string {
	norm := e.normalizeModelLocked(model)
	if k := strings.TrimSpace(e.cfg.Models[model].Kind); k != "" {
		return k
	}
	if k := e.modelKinds[norm]; k != "" {
		return k
	}
	uid := upstreamID
	if uid == "" {
		uid = e.modelUpstreams[norm]
	}
	if uid != "" {
		if rt, ok := e.upstreamRuntime[uid]; ok && rt.Error == "" {
			if mr, found := rt.Models[norm]; found && mr.Kind != "" {
				return mr.Kind
			}
		}
		if k := e.upstreamDefaultKinds[uid]; k != "" {
			return k
		}
	}

	return ""
}

func nextCapacityRetryAfterSecs() int {
	span := maxRetryAfterSecs - minRetryAfterSecs + 1
	return minRetryAfterSecs + rand.IntN(span) //nolint:gosec // Non-cryptographic retry jitter.
}

func (e *Engine) resolveAdmitGroupLocked(model string, opts AdmitOptions) string {
	if groupID := strings.ToLower(strings.TrimSpace(opts.Group)); groupID != "" {
		return groupID
	}
	if opts.Upstream != "" && e.upstreamGroups[opts.Upstream] != "" {
		return e.upstreamGroups[opts.Upstream]
	}
	norm := e.normalizeModelLocked(model)
	if uid := e.modelUpstreams[norm]; uid != "" && e.upstreamGroups[uid] != "" {
		return e.upstreamGroups[uid]
	}

	return e.soleGroupID()
}

// AdmitWithOptions atomically evaluates access policy and group concurrency limits.
func (e *Engine) AdmitWithOptions(
	userID, clientID, model string,
	cancel context.CancelFunc,
	opts AdmitOptions,
) (Decision, *Lease) {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.admitLocked(userID, clientID, model, cancel, opts, e.now(), false, 0)
}

func (e *Engine) admitLocked(
	userID, clientID, model string,
	cancel context.CancelFunc,
	opts AdmitOptions,
	now time.Time,
	fromQueue bool,
	reuseReqID uint64,
) (Decision, *Lease) {
	e.expireLocked(now)

	groupID := e.resolveAdmitGroupLocked(model, opts)
	targetLabel := e.groupTargetLabelLocked(groupID)

	user, ok := e.cfg.Users[userID]
	if !ok {
		return Decision{
			HTTPStatus: http.StatusUnauthorized,
			Reason:     "unknown_user",
			Message:    "unknown user",
		}, nil
	}

	clientOwner, clientAutoReserve, metricsClientID, ok := e.clientLocked(clientID)
	if !ok || clientOwner != userID {
		return Decision{
			HTTPStatus: http.StatusUnauthorized,
			Reason:     "unknown_client",
			Message:    "unknown client",
		}, nil
	}

	// Step 0: Maintenance drain mode stops all new admissions while letting in-flight requests finish.
	if e.state.Maintenance {
		return e.maintenanceDeniedDecisionLocked(), nil
	}

	// Step 1: Active manual Reservation on the target group.
	var holdsManual bool
	if res := e.state.Reservations[groupID]; res != nil && !now.Before(res.StartAt) {
		if res.UserID != userID {
			holderName := e.cfg.Users[res.UserID].Name
			avail := e.earliestAvailableInGroupLocked(groupID, userID, now)
			clientReason := res.Reason
			if res.SelfReserved {
				clientReason = ""
			}

			return Decision{
				HTTPStatus:   http.StatusServiceUnavailable,
				Reason:       "reservation",
				Message:      formatGroupReservationDenied(targetLabel, "", res.EndAt, clientReason),
				AdminMessage: formatGroupReservationDenied(targetLabel, holderName, res.EndAt, res.Reason),
				AvailableAt:  avail,
			}, nil
		}

		holdsManual = true
	}

	// Step 2: Active Auto-Reserve on the target group (admins always preempt member-held Auto-Reserve once admitted).
	preemptMemberAuto, deniedAuto := e.checkAutoReserveAdmissionLocked(
		groupID,
		targetLabel,
		userID,
		user.Role,
		holdsManual,
		now,
	)
	if deniedAuto != nil {
		return *deniedAuto, nil
	}

	// Step 3: Pause (holder of manual Reservation on THIS group is exempt for this group only).
	if !holdsManual {
		if blocked, until := e.isUserBlockedLocked(userID, now); blocked {
			avail := e.earliestAvailableInGroupLocked(groupID, userID, now)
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

	// Step 4.5: Group concurrency cap (checked before mutating Auto-Reserve).
	maxConc := e.groupMaxConcurrentLocked(groupID)
	if !opts.ExemptConcurrency && maxConc > 0 &&
		(e.countedActiveInGroupLocked(groupID) >= maxConc || (!fromQueue && len(e.waiters[groupID]) > 0)) {
		return e.capacityDeniedLocked(groupID, targetLabel, maxConc, now), nil
	}

	if preemptMemberAuto {
		delete(e.autoReserve, groupID)
	}

	// Step 5: Post-admission Auto-Reserve acquisition / extension.
	skipAutoReserve := opts.ExemptConcurrency ||
		!e.groupAutoReserveAllowedLocked(groupID) ||
		isUtilityModelKind(opts.Kind) ||
		isUtilityModelKind(e.resolvedModelKindLocked(model, opts.Upstream))
	acquiredAuto := e.acquireAutoReserveLocked(
		groupID,
		holdsManual || skipAutoReserve,
		userID,
		user.Role,
		clientAutoReserve,
		now,
	)

	reqID := e.allocateReqIDLocked(reuseReqID)
	req := &activeReq{
		id:                reqID,
		userID:            userID,
		clientID:          clientID,
		metricsClientID:   metricsClientID,
		model:             e.normalizeModelLocked(model),
		groupID:           groupID,
		upstreamID:        opts.Upstream,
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
		avail = max(maxConc-e.countedActiveInGroupLocked(groupID), 0)
	}

	return Decision{
		Allowed:              true,
		ConcurrencyLimit:     limit,
		ConcurrencyAvailable: avail,
	}, &Lease{
		engine:       e,
		id:           reqID,
		req:          req,
		startedAt:    req.startedAt,
		autoReserved: acquiredAuto != nil,
	}
}

func (e *Engine) checkAutoReserveAdmissionLocked(
	groupID, targetLabel, userID string,
	role config.Role,
	holdsManual bool,
	now time.Time,
) (bool, *Decision) {
	if holdsManual {
		return false, nil
	}
	ar := e.autoReserve[groupID]
	if ar == nil || ar.userID == userID {
		return false, nil
	}
	if role == config.RoleAdmin && ar.role != config.RoleAdmin {
		return true, nil
	}

	holderName := e.cfg.Users[ar.userID].Name
	avail := e.earliestAvailableInGroupLocked(groupID, userID, now)

	return false, &Decision{
		HTTPStatus:   http.StatusServiceUnavailable,
		Reason:       "auto_reserve",
		Message:      targetLabel + " is currently in use by another user (auto-reserved)",
		AdminMessage: fmt.Sprintf("%s is currently in use by %s (auto-reserved)", targetLabel, holderName),
		AvailableAt:  avail,
	}
}

func (e *Engine) budgetDenialLocked(userID string, now time.Time) (Decision, bool) {
	blocked, bs, availUnix := e.checkBudgetsLocked(userID, now)
	if !blocked {
		return Decision{}, false
	}

	e.releaseIdleAutoReservesForUserLocked(userID, "")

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
			User:   req.userID,
			Client: req.metricsClientID,
			Model:  req.model,
		}
		e.completedSeconds[key] += elapsed
		e.recordBudgetUsageLocked(req.userID, now, elapsedDur)
		if !req.exemptConcurrency {
			e.recordGroupDurationLocked(req.groupID, elapsed)
		}
	}

	e.releaseAutoReserveLocked(req, now)
	if blocked, _, _ := e.checkBudgetsLocked(req.userID, now); blocked {
		if req.autoReserve != nil {
			e.releaseIdleAutoReservesForUserLocked(req.userID, "")
		}
		if r := e.state.Reservations[req.groupID]; r != nil &&
			r.SelfReserved &&
			r.UserID == req.userID &&
			!e.userHasActiveRequestsInGroupLocked(req.userID, req.groupID) {
			delete(e.state.Reservations, req.groupID)
			if err := e.saveStateLocked(); err != nil {
				e.state.Reservations[req.groupID] = r
			}
		}
	}

	e.dispatchLocked(req.groupID, now)
	e.notifyDrainLocked()
}

func (e *Engine) acquireAutoReserveLocked(
	groupID string,
	skip bool,
	userID string,
	role config.Role,
	clientAutoReserve bool,
	now time.Time,
) *autoReserveState {
	if skip || !clientAutoReserve {
		return nil
	}

	cooldown := e.userAutoReserveCooldownLocked(userID)
	if cooldown <= 0 {
		return nil
	}

	if role != config.RoleAdmin && now.Before(e.memberAutoCooldownUntil[groupUserKey{group: groupID, user: userID}]) {
		return nil
	}

	// Clean session handover: release any idle Auto-Reserve held by this user on other groups.
	e.releaseIdleAutoReservesForUserLocked(userID, groupID)

	ar := e.autoReserve[groupID]
	if ar == nil || ar.userID != userID {
		ar = &autoReserveState{
			userID:    userID,
			role:      role,
			startedAt: now,
		}
		if role != config.RoleAdmin && e.cfg.Policy.MemberAutoReserveMaxDuration > 0 {
			ar.maxUntil = now.Add(e.cfg.Policy.MemberAutoReserveMaxDuration)
		}
		e.autoReserve[groupID] = ar
	}

	ar.activeClients++
	ar.until = clampAutoReserveUntil(ar, now.Add(cooldown))

	return ar
}

func (e *Engine) releaseAutoReserveLocked(req *activeReq, now time.Time) {
	ar := e.autoReserve[req.groupID]
	if req.autoReserve == nil || ar != req.autoReserve {
		return
	}

	if ar.activeClients > 0 {
		ar.activeClients--
	}

	if !ar.maxUntil.IsZero() && !now.Before(ar.maxUntil) {
		e.releaseAutoReserveAtCapLocked(req.groupID, ar, now)

		return
	}

	cooldown := e.userAutoReserveCooldownLocked(req.userID)
	if cooldown <= 0 {
		cooldown = e.cfg.Policy.AutoReserveCooldown
	}

	ar.until = clampAutoReserveUntil(ar, now.Add(cooldown))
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
	return e.HasOtherActiveRequestsInGroup("", excludeUserID)
}

// HasOtherActiveRequestsInGroup reports whether any other User currently has an in-flight request
// in groupID (or any group when groupID is empty).
func (e *Engine) HasOtherActiveRequestsInGroup(groupID, excludeUserID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, req := range e.active {
		if req.userID != excludeUserID && (groupID == "" || req.groupID == groupID) {
			return true
		}
	}

	return false
}

// WaitForDrain blocks until no other User has active requests, ctx cancels, or timeout expires.
func (e *Engine) WaitForDrain(ctx context.Context, excludeUserID string, timeout time.Duration) bool {
	return e.WaitForDrainInGroup(ctx, "", excludeUserID, timeout)
}

// WaitForDrainInGroup blocks until no other User has active requests in groupID (or any group
// when groupID is empty), ctx cancels, or timeout expires.
func (e *Engine) WaitForDrainInGroup(
	ctx context.Context,
	groupID, excludeUserID string,
	timeout time.Duration,
) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		e.mu.Lock()
		hasOther := false
		for _, req := range e.active {
			if req.userID != excludeUserID && (groupID == "" || req.groupID == groupID) {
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

// ValidateGroup returns nil if groupID is empty or matches a configured contention group,
// and ErrGroupNotFound otherwise.
func (e *Engine) ValidateGroup(groupID string) error {
	gid := strings.ToLower(strings.TrimSpace(groupID))
	if gid == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.groupMap) == 0 && gid == "default" {
		return nil
	}
	if _, ok := e.groupMap[gid]; !ok {
		return fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	return nil
}

// AbortRequests cancels in-flight requests across all groups and returns how many were canceled.
func (e *Engine) AbortRequests() int {
	return e.AbortRequestsInGroup("")
}

// AbortRequestsInGroup cancels in-flight and queued requests in groupID (or all groups when groupID is empty)
// and returns how many were canceled. During maintenance it cancels every targeted request.
// Otherwise requests of each group's Reservation or Auto-Reserve holder keep running and waiting.
func (e *Engine) AbortRequestsInGroup(groupID string) int {
	e.mu.Lock()
	now := e.now()
	e.expireLocked(now)

	gid := strings.ToLower(strings.TrimSpace(groupID))
	excludedForGroup := func(group string) string {
		if e.state.Maintenance {
			return ""
		}
		if res := e.state.Reservations[group]; res != nil && !now.Before(res.StartAt) {
			return res.UserID
		}
		if ar := e.autoReserve[group]; ar != nil {
			return ar.userID
		}

		return ""
	}

	// Remove and resolve eligible queued waiters before canceling active requests so
	// lease releases cannot promote waiters that are being aborted.
	waiterCount := e.evictWaitersLocked(gid, requestAbortedDecision(), func(group string, w *queueWaiter) bool {
		exclude := excludedForGroup(group)

		return exclude != "" && w.userID == exclude
	})

	cancels := make([]context.CancelFunc, 0, len(e.active))
	for _, req := range e.active {
		if gid != "" && req.groupID != gid {
			continue
		}
		if exclude := excludedForGroup(req.groupID); exclude != "" && req.userID == exclude {
			continue
		}
		if req.cancel != nil {
			cancels = append(cancels, req.cancel)
		}
	}
	e.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	return waiterCount + len(cancels)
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
	} else if ownerUserID == "" {
		// Admin cancel can also remove parked queued requests.
		for gid, list := range e.waiters {
			for _, w := range list {
				if w.id == reqID {
					e.removeWaiterLocked(gid, w)
					w.ch <- admitResult{dec: requestAbortedDecision()}
					e.mu.Unlock()

					return true
				}
			}
		}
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

func (e *Engine) evictWaitersLocked(
	groupFilter string,
	dec Decision,
	skip func(groupID string, w *queueWaiter) bool,
) int {
	evicted := 0
	for gid, list := range e.waiters {
		if groupFilter != "" && gid != groupFilter {
			continue
		}
		for _, w := range slices.Clone(list) {
			if skip != nil && skip(gid, w) {
				continue
			}
			if e.removeWaiterLocked(gid, w) {
				w.ch <- admitResult{dec: dec}
				evicted++
			}
		}
	}

	return evicted
}

func (e *Engine) maintenanceDeniedDecisionLocked() Decision {
	return Decision{
		HTTPStatus:  http.StatusServiceUnavailable,
		Reason:      "maintenance",
		Message:     formatMaintenanceDenied(e.state.MaintenanceReason),
		AvailableAt: -1,
		NoRetry:     true,
	}
}

// SetMaintenance toggles maintenance drain mode (persisted in state.yaml).
// When enabled, no new inference requests are admitted while active requests finish cleanly,
// and parked queued requests are immediately rejected.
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

	if enabled {
		e.evictWaitersLocked("", e.maintenanceDeniedDecisionLocked(), nil)
	}

	return nil
}

// SetGroupCapacity persists runtime concurrency and fair-queue overrides for groupID.
// When the requested values match the configured defaults, the override entry is removed.
// After persistence succeeds, parked waiters in the group are immediately dispatched.
func (e *Engine) SetGroupCapacity(groupID string, maxConc, maxQueued int, queueTimeout time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	gid := strings.ToLower(strings.TrimSpace(groupID))
	cfgGroup, ok := e.groupMap[gid]
	if !ok {
		return fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	if queueTimeout < 0 {
		return fmt.Errorf("%w: queue_timeout must be >= 0", ErrInvalidCapacity)
	}
	normTimeout := normalizeQueueTimeout(maxQueued, queueTimeout)
	if err := validateGroupCapacity(maxConc, maxQueued, normTimeout); err != nil {
		return err
	}

	if e.state.GroupCapacityOverrides == nil {
		e.state.GroupCapacityOverrides = make(map[string]GroupCapacityOverride)
	}

	prevOv, hadPrev := e.state.GroupCapacityOverrides[gid]
	cfgTimeout := normalizeQueueTimeout(cfgGroup.MaxQueuedRequests, cfgGroup.QueueTimeout)
	if maxConc == cfgGroup.MaxConcurrentRequests &&
		maxQueued == cfgGroup.MaxQueuedRequests &&
		normTimeout == cfgTimeout {
		delete(e.state.GroupCapacityOverrides, gid)
	} else {
		timeoutStr := ""
		if maxQueued > 0 {
			timeoutStr = normTimeout.String()
		}
		e.state.GroupCapacityOverrides[gid] = GroupCapacityOverride{
			MaxConcurrentRequests: maxConc,
			MaxQueuedRequests:     maxQueued,
			QueueTimeout:          timeoutStr,
		}
	}

	if err := e.saveStateLocked(); err != nil {
		if hadPrev {
			e.state.GroupCapacityOverrides[gid] = prevOv
		} else {
			delete(e.state.GroupCapacityOverrides, gid)
		}

		return err
	}

	e.dispatchLocked(gid, e.now())

	return nil
}

// ResetGroupCapacity removes any runtime capacity override for groupID so configured limits apply again.
// It is idempotent for known groups and returns ErrGroupNotFound for unknown groups.
func (e *Engine) ResetGroupCapacity(groupID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	gid := strings.ToLower(strings.TrimSpace(groupID))
	if _, ok := e.groupMap[gid]; !ok {
		return fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	prevOv, hadPrev := e.state.GroupCapacityOverrides[gid]
	if !hadPrev {
		return nil
	}

	delete(e.state.GroupCapacityOverrides, gid)
	if err := e.saveStateLocked(); err != nil {
		e.state.GroupCapacityOverrides[gid] = prevOv

		return err
	}

	e.dispatchLocked(gid, e.now())

	return nil
}

// SetReservation creates or replaces a manual Reservation and clears any active Auto-Reserve.
// Pass duration <= 0 for an indefinite Reservation.
func (e *Engine) SetReservation(userID string, duration time.Duration) error {
	return e.SetReservationForGroup("", userID, duration, "")
}

// SetReservationWithReason creates or replaces a manual Reservation with an optional reason note.
func (e *Engine) SetReservationWithReason(userID string, duration time.Duration, reason string) error {
	return e.SetReservationForGroup("", userID, duration, reason)
}

// SetReservationForGroup creates or replaces a manual Reservation on groupID (empty uses the sole
// group in single-group mode and returns ErrGroupRequired when multiple groups exist).
func (e *Engine) SetReservationForGroup(groupID, userID string, duration time.Duration, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	gid, err := e.resolveGroupIDLocked(groupID)
	if err != nil {
		return err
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

	prevRes, existedRes := e.state.Reservations[gid]
	prevAuto := e.autoReserve[gid]
	if e.state.Reservations == nil {
		e.state.Reservations = make(map[string]*Reservation)
	}
	e.state.Reservations[gid] = res
	delete(e.autoReserve, gid)

	if err := e.saveStateLocked(); err != nil {
		if existedRes {
			e.state.Reservations[gid] = prevRes
		} else {
			delete(e.state.Reservations, gid)
		}
		if prevAuto != nil {
			e.autoReserve[gid] = prevAuto
		}

		return err
	}

	return nil
}

// Errors returned by Engine methods, so callers can tell the reasons apart.
var (
	// ErrUnknownUser is returned when a User ID is not configured.
	ErrUnknownUser = errors.New("unknown user")
	// ErrGroupRequired is returned when a multi-group mutation omits the target group.
	ErrGroupRequired = errors.New("group is required when multiple groups are configured")
	// ErrGroupNotFound is returned when a mutation targets an unknown group ID.
	ErrGroupNotFound = errors.New("unknown group")
	// ErrInvalidCapacity is returned when a group capacity or fair-queue override is invalid.
	ErrInvalidCapacity = errors.New("invalid group capacity")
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
	// ErrSelfReserveAlreadyHeld is returned when a member tries to hold more than one active self-reservation across groups.
	ErrSelfReserveAlreadyHeld = errors.New("caller already holds an active self-reservation")
	// ErrSelfReserveNoModels is returned when a member tries to self-reserve a group with no enabled models.
	ErrSelfReserveNoModels = errors.New("group has no models enabled for your account")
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

func (e *Engine) userHasEnabledModelInGroupLocked(userID, groupID string) bool {
	if e.cfg.Users[userID].Role == config.RoleAdmin {
		return true
	}
	if len(e.discoveredModels) == 0 {
		return !e.isMultiGroup()
	}

	for _, m := range e.discoveredModels {
		if !e.isModelAllowedForUserLocked(userID, m) {
			continue
		}
		if e.modelInGroupLocked(m, groupID) {
			return true
		}
	}

	return false
}

func (e *Engine) userHasActiveRequestsInGroupLocked(userID, groupID string) bool {
	for _, r := range e.active {
		if r.userID == userID && r.groupID == groupID {
			return true
		}
	}

	return false
}

func (e *Engine) modelInGroupLocked(model, groupID string) bool {
	if groupID == "" {
		return true
	}
	if candidates := e.modelUpstreamLists[model]; len(candidates) > 0 {
		for _, uid := range candidates {
			if e.upstreamGroups[uid] == groupID {
				return true
			}
		}

		return false
	}
	if uid := e.modelUpstreams[model]; uid != "" {
		return e.upstreamGroups[uid] == groupID
	}

	return !e.isMultiGroup() || groupID == e.soleGroupID()
}

func (e *Engine) eligibleGroupsForUserLocked(uid string) []config.NamedGroup {
	if !e.isMultiGroup() || e.cfg.Users[uid].Role == config.RoleAdmin || len(e.discoveredModels) == 0 {
		return e.groups
	}

	out := make([]config.NamedGroup, 0, len(e.groups))
	for _, g := range e.groups {
		hasManual := e.state.Reservations[g.ID] != nil && e.state.Reservations[g.ID].UserID == uid
		if hasManual || e.userHasEnabledModelInGroupLocked(uid, g.ID) {
			out = append(out, g)
		}
	}
	if len(out) == 0 {
		return e.groups
	}

	return out
}

// SetSelfReservation creates a bounded immediate manual Reservation for userID.
func (e *Engine) SetSelfReservation(userID string, duration time.Duration, reason string) error {
	return e.SetSelfReservationForGroup("", userID, duration, reason)
}

// SetSelfReservationForGroup creates a bounded immediate manual Reservation for userID on groupID.
// Unlike SetReservationForGroup, it refuses to override maintenance, pauses,
// any active manual reservation, another user's auto-reserve, or a second self-reservation by the same caller.
func (e *Engine) SetSelfReservationForGroup(groupID, userID string, duration time.Duration, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	gid, err := e.resolveGroupIDLocked(groupID)
	if err != nil {
		return err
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

	// Enforce at most 1 active self-reservation per member across all groups.
	for _, r := range e.state.Reservations {
		if r != nil && r.UserID == userID && r.SelfReserved {
			return ErrSelfReserveAlreadyHeld
		}
	}

	if !e.userHasEnabledModelInGroupLocked(userID, gid) {
		return ErrSelfReserveNoModels
	}

	if e.state.Reservations[gid] != nil {
		return ErrReservationConflict
	}

	if ar := e.autoReserve[gid]; ar != nil && ar.userID != userID {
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

	prevRes, existedRes := e.state.Reservations[gid]
	prevAuto := e.autoReserve[gid]
	if e.state.Reservations == nil {
		e.state.Reservations = make(map[string]*Reservation)
	}
	e.state.Reservations[gid] = res
	delete(e.autoReserve, gid)

	if err := e.saveStateLocked(); err != nil {
		if existedRes {
			e.state.Reservations[gid] = prevRes
		} else {
			delete(e.state.Reservations, gid)
		}
		if prevAuto != nil {
			e.autoReserve[gid] = prevAuto
		}

		return err
	}

	return nil
}

// CancelSelfReservation clears an active self-reserved manual Reservation held by userID.
// When multiple groups exist, it cancels the caller's sole active self-reservation.
func (e *Engine) CancelSelfReservation(userID string) error {
	return e.CancelSelfReservationForGroup("", userID)
}

func (e *Engine) findSoleSelfReservationGroupLocked(userID string) (string, error) {
	found := ""
	for g, r := range e.state.Reservations {
		if r == nil || r.UserID != userID || !r.SelfReserved {
			continue
		}
		if found != "" {
			return "", ErrGroupRequired
		}
		found = g
	}
	if found == "" {
		return "", ErrNoReservation
	}

	return found, nil
}

// CancelSelfReservationForGroup clears an active self-reserved manual Reservation held by userID
// on groupID (or the caller's sole active self-reservation when groupID is empty).
func (e *Engine) CancelSelfReservationForGroup(groupID, userID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.expireLocked(e.now())

	gid := strings.ToLower(strings.TrimSpace(groupID))
	var err error
	if gid == "" {
		gid, err = e.findSoleSelfReservationGroupLocked(userID)
	} else {
		gid, err = e.resolveGroupIDLocked(gid)
	}
	if err != nil {
		return err
	}

	res := e.state.Reservations[gid]
	if res == nil || res.UserID != userID || !res.SelfReserved {
		return ErrNoReservation
	}

	delete(e.state.Reservations, gid)

	if err := e.saveStateLocked(); err != nil {
		e.state.Reservations[gid] = res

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
	return e.ExtendReservationForGroupAt("", delta, time.Time{})
}

// ExtendReservationAt adds delta to the active timed manual Reservation if expectedStart is zero
// or equals the active reservation's StartAt.
func (e *Engine) ExtendReservationAt(delta time.Duration, expectedStart time.Time) error {
	return e.ExtendReservationForGroupAt("", delta, expectedStart)
}

// ExtendReservationForGroupAt adds delta to the active timed manual Reservation on groupID.
func (e *Engine) ExtendReservationForGroupAt(groupID string, delta time.Duration, expectedStart time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if delta <= 0 {
		return errors.New("extension duration must be positive")
	}

	gid, err := e.resolveGroupIDLocked(groupID)
	if err != nil {
		return err
	}

	now := e.now()
	e.expireLocked(now)

	res := e.state.Reservations[gid]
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
	return e.SetReservationReasonForGroupAt("", reason, time.Time{})
}

// SetReservationReasonAt updates the reason note on the active manual Reservation if expectedStart
// is zero or equals the active reservation's StartAt.
func (e *Engine) SetReservationReasonAt(reason string, expectedStart time.Time) error {
	return e.SetReservationReasonForGroupAt("", reason, expectedStart)
}

// SetReservationReasonForGroupAt updates the reason note on the active manual Reservation on groupID.
func (e *Engine) SetReservationReasonForGroupAt(groupID, reason string, expectedStart time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	gid, err := e.resolveGroupIDLocked(groupID)
	if err != nil {
		return err
	}

	now := e.now()
	e.expireLocked(now)

	res := e.state.Reservations[gid]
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
	return e.CancelReservationForGroup("")
}

// CancelReservationForGroup clears whichever of manual Reservation or Auto-Reserve is active on groupID.
func (e *Engine) CancelReservationForGroup(groupID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	gid, err := e.resolveGroupIDLocked(groupID)
	if err != nil {
		return err
	}

	prevRes, existedRes := e.state.Reservations[gid]
	prevAuto := e.autoReserve[gid]
	delete(e.state.Reservations, gid)
	delete(e.autoReserve, gid)

	if err := e.saveStateLocked(); err != nil {
		if existedRes {
			e.state.Reservations[gid] = prevRes
		}
		if prevAuto != nil {
			e.autoReserve[gid] = prevAuto
		}

		return err
	}

	return nil
}

// CancelReservationForUser clears the active manual Reservation or Auto-Reserve only if
// userID is the current holder. It is a no-op when another user holds the reservation.
func (e *Engine) CancelReservationForUser(userID string) error {
	return e.CancelReservationForGroupUser("", userID)
}

// CancelReservationForGroupUser clears the active manual Reservation or Auto-Reserve on groupID
// only if userID is the current holder.
func (e *Engine) CancelReservationForGroupUser(groupID, userID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	gid, err := e.resolveGroupIDLocked(groupID)
	if err != nil {
		return err
	}

	e.expireLocked(e.now())

	holdsManual := e.state.Reservations[gid] != nil && e.state.Reservations[gid].UserID == userID
	holdsAuto := e.autoReserve[gid] != nil && e.autoReserve[gid].userID == userID
	if !holdsManual && !holdsAuto {
		return nil
	}

	prevRes := e.state.Reservations[gid]
	prevAuto := e.autoReserve[gid]
	if holdsManual {
		delete(e.state.Reservations, gid)
	}

	if holdsAuto {
		delete(e.autoReserve, gid)
	}

	if !holdsManual {
		return nil
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.Reservations[gid] = prevRes
		if prevAuto != nil {
			e.autoReserve[gid] = prevAuto
		}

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
	prevRes := maps.Clone(e.state.Reservations)
	prevAuto := maps.Clone(e.autoReserve)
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

	if preset != "off" {
		for gid, ar := range e.autoReserve {
			if ar != nil && ar.userID == userID {
				delete(e.autoReserve, gid)
			}
		}
		for gid, r := range e.state.Reservations {
			if r != nil && r.UserID == userID && r.SelfReserved {
				delete(e.state.Reservations, gid)
			}
		}
	}

	if err := e.saveStateLocked(); err != nil {
		if existed {
			e.state.UserPauses[userID] = prev
		} else {
			delete(e.state.UserPauses, userID)
		}
		e.state.Reservations = prevRes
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

	if cooldown <= 0 {
		for gid, ar := range e.autoReserve {
			if ar != nil && ar.userID == userID {
				delete(e.autoReserve, gid)
			}
		}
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

// ResetMemberReservationMaxDuration clears the runtime override so policy.member_reservation_max_duration applies.
func (e *Engine) ResetMemberReservationMaxDuration() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.state.MemberReservationMaxDuration == "" {
		return nil
	}

	prev := e.state.MemberReservationMaxDuration
	e.state.MemberReservationMaxDuration = ""

	if err := e.saveStateLocked(); err != nil {
		e.state.MemberReservationMaxDuration = prev

		return err
	}

	return nil
}

// ResetUserSelfReserve clears the runtime self-reserve override for userID so users.<id>.self_reserve applies.
func (e *Engine) ResetUserSelfReserve(userID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	prev, existed := e.state.UserSelfReserveEnabled[userID]
	if !existed {
		return nil
	}

	delete(e.state.UserSelfReserveEnabled, userID)

	if err := e.saveStateLocked(); err != nil {
		e.state.UserSelfReserveEnabled[userID] = prev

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
	prevChangedAt, hadChangedAt := e.state.ModelMemberChangedAt[model]
	prevRules := slices.Clone(e.state.UserModelAccess)
	e.state.ModelMemberEnabled[model] = enabled
	if !existed || prev != enabled {
		e.state.ModelMemberChangedAt[model] = e.now().UTC()
	}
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
		if hadChangedAt {
			e.state.ModelMemberChangedAt[model] = prevChangedAt
		} else {
			delete(e.state.ModelMemberChangedAt, model)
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
	prevChangedAt := maps.Clone(e.state.ModelMemberChangedAt)
	prevRules := slices.Clone(e.state.UserModelAccess)
	now := e.now().UTC()
	discovered := make(map[string]struct{}, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		if old, existed := e.state.ModelMemberEnabled[m]; !existed || old != enabled {
			e.state.ModelMemberChangedAt[m] = now
		}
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
		e.state.ModelMemberChangedAt = prevChangedAt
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

	prevChangedAt, hadChangedAt := e.state.ModelMemberChangedAt[model]
	prevRules := slices.Clone(e.state.UserModelAccess)
	delete(e.state.ModelMemberEnabled, model)
	delete(e.state.ModelMemberChangedAt, model)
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
		if hadChangedAt {
			e.state.ModelMemberChangedAt[model] = prevChangedAt
		}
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
	e.UpdateDiscoveredModelsWithRoutes(models, nil)
}

// UpdateDiscoveredModelsWithRoutes replaces discovered models, metadata, and ordered upstream candidate lists.
func (e *Engine) UpdateDiscoveredModelsWithRoutes(models []DiscoveredModel, routes map[string][]string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	kinds := make(map[string]string, len(models))
	upstreams := make(map[string]string, len(models))
	upstreamLists := make(map[string][]string, len(models))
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

		if cands := routes[id]; len(cands) > 0 {
			upstreamLists[id] = slices.Clone(cands)
		} else if u := strings.TrimSpace(dm.Upstream); u != "" {
			upstreamLists[id] = []string{u}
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
	e.modelUpstreamLists = upstreamLists
	e.modelContextWindows = contextWindows
	e.modelCapabilities = capabilities

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	if e.state.ModelMemberChangedAt == nil {
		e.state.ModelMemberChangedAt = make(map[string]time.Time)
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

func (e *Engine) earliestAvailableInGroupLocked(groupID, userID string, now time.Time) int64 {
	if e.state.Maintenance {
		return -1
	}

	// If the user holds an active manual Reservation on this group, they are allowed now.
	if res := e.state.Reservations[groupID]; res != nil && !now.Before(res.StartAt) && res.UserID == userID {
		return 0
	}

	var maxUntil int64

	if res := e.state.Reservations[groupID]; res != nil && !now.Before(res.StartAt) && res.UserID != userID {
		if res.EndAt == nil {
			return -1
		}

		maxUntil = max(maxUntil, res.EndAt.Unix())
	}

	if e.blockedByAutoReserveInGroupLocked(groupID, userID) {
		maxUntil = max(maxUntil, e.autoReserveUntilInGroupLocked(groupID, now).Unix())
	}

	if blocked, until := e.isUserBlockedLocked(userID, now); blocked {
		if until == nil {
			return -1
		}

		maxUntil = max(maxUntil, until.Unix())
	}

	return maxUntil
}

func (e *Engine) earliestAvailableLocked(userID string, now time.Time) int64 {
	if !e.isMultiGroup() {
		return e.earliestAvailableInGroupLocked(e.soleGroupID(), userID, now)
	}

	if e.state.Maintenance {
		return -1
	}

	// Return the earliest time any group becomes available for this user.
	var earliest int64
	hasFinite := false
	for _, g := range e.eligibleGroupsForUserLocked(userID) {
		avail := e.earliestAvailableInGroupLocked(g.ID, userID, now)
		if avail == 0 {
			return 0
		}
		if avail > 0 && (!hasFinite || avail < earliest) {
			earliest = avail
			hasFinite = true
		}
	}

	if hasFinite {
		return earliest
	}

	return -1
}

// Snapshot returns a consistent point-in-time view of all policy and activity state.
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	primaryGroup := e.soleGroupID()
	snap := Snapshot{
		Now:                          now,
		AutoReserveCooldown:          e.cfg.Policy.AutoReserveCooldown,
		MemberReservationMaxDuration: e.effectiveMemberReservationMaxDurationLocked(),
		DiscoveredModels:             slices.Clone(e.discoveredModels),
		StaleModels:                  e.staleModelsLocked(),
		ModelMemberEnabled:           make(map[string]bool, len(e.discoveredModels)),
		ModelMemberChangedAt:         maps.Clone(e.state.ModelMemberChangedAt),
		ModelKinds:                   maps.Clone(e.modelKinds),
		ModelContextWindows:          maps.Clone(e.modelContextWindows),
		ModelCapabilities:            maps.Clone(e.modelCapabilities),
		ModelUpstreams:               maps.Clone(e.modelUpstreams),
		ModelUpstreamLists:           cloneStringSliceMap(e.modelUpstreamLists),
		UserModelAccess:              slices.Clone(e.state.UserModelAccess),
		ModelLastUsed:                maps.Clone(e.modelLastUsed),
		ActiveRequests:               make(map[ActiveKey]int),
		ActiveSecondsTotal:           make(map[ActiveKey]float64, len(e.completedSeconds)+len(e.active)),
		TotalActiveInFlight:          len(e.active),
		CountedActiveInFlight:        e.countedActiveInGroupLocked(primaryGroup),
		MaxConcurrentRequests:        e.groupMaxConcurrentLocked(primaryGroup),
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

func cloneStringSliceMap(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}

	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}

	return out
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
		key := ActiveKey{User: req.userID, Client: req.metricsClientID, Model: req.model}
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
			UserName:       req.userName,
			ClientID:       req.clientID,
			Model:          req.model,
			Group:          req.groupID,
			Upstream:       req.upstreamID,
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

	var queued []QueuedRequestSnapshot
	for gid, list := range e.waiters {
		for _, w := range list {
			queued = append(queued, QueuedRequestSnapshot{
				ID:        w.id,
				UserID:    w.userID,
				UserName:  w.userName,
				ClientID:  w.clientID,
				Model:     w.model,
				Group:     gid,
				Upstream:  w.opts.Upstream,
				QueuedAt:  w.queuedAt,
				TimeoutAt: w.timeoutAt,
			})
		}
	}
	slices.SortFunc(queued, func(a, b QueuedRequestSnapshot) int {
		if a.QueuedAt.Before(b.QueuedAt) {
			return -1
		}
		if a.QueuedAt.After(b.QueuedAt) {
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
	snap.QueuedRequests = queued

	return activeByUser
}

func (e *Engine) buildGroupSnapshotLocked(g config.NamedGroup, now time.Time) GroupSnapshot {
	eff, ok := e.effectiveGroupLocked(g.ID)
	if !ok {
		eff = g
	}
	_, overridden := e.state.GroupCapacityOverrides[g.ID]

	gs := GroupSnapshot{
		ID:                    eff.ID,
		Name:                  eff.Name,
		AutoReserve:           eff.AutoReserve,
		MaxConcurrentRequests: eff.MaxConcurrentRequests,
		MaxQueuedRequests:     eff.MaxQueuedRequests,
		QueueTimeout:          eff.QueueTimeout,
		CapacityOverridden:    overridden,
		CountedActiveInFlight: e.countedActiveInGroupLocked(eff.ID),
		TotalActiveInFlight:   e.totalActiveInGroupLocked(eff.ID),
		QueuedRequests:        len(e.waiters[eff.ID]),
		ReservationState:      ReservationOpen,
	}

	if res := e.state.Reservations[g.ID]; res != nil && !now.Before(res.StartAt) {
		gs.ReservationState = ReservationManual
		gs.ReservationHolderID = res.UserID
		gs.ReservationHolder = e.cfg.Users[res.UserID].Name
		gs.ReservationPreset = res.Preset
		gs.ReservationReason = res.Reason
		gs.ReservationStartAt = res.StartAt
		gs.ReservationSelfReserved = res.SelfReserved
		gs.ReservationUntil = -1
		if res.EndAt != nil {
			gs.ReservationUntil = res.EndAt.Unix()
			gs.ReservationCanExtend = true
		}

		return gs
	}

	if ar := e.autoReserve[g.ID]; ar != nil {
		gs.ReservationState = ReservationAutoReserve
		gs.ReservationHolderID = ar.userID
		gs.ReservationHolder = e.cfg.Users[ar.userID].Name
		gs.AutoReserveActive = ar.activeClients > 0
		gs.AutoReserveHolderCooldown = e.userAutoReserveCooldownLocked(ar.userID)
		gs.ReservationUntil = e.autoReserveUntilInGroupLocked(g.ID, now).Unix()
		if !ar.maxUntil.IsZero() {
			mu := ar.maxUntil
			gs.AutoReserveMaxUntil = &mu
		}
	}

	return gs
}

func (e *Engine) populateReservationLocked(snap *Snapshot, now time.Time) {
	snap.Maintenance = e.state.Maintenance
	snap.MaintenanceReason = e.state.MaintenanceReason

	snap.Groups = make([]GroupSnapshot, 0, len(e.groups))
	for _, g := range e.groups {
		snap.Groups = append(snap.Groups, e.buildGroupSnapshotLocked(g, now))
	}

	if len(snap.Groups) == 0 {
		return
	}

	primary := snap.Groups[0]
	snap.ReservationState = primary.ReservationState
	snap.ReservationHolderID = primary.ReservationHolderID
	snap.ReservationHolder = primary.ReservationHolder
	snap.ReservationPreset = primary.ReservationPreset
	snap.ReservationReason = primary.ReservationReason
	snap.ReservationStartAt = primary.ReservationStartAt
	snap.ReservationSelfReserved = primary.ReservationSelfReserved
	snap.ReservationCanExtend = primary.ReservationCanExtend
	snap.ReservationUntil = primary.ReservationUntil
	snap.AutoReserveActive = primary.AutoReserveActive
	snap.AutoReserveHolderCooldown = primary.AutoReserveHolderCooldown
	snap.AutoReserveMaxUntil = primary.AutoReserveMaxUntil
	snap.MaxConcurrentRequests = primary.MaxConcurrentRequests
	snap.CountedActiveInFlight = primary.CountedActiveInFlight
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

	snap.GroupUserAccess = make(map[string]map[string]AccessState, len(e.groups))
	for _, g := range e.groups {
		m := make(map[string]AccessState, len(e.cfg.Users))
		for _, uid := range e.cfg.SortedUserIDs() {
			m[uid] = e.userAccessStateInGroupLocked(g.ID, uid, now)
		}
		snap.GroupUserAccess[g.ID] = m
	}

	for _, uid := range e.cfg.SortedUserIDs() {
		u := e.cfg.Users[uid]
		p := e.state.UserPauses[uid]
		state := e.userAccessStateLocked(uid, now)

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

func (e *Engine) userAccessStateInGroupLocked(groupID, uid string, now time.Time) AccessState {
	if res := e.state.Reservations[groupID]; res != nil && !now.Before(res.StartAt) {
		if res.UserID == uid {
			return AccessHoldingReservation
		}

		return AccessDeniedReservation
	}

	if ar := e.autoReserve[groupID]; ar != nil && ar.userID != uid {
		if e.blockedByAutoReserveInGroupLocked(groupID, uid) {
			return AccessDeniedAutoReserve
		}
	}

	if blocked, until := e.isUserBlockedLocked(uid, now); blocked {
		if until != nil {
			return AccessDeniedBlocked
		}

		return AccessDeniedBlockedIndef
	}

	if ar := e.autoReserve[groupID]; ar != nil && ar.userID == uid {
		return AccessHoldingAutoReserve
	}

	return AccessAllowed
}

func (e *Engine) userAccessStateLocked(uid string, now time.Time) AccessState {
	if !e.isMultiGroup() {
		return e.userAccessStateInGroupLocked(e.soleGroupID(), uid, now)
	}

	eligible := e.eligibleGroupsForUserLocked(uid)
	var firstDenied AccessState
	var earliestFinite int64
	hasFinite := false
	hasDenied := false
	hasAllowed := false
	for _, g := range eligible {
		st := e.userAccessStateInGroupLocked(g.ID, uid, now)
		switch st {
		case AccessHoldingReservation:
			return AccessHoldingReservation
		case AccessHoldingAutoReserve:
			return AccessHoldingAutoReserve
		case AccessAllowed:
			hasAllowed = true
		case AccessDeniedReservation, AccessDeniedAutoReserve, AccessDeniedBlocked, AccessDeniedBlockedIndef:
			avail := e.earliestAvailableInGroupLocked(g.ID, uid, now)
			if !hasDenied || (avail > 0 && (!hasFinite || avail < earliestFinite)) {
				firstDenied = st
				hasDenied = true
				if avail > 0 {
					earliestFinite = avail
					hasFinite = true
				}
			}
		}
	}

	if hasAllowed {
		return AccessAllowed
	}
	if blocked, until := e.isUserBlockedLocked(uid, now); blocked {
		if until != nil {
			return AccessDeniedBlocked
		}
		return AccessDeniedBlockedIndef
	}
	if hasDenied {
		return firstDenied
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
	access := e.userAccessStateLocked(userID, now)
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
	if maxConc := e.groupMaxConcurrentLocked(e.soleGroupID()); maxConc > 0 {
		active := e.countedActiveInGroupLocked(e.soleGroupID())
		out.MaxConcurrentRequests = maxConc
		out.ActiveRequests = &active
	}

	if e.isMultiGroup() {
		eligible := e.eligibleGroupsForUserLocked(userID)
		out.Groups = make([]UserGroupStatus, 0, len(eligible))
		for _, g := range eligible {
			out.Groups = append(out.Groups, e.buildUserGroupStatusLocked(g, userID, now))
		}
	}

	if e.state.Maintenance {
		out.Status = "maintenance"
		out.Available = false
		out.Reason = e.state.MaintenanceReason
		out.Indefinite = true

		return out
	}

	primarySnap := e.resolvePrimaryStatusSnapshotLocked(snap, userID, access, now)
	isAdmin := e.cfg.Users[userID].Role == config.RoleAdmin
	applyStatusAccess(&out, primarySnap, access, e.state.UserPauses[userID], isAdmin)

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

func (e *Engine) resolvePrimaryStatusSnapshotLocked(
	snap Snapshot,
	userID string,
	access AccessState,
	now time.Time,
) Snapshot {
	if !e.isMultiGroup() {
		return snap
	}
	for i := range snap.Groups {
		g := &snap.Groups[i]
		if e.userAccessStateInGroupLocked(g.ID, userID, now) == access {
			snap.ReservationHolder = g.ReservationHolder
			snap.ReservationReason = g.ReservationReason
			snap.ReservationSelfReserved = g.ReservationSelfReserved
			return snap
		}
	}

	return snap
}

func resolveAccessFields(
	access AccessState,
	holder, reason string,
	selfReserved bool,
	pause *UserPause,
	isAdmin bool,
) (status string, available bool, outHolder, outReason string) {
	switch access {
	case AccessAllowed:
		return "available", true, "", ""
	case AccessHoldingReservation:
		return "holding_reservation", true, holder, reason
	case AccessHoldingAutoReserve:
		return "holding_auto_reserve", true, holder, ""
	case AccessDeniedReservation:
		if isAdmin {
			outHolder = holder
		}
		if isAdmin || !selfReserved {
			outReason = reason
		}
		return "reserved", false, outHolder, outReason
	case AccessDeniedAutoReserve:
		if isAdmin {
			outHolder = holder
		}
		return "auto_reserved", false, outHolder, ""
	case AccessDeniedBlocked, AccessDeniedBlockedIndef:
		if pause != nil {
			outReason = pause.Reason
		}
		return "paused", false, "", outReason
	default:
		return "", false, "", ""
	}
}

func applyStatusAccess(out *UserStatus, snap Snapshot, access AccessState, pause *UserPause, isAdmin bool) {
	out.Status, out.Available, out.Holder, out.Reason = resolveAccessFields(
		access, snap.ReservationHolder, snap.ReservationReason, snap.ReservationSelfReserved, pause, isAdmin,
	)
}

func (e *Engine) buildUserGroupStatusLocked(g config.NamedGroup, userID string, now time.Time) UserGroupStatus {
	gs := e.buildGroupSnapshotLocked(g, now)
	ugs := UserGroupStatus{
		ID:   gs.ID,
		Name: gs.Name,
	}
	if gs.MaxConcurrentRequests > 0 {
		act := gs.CountedActiveInFlight
		ugs.MaxConcurrentRequests = gs.MaxConcurrentRequests
		ugs.ActiveRequests = &act
	}
	if e.state.Maintenance {
		ugs.Status = "maintenance"
		ugs.Available = false
		ugs.Reason = e.state.MaintenanceReason
		ugs.Indefinite = true
		return ugs
	}

	gAccess := e.userAccessStateInGroupLocked(g.ID, userID, now)
	gAvailUnix := e.earliestAvailableInGroupLocked(g.ID, userID, now)
	isAdmin := e.cfg.Users[userID].Role == config.RoleAdmin
	applyUserGroupAccess(&ugs, gs, gAccess, e.state.UserPauses[userID], isAdmin)
	if ugs.Available {
		if blocked, bs, bAvail := e.checkBudgetsLocked(userID, now); blocked {
			ugs.Status = "budget_exhausted"
			ugs.Available = false
			ugs.Reason = bs.Label + " exhausted"
			if bAvail > 0 {
				ts := time.Unix(bAvail, 0).UTC().Format(time.RFC3339)
				ugs.AvailableAt = &ts
			}
			return ugs
		}
	}
	if !ugs.Available && ugs.AvailableAt == nil {
		if gAvailUnix > 0 {
			if blocked, _, bAvail := e.checkBudgetsLocked(userID, now); blocked && bAvail > gAvailUnix {
				gAvailUnix = bAvail
			}
		}
		switch {
		case gAvailUnix < 0:
			ugs.Indefinite = true
		case gAvailUnix > 0:
			ts := time.Unix(gAvailUnix, 0).UTC().Format(time.RFC3339)
			ugs.AvailableAt = &ts
		}
	}

	return ugs
}

func applyUserGroupAccess(ugs *UserGroupStatus, gs GroupSnapshot, access AccessState, pause *UserPause, isAdmin bool) {
	ugs.Status, ugs.Available, ugs.Holder, ugs.Reason = resolveAccessFields(
		access, gs.ReservationHolder, gs.ReservationReason, gs.ReservationSelfReserved, pause, isAdmin,
	)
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

func formatGroupReservationDenied(targetLabel, holder string, endAt *time.Time, reason string) string {
	var base string
	switch {
	case holder == "" && endAt == nil:
		base = targetLabel + " is reserved indefinitely"
	case holder == "":
		base = fmt.Sprintf("%s is reserved until %s", targetLabel, endAt.UTC().Format(time.RFC3339))
	case endAt == nil:
		base = fmt.Sprintf("%s is reserved for %s indefinitely", targetLabel, holder)
	default:
		base = fmt.Sprintf("%s is reserved for %s until %s", targetLabel, holder, endAt.UTC().Format(time.RFC3339))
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
