package policy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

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
)

// ReservationState is exported by kapi_reservation_state.
type ReservationState int

const (
	ReservationOpen        ReservationState = 0
	ReservationAutoReserve ReservationState = 1
	ReservationManual      ReservationState = 2
)

// Baseline is a User's standing permission when no override is active.
type Baseline string

const (
	BaselineAllowed Baseline = "allowed"
	BaselineBlocked Baseline = "blocked"
)

// Reservation is an exclusive claim on the Upstream held by one User.
// A nil EndAt represents an indefinite Reservation.
type Reservation struct {
	UserID  string     `yaml:"user_id"`
	StartAt time.Time  `yaml:"start_at"`
	EndAt   *time.Time `yaml:"end_at,omitempty"`
}

// UserAccess holds a User's standing baseline and optional timed opposite override.
type UserAccess struct {
	Baseline      Baseline   `yaml:"baseline"`
	OverrideUntil *time.Time `yaml:"override_until,omitempty"`
}

// PersistedState is atomically written to state.yaml.
type PersistedState struct {
	Reservation            *Reservation          `yaml:"reservation,omitempty"`
	UserAccess             map[string]UserAccess `yaml:"user_access,omitempty"`
	ModelMemberEnabled     map[string]bool       `yaml:"model_member_enabled,omitempty"`
	DefaultMemberAccess    *config.MemberAccess  `yaml:"default_member_access,omitempty"`
	UserAutoReserveEnabled map[string]bool       `yaml:"user_auto_reserve_enabled,omitempty"`
}

type autoReserveState struct {
	userID        string
	activeClients int
	until         time.Time
}

type activeReq struct {
	id          uint64
	userID      string
	clientID    string
	model       string
	autoReserve bool
	startedAt   time.Time
	cancel      context.CancelFunc
}

// ActiveKey identifies a (user, client, model) tuple for active metrics.
type ActiveKey struct {
	User   string
	Client string
	Model  string
}

// Decision describes why an inference request was denied.
type Decision struct {
	Allowed     bool
	HTTPStatus  int
	Reason      string
	Message     string
	AvailableAt int64 // 0 = now, -1 = indefinite, >0 = unix seconds
}

// Lease tracks an admitted in-flight request. Call Release when upstream work finishes.
type Lease struct {
	engine   *Engine
	id       uint64
	released bool
	mu       sync.Mutex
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

// UserSnapshot is the evaluated state of one User at snapshot time.
type UserSnapshot struct {
	ID                 string
	Name               string
	Role               config.Role
	AccessState        AccessState
	AvailableAt        int64 // 0 = now, -1 = indefinite, >0 = unix seconds
	Baseline           Baseline
	OverrideUntil      *time.Time
	HasAutoReserve     bool
	AutoReserveEnabled bool
	ActiveModels       []string
}

// Snapshot is a consistent point-in-time view used by both /metrics and the admin UI.
type Snapshot struct {
	Now                 time.Time
	ReservationState    ReservationState
	ReservationHolderID string
	ReservationHolder   string
	ReservationUntil    int64 // 0 = open, -1 = indefinite, >0 = unix seconds
	AutoReserveCooldown time.Duration
	DefaultMemberAccess config.MemberAccess
	Users               []UserSnapshot
	DiscoveredModels    []string
	ModelMemberEnabled  map[string]bool
	ActiveRequests      map[ActiveKey]int
	ActiveSecondsTotal  map[ActiveKey]float64
	TotalActiveInFlight int
}

// Engine enforces all kapi access policies, persists runtime state, and tracks in-flight requests.
type Engine struct {
	mu        sync.Mutex
	cfg       config.Config
	stateFile string
	now       func() time.Time

	state            PersistedState
	autoReserve      *autoReserveState
	discoveredModels []string
	nextReqID        uint64
	active           map[uint64]*activeReq
	completedSeconds map[ActiveKey]float64
	drainCh          chan struct{}
}

// New creates a policy Engine from cfg, loading existing stateFile if present.
func New(cfg config.Config, stateFile string, now func() time.Time) (*Engine, error) {
	if now == nil {
		now = time.Now
	}

	e := &Engine{
		cfg:              cfg,
		stateFile:        stateFile,
		now:              now,
		active:           make(map[uint64]*activeReq),
		completedSeconds: make(map[ActiveKey]float64),
		drainCh:          make(chan struct{}),
		state: PersistedState{
			UserAccess:             make(map[string]UserAccess),
			ModelMemberEnabled:     make(map[string]bool),
			UserAutoReserveEnabled: make(map[string]bool),
		},
	}

	if stateFile != "" {
		if err := e.loadState(); err != nil {
			return nil, err
		}
	}

	e.ensureDefaults()

	return e, nil
}

func (e *Engine) ensureDefaults() {
	if e.state.UserAccess == nil {
		e.state.UserAccess = make(map[string]UserAccess)
	}

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	if e.state.UserAutoReserveEnabled == nil {
		e.state.UserAutoReserveEnabled = make(map[string]bool)
	}

	for id := range e.cfg.Users {
		if _, ok := e.state.UserAccess[id]; !ok {
			e.state.UserAccess[id] = UserAccess{Baseline: BaselineAllowed}
		}

		if _, ok := e.state.UserAutoReserveEnabled[id]; !ok {
			e.state.UserAutoReserveEnabled[id] = true
		}
	}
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

func (e *Engine) expireLocked(now time.Time) {
	if e.state.Reservation != nil && e.state.Reservation.EndAt != nil && !now.Before(*e.state.Reservation.EndAt) {
		e.state.Reservation = nil
	}

	if e.autoReserve != nil && e.autoReserve.activeClients == 0 && !now.Before(e.autoReserve.until) {
		e.autoReserve = nil
	}

	for id, ua := range e.state.UserAccess {
		if ua.OverrideUntil != nil && !now.Before(*ua.OverrideUntil) {
			ua.OverrideUntil = nil
			e.state.UserAccess[id] = ua
		}
	}
}

func (e *Engine) effectiveDefaultMemberAccessLocked() config.MemberAccess {
	if e.state.DefaultMemberAccess != nil {
		return *e.state.DefaultMemberAccess
	}

	return e.cfg.Policy.DefaultMemberAccess
}

func (e *Engine) isModelEnabledForMemberLocked(model string) bool {
	if enabled, ok := e.state.ModelMemberEnabled[model]; ok {
		return enabled
	}

	return e.effectiveDefaultMemberAccessLocked() == config.MemberAccessAllow
}

func (e *Engine) isUserBlockedLocked(userID string, now time.Time) (bool, *time.Time) {
	u := e.cfg.Users[userID]
	if u.Role == config.RoleAdmin {
		return false, nil
	}

	ua := e.state.UserAccess[userID]
	if ua.Baseline == "" {
		ua.Baseline = BaselineAllowed
	}

	overrideActive := ua.OverrideUntil != nil && now.Before(*ua.OverrideUntil)

	if ua.Baseline == BaselineAllowed {
		if overrideActive {
			return true, ua.OverrideUntil
		}

		return false, nil
	}

	// BaselineBlocked
	if overrideActive {
		return false, nil
	}

	return true, nil
}

func (e *Engine) userHasAutoReserveClientLocked(userID string) bool {
	for _, cl := range e.cfg.Clients {
		if cl.User == userID && cl.AutoReserve {
			return true
		}
	}

	return false
}

// Admit atomically evaluates Steps 1 to 4 and, only on success, acquires Auto-Reserve
// (if eligible) and registers the in-flight request.
func (e *Engine) Admit(
	userID, clientID, model string,
	cancel context.CancelFunc,
) (Decision, *Lease) {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	user, ok := e.cfg.Users[userID]
	if !ok {
		return Decision{HTTPStatus: http.StatusUnauthorized, Reason: "unknown_user", Message: "unknown user"}, nil
	}

	client, ok := e.cfg.Clients[clientID]
	if !ok || client.User != userID {
		return Decision{HTTPStatus: http.StatusUnauthorized, Reason: "unknown_client", Message: "unknown client"}, nil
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
				Message:     formatReservationDenied(holderName, res.EndAt),
				AvailableAt: avail,
			}, nil
		}

		holdsManual = true
	}

	// Step 2: Active Auto-Reserve.
	if !holdsManual && e.autoReserve != nil && e.autoReserve.userID != userID {
		holderName := e.cfg.Users[e.autoReserve.userID].Name
		avail := e.earliestAvailableLocked(userID, now)

		return Decision{
			HTTPStatus:  http.StatusServiceUnavailable,
			Reason:      "auto_reserve",
			Message:     fmt.Sprintf("Server is currently in use by %s (auto-reserved)", holderName),
			AvailableAt: avail,
		}, nil
	}

	// Step 3: User Access (holder of manual Reservation and admins are exempt).
	if !holdsManual {
		if blocked, until := e.isUserBlockedLocked(userID, now); blocked {
			avail := e.earliestAvailableLocked(userID, now)

			return Decision{
				HTTPStatus:  http.StatusServiceUnavailable,
				Reason:      "blocked",
				Message:     formatBlockedDenied(until),
				AvailableAt: avail,
			}, nil
		}
	}

	// Step 4: Model member access (admins exempt; members including reservation holders are checked).
	if user.Role != config.RoleAdmin && model != "" && !e.isModelEnabledForMemberLocked(model) {
		return Decision{
			HTTPStatus: http.StatusForbidden,
			Reason:     "model_disabled",
			Message:    fmt.Sprintf("Model %q is currently disabled for members", model),
		}, nil
	}

	// Step 5: Post-admission Auto-Reserve acquisition / extension (only for auto_reserve: true Clients).
	isAutoClient := client.AutoReserve && e.state.UserAutoReserveEnabled[userID]
	if !holdsManual && isAutoClient {
		if e.autoReserve == nil || e.autoReserve.userID != userID {
			e.autoReserve = &autoReserveState{userID: userID}
		}

		e.autoReserve.activeClients++
		e.autoReserve.until = now.Add(e.cfg.Policy.AutoReserveCooldown)
	}

	e.nextReqID++
	reqID := e.nextReqID
	e.active[reqID] = &activeReq{
		id:          reqID,
		userID:      userID,
		clientID:    clientID,
		model:       e.normalizeModelLocked(model),
		autoReserve: !holdsManual && isAutoClient,
		startedAt:   now,
		cancel:      cancel,
	}

	return Decision{Allowed: true}, &Lease{engine: e, id: reqID}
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

	elapsed := now.Sub(req.startedAt).Seconds()
	if elapsed > 0 {
		key := ActiveKey{
			User:   e.cfg.Users[req.userID].Name,
			Client: req.clientID,
			Model:  req.model,
		}
		e.completedSeconds[key] += elapsed
	}

	if req.autoReserve && e.autoReserve != nil && e.autoReserve.userID == req.userID {
		if e.autoReserve.activeClients > 0 {
			e.autoReserve.activeClients--
		}

		e.autoReserve.until = now.Add(e.cfg.Policy.AutoReserveCooldown)
	}

	e.notifyDrainLocked()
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

// AbortActiveStreams cancels all in-flight requests (except excludeUserID if non-empty)
// and returns how many streams were canceled.
func (e *Engine) AbortActiveStreams(excludeUserID string) int {
	e.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(e.active))
	for _, req := range e.active {
		if excludeUserID != "" && req.userID == excludeUserID {
			continue
		}

		if req.cancel != nil {
			cancels = append(cancels, req.cancel)
		}
	}
	e.mu.Unlock()

	for _, fn := range cancels {
		fn()
	}

	return len(cancels)
}

// SetReservation creates or replaces a manual Reservation and clears any active Auto-Reserve.
// Pass duration <= 0 for an indefinite Reservation.
func (e *Engine) SetReservation(userID string, duration time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("unknown user %q", userID)
	}

	now := e.now()
	res := &Reservation{UserID: userID, StartAt: now}
	if duration > 0 {
		end := now.Add(duration)
		res.EndAt = &end
	}

	e.state.Reservation = res
	e.autoReserve = nil

	return e.saveStateLocked()
}

// CancelReservation clears whichever of manual Reservation or Auto-Reserve is active.
func (e *Engine) CancelReservation() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.state.Reservation = nil
	e.autoReserve = nil

	return e.saveStateLocked()
}

// SetUserAccess updates a member's baseline or applies a timed opposite override.
func (e *Engine) SetUserAccess(userID string, baseline Baseline, overrideDuration time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	u, ok := e.cfg.Users[userID]
	if !ok {
		return fmt.Errorf("unknown user %q", userID)
	}

	if u.Role == config.RoleAdmin {
		return errors.New("admin users cannot be blocked")
	}

	if baseline != BaselineAllowed && baseline != BaselineBlocked {
		return fmt.Errorf("invalid baseline %q", baseline)
	}

	ua := UserAccess{Baseline: baseline}
	if overrideDuration > 0 {
		until := e.now().Add(overrideDuration)
		ua.OverrideUntil = &until
	}

	e.state.UserAccess[userID] = ua

	return e.saveStateLocked()
}

// SetUserAutoReserve toggles Auto-Reserve for a User, clearing any active Auto-Reserve if turned off.
func (e *Engine) SetUserAutoReserve(userID string, enabled bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("unknown user %q", userID)
	}

	e.state.UserAutoReserveEnabled[userID] = enabled
	if !enabled && e.autoReserve != nil && e.autoReserve.userID == userID {
		e.autoReserve = nil
	}

	return e.saveStateLocked()
}

// SetModelMemberEnabled toggles member access for one Model.
func (e *Engine) SetModelMemberEnabled(model string, enabled bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if strings.TrimSpace(model) == "" {
		return errors.New("model must not be empty")
	}

	e.state.ModelMemberEnabled[model] = enabled

	return e.saveStateLocked()
}

// SetDefaultMemberAccess persists the runtime default_member_access override.
func (e *Engine) SetDefaultMemberAccess(access config.MemberAccess) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if access != config.MemberAccessAllow && access != config.MemberAccessDeny {
		return fmt.Errorf("invalid default_member_access %q", access)
	}

	val := access
	e.state.DefaultMemberAccess = &val

	return e.saveStateLocked()
}

// UpdateDiscoveredModels replaces the upstream-present model list and stamps the current
// default member access onto newly discovered models so future default changes do not
// retroactively flip existing models.
func (e *Engine) UpdateDiscoveredModels(models []string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))

	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}

		if _, exists := seen[m]; exists {
			continue
		}

		seen[m] = struct{}{}
		out = append(out, m)
	}

	slices.Sort(out)
	e.discoveredModels = out

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	defaultAllow := e.effectiveDefaultMemberAccessLocked() == config.MemberAccessAllow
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

	u, ok := e.cfg.Users[userID]
	if !ok {
		return false
	}

	if u.Role == config.RoleAdmin {
		return true
	}

	return e.isModelEnabledForMemberLocked(model)
}

func (e *Engine) earliestAvailableLocked(userID string, now time.Time) int64 {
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

	if e.autoReserve != nil && e.autoReserve.userID != userID {
		est := e.autoReserve.until
		if e.autoReserve.activeClients > 0 {
			est = now.Add(e.cfg.Policy.AutoReserveCooldown)
		}

		maxUntil = max(maxUntil, est.Unix())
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
		Now:                 now,
		AutoReserveCooldown: e.cfg.Policy.AutoReserveCooldown,
		DefaultMemberAccess: e.effectiveDefaultMemberAccessLocked(),
		DiscoveredModels:    slices.Clone(e.discoveredModels),
		ModelMemberEnabled:  make(map[string]bool, len(e.discoveredModels)),
		ActiveRequests:      make(map[ActiveKey]int),
		ActiveSecondsTotal:  make(map[ActiveKey]float64, len(e.completedSeconds)+len(e.active)),
		TotalActiveInFlight: len(e.active),
	}

	for _, m := range e.discoveredModels {
		snap.ModelMemberEnabled[m] = e.isModelEnabledForMemberLocked(m)
	}

	maps.Copy(snap.ActiveSecondsTotal, e.completedSeconds)

	activeByUser := make(map[string]map[string]struct{})
	for _, req := range e.active {
		uName := e.cfg.Users[req.userID].Name
		key := ActiveKey{User: uName, Client: req.clientID, Model: req.model}
		snap.ActiveRequests[key]++

		if elapsed := now.Sub(req.startedAt).Seconds(); elapsed > 0 {
			snap.ActiveSecondsTotal[key] += elapsed
		}

		if activeByUser[req.userID] == nil {
			activeByUser[req.userID] = make(map[string]struct{})
		}

		activeByUser[req.userID][req.model] = struct{}{}
	}

	if res := e.state.Reservation; res != nil && !now.Before(res.StartAt) {
		snap.ReservationState = ReservationManual
		snap.ReservationHolderID = res.UserID
		snap.ReservationHolder = e.cfg.Users[res.UserID].Name

		if res.EndAt == nil {
			snap.ReservationUntil = -1
		} else {
			snap.ReservationUntil = res.EndAt.Unix()
		}
	} else if e.autoReserve != nil {
		snap.ReservationState = ReservationAutoReserve
		snap.ReservationHolderID = e.autoReserve.userID
		snap.ReservationHolder = e.cfg.Users[e.autoReserve.userID].Name

		est := e.autoReserve.until
		if e.autoReserve.activeClients > 0 {
			est = now.Add(e.cfg.Policy.AutoReserveCooldown)
		}

		snap.ReservationUntil = est.Unix()
	}

	for _, uid := range e.cfg.SortedUserIDs() {
		u := e.cfg.Users[uid]
		ua := e.state.UserAccess[uid]
		if ua.Baseline == "" {
			ua.Baseline = BaselineAllowed
		}

		state := AccessAllowed
		switch {
		case snap.ReservationState == ReservationManual && snap.ReservationHolderID == uid:
			state = AccessHoldingReservation
		case snap.ReservationState == ReservationManual:
			state = AccessDeniedReservation
		case snap.ReservationState == ReservationAutoReserve && snap.ReservationHolderID == uid:
			state = AccessHoldingAutoReserve
		case snap.ReservationState == ReservationAutoReserve:
			state = AccessDeniedAutoReserve
		default:
			if blocked, _ := e.isUserBlockedLocked(uid, now); blocked {
				state = AccessDeniedBlocked
			}
		}

		models := make([]string, 0, len(activeByUser[uid]))
		for m := range activeByUser[uid] {
			models = append(models, m)
		}

		slices.Sort(models)

		snap.Users = append(snap.Users, UserSnapshot{
			ID:                 uid,
			Name:               u.Name,
			Role:               u.Role,
			AccessState:        state,
			AvailableAt:        e.earliestAvailableLocked(uid, now),
			Baseline:           ua.Baseline,
			OverrideUntil:      ua.OverrideUntil,
			HasAutoReserve:     e.userHasAutoReserveClientLocked(uid),
			AutoReserveEnabled: e.state.UserAutoReserveEnabled[uid],
			ActiveModels:       models,
		})
	}

	return snap
}

func formatReservationDenied(holder string, endAt *time.Time) string {
	if endAt == nil {
		return fmt.Sprintf("Server is reserved for %s indefinitely", holder)
	}

	return fmt.Sprintf("Server is reserved for %s until %s", holder, endAt.UTC().Format(time.RFC3339))
}

func formatBlockedDenied(until *time.Time) string {
	if until == nil {
		return "Access is currently paused"
	}

	return "Access is paused until " + until.UTC().Format(time.RFC3339)
}
