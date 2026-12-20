package policy

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
)

// ActiveTimeBucket holds summed active request duration for one user and UTC minute.
type ActiveTimeBucket struct {
	UserID     string
	Minute     int64
	DurationNs int64
}

// BudgetRelease reports a scheduled active-time recovery step as old buckets age out.
type BudgetRelease struct {
	At      int64   `json:"at"`
	Seconds float64 `json:"seconds"`
}

// BudgetStatus reports a user's live consumption against one rolling active-time budget.
type BudgetStatus struct {
	ID            string          `json:"id"`
	Label         string          `json:"label"`
	WindowSeconds int64           `json:"window_seconds"`
	UsedSeconds   float64         `json:"used_seconds"`
	LimitSeconds  float64         `json:"limit_seconds"`
	Utilization   float64         `json:"utilization"`
	Exhausted     bool            `json:"exhausted"`
	AvailableAt   int64           `json:"available_at,omitempty"`
	OldestExpires int64           `json:"oldest_expires,omitempty"`
	Releases      []BudgetRelease `json:"releases,omitempty"`
}

type budgetBucket struct {
	minute     int64
	durationNs int64
}

type budgetDef struct {
	id     string
	label  string
	window time.Duration
	limit  time.Duration
}

func buildBudgetDefs(cfg config.Config) []budgetDef {
	if len(cfg.Policy.Budgets) == 0 {
		return nil
	}

	defs := make([]budgetDef, 0, len(cfg.Policy.Budgets))
	for id, bc := range cfg.Policy.Budgets {
		defs = append(defs, budgetDef{
			id:     id,
			label:  formatBudgetLabel(bc.Window),
			window: bc.Window,
			limit:  bc.MaxActiveTime,
		})
	}

	slices.SortFunc(defs, func(a, b budgetDef) int {
		if a.window != b.window {
			if a.window < b.window {
				return -1
			}

			return 1
		}

		if a.id < b.id {
			return -1
		}
		if a.id > b.id {
			return 1
		}

		return 0
	})

	return defs
}

func formatBudgetLabel(window time.Duration) string {
	if window == 7*24*time.Hour {
		return "Weekly limit"
	}
	if window == 24*time.Hour {
		return "Daily limit"
	}
	if window%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d-day limit", int(window/(24*time.Hour)))
	}
	if window%time.Hour == 0 {
		return fmt.Sprintf("%d-hour limit", int(window/time.Hour))
	}
	if window%time.Minute == 0 {
		return fmt.Sprintf("%d-minute limit", int(window/time.Minute))
	}

	return fmt.Sprintf("%s limit", window)
}

func minuteOf(t time.Time) int64 {
	return t.UTC().UnixNano() / int64(time.Minute)
}

func (e *Engine) maxBudgetWindowLocked() time.Duration {
	var maxW time.Duration
	for _, d := range e.budgetDefs {
		if d.window > maxW {
			maxW = d.window
		}
	}

	return maxW
}

// SeedBudgetUsage populates the in-memory rolling active-time ledger from retained history.
// Call once after New (and after demo.Seed in demo mode) before serving requests.
func (e *Engine) SeedBudgetUsage(buckets []ActiveTimeBucket) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.budgetDefs) == 0 {
		return
	}

	now := e.now()
	e.pruneBudgetResetsLocked(now)
	maxWindow := e.maxBudgetWindowLocked()
	cutoffMinute := minuteOf(now.Add(-maxWindow))

	for _, b := range buckets {
		if b.DurationNs <= 0 || b.Minute < cutoffMinute {
			continue
		}
		if _, ok := e.cfg.Users[b.UserID]; !ok {
			continue
		}
		if resetAt, ok := e.state.BudgetResetAt[b.UserID]; ok {
			if b.Minute <= minuteOf(resetAt) {
				continue
			}
		}
		e.addBudgetBucketLocked(b.UserID, b.Minute, b.DurationNs)
	}

	for userID := range e.budgetBuckets {
		e.sortAndPruneBucketsLocked(userID, cutoffMinute)
	}
}

// RecordBudgetUsage charges completed active request time for userID into the in-memory ledger.
// Used by demo traffic generation; real inference requests are charged atomically in Engine.release.
func (e *Engine) RecordBudgetUsage(userID string, at time.Time, dur time.Duration) {
	if dur <= 0 {
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	e.recordBudgetUsageLocked(userID, at, dur)
}

func (e *Engine) recordBudgetUsageLocked(userID string, at time.Time, dur time.Duration) {
	if len(e.budgetDefs) == 0 || dur <= 0 {
		return
	}

	u, ok := e.cfg.Users[userID]
	if !ok || u.Role == config.RoleAdmin {
		return
	}

	minIdx := minuteOf(at)
	if resetAt, hasReset := e.state.BudgetResetAt[userID]; hasReset {
		if !at.After(resetAt) {
			return
		}
		if sinceReset := at.Sub(resetAt); sinceReset < dur {
			dur = sinceReset
		}
	}

	e.addBudgetBucketLocked(userID, minIdx, int64(dur))
	cutoff := minuteOf(e.now().Add(-e.maxBudgetWindowLocked()))
	e.pruneBucketsBeforeLocked(userID, cutoff)
}

func (e *Engine) addBudgetBucketLocked(userID string, minIdx int64, durNs int64) {
	if durNs <= 0 {
		return
	}

	list := e.budgetBuckets[userID]
	if n := len(list); n > 0 {
		if list[n-1].minute == minIdx {
			list[n-1].durationNs += durNs
			e.budgetBuckets[userID] = list

			return
		}
		if minIdx < list[n-1].minute {
			e.budgetBuckets[userID] = append(list, budgetBucket{
				minute:     minIdx,
				durationNs: durNs,
			})
			e.sortAndPruneBucketsLocked(userID, math.MinInt64)

			return
		}
	}

	e.budgetBuckets[userID] = append(list, budgetBucket{
		minute:     minIdx,
		durationNs: durNs,
	})
}

func (e *Engine) sortAndPruneBucketsLocked(userID string, cutoffMinute int64) {
	list := e.budgetBuckets[userID]
	if len(list) == 0 {
		delete(e.budgetBuckets, userID)

		return
	}

	slices.SortFunc(list, func(a, b budgetBucket) int {
		if a.minute < b.minute {
			return -1
		}
		if a.minute > b.minute {
			return 1
		}

		return 0
	})

	// Merge duplicate minutes after sorting.
	merged := list[:0]
	for _, b := range list {
		if b.minute < cutoffMinute || b.durationNs <= 0 {
			continue
		}
		if len(merged) > 0 && merged[len(merged)-1].minute == b.minute {
			merged[len(merged)-1].durationNs += b.durationNs
		} else {
			merged = append(merged, b)
		}
	}

	if len(merged) == 0 {
		delete(e.budgetBuckets, userID)

		return
	}

	e.budgetBuckets[userID] = merged
}

func (e *Engine) pruneBucketsBeforeLocked(userID string, cutoffMinute int64) {
	list := e.budgetBuckets[userID]
	if len(list) == 0 {
		return
	}

	// Fast path: already sorted and head is in range.
	if list[0].minute >= cutoffMinute {
		return
	}

	drop := 0
	for drop < len(list) && list[drop].minute < cutoffMinute {
		drop++
	}
	if drop >= len(list) {
		delete(e.budgetBuckets, userID)

		return
	}

	remaining := make([]budgetBucket, len(list)-drop)
	copy(remaining, list[drop:])
	e.budgetBuckets[userID] = remaining
}

func (e *Engine) pruneBudgetResetsLocked(now time.Time) {
	if len(e.state.BudgetResetAt) == 0 {
		return
	}

	maxW := e.maxBudgetWindowLocked()
	for userID, resetAt := range e.state.BudgetResetAt {
		if _, ok := e.cfg.Users[userID]; !ok {
			delete(e.state.BudgetResetAt, userID)

			continue
		}
		if maxW <= 0 || now.Sub(resetAt) > maxW {
			delete(e.state.BudgetResetAt, userID)
		}
	}
}

// ResetUserBudgets clears all rolling active-time budgets for userID and persists
// a reset watermark in state.yaml so restarts do not restore cleared usage.
func (e *Engine) ResetUserBudgets(userID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	now := e.now().UTC()
	prevMap := make(map[string]time.Time, len(e.state.BudgetResetAt))
	maps.Copy(prevMap, e.state.BudgetResetAt)
	prevBuckets := e.budgetBuckets[userID]

	if e.state.BudgetResetAt == nil {
		e.state.BudgetResetAt = make(map[string]time.Time)
	}
	e.state.BudgetResetAt[userID] = now
	delete(e.budgetBuckets, userID)

	if err := e.saveStateLocked(); err != nil {
		e.state.BudgetResetAt = prevMap
		if len(prevBuckets) > 0 {
			e.budgetBuckets[userID] = prevBuckets
		}

		return err
	}

	return nil
}

func (e *Engine) userBudgetStatusesLocked(userID string, now time.Time, includeReleases bool) []BudgetStatus {
	if len(e.budgetDefs) == 0 {
		return nil
	}

	u, ok := e.cfg.Users[userID]
	if !ok || u.Role == config.RoleAdmin {
		return nil
	}

	list := e.budgetBuckets[userID]

	out := make([]BudgetStatus, 0, len(e.budgetDefs))
	for _, d := range e.budgetDefs {
		out = append(out, evalBudgetStatus(d, list, now, includeReleases))
	}

	return out
}

func evalBudgetStatus(
	d budgetDef,
	buckets []budgetBucket,
	now time.Time,
	includeReleases bool,
) BudgetStatus {
	cutoffMin := minuteOf(now.Add(-d.window))
	windowMin := max(int64(d.window/time.Minute), 1)

	var usedNs int64
	var oldestMin int64
	for _, b := range slices.Backward(buckets) {
		if b.minute < cutoffMin {
			break
		}
		usedNs += b.durationNs
		oldestMin = b.minute
	}

	limitNs := int64(d.limit)
	usedSec := float64(usedNs) / float64(time.Second)
	limitSec := float64(limitNs) / float64(time.Second)
	util := 0.0
	if limitNs > 0 {
		util = usedSec / limitSec
	}

	status := BudgetStatus{
		ID:            d.id,
		Label:         d.label,
		WindowSeconds: int64(d.window / time.Second),
		UsedSeconds:   usedSec,
		LimitSeconds:  limitSec,
		Utilization:   util,
	}

	if usedNs > 0 {
		status.OldestExpires = (oldestMin + windowMin + 1) * 60
		if includeReleases {
			status.Releases = buildBudgetReleases(buckets, cutoffMin, windowMin, now)
		}
	}

	if usedNs >= limitNs {
		status.Exhausted = true
		status.AvailableAt = budgetAvailableAt(buckets, cutoffMin, windowMin, usedNs, limitNs, now)
	}

	return status
}

const maxBudgetReleaseSteps = 24

func buildBudgetReleases(
	buckets []budgetBucket,
	cutoffMin, windowMin int64,
	now time.Time,
) []BudgetRelease {
	nowUnix := now.UTC().Unix()
	var raw []BudgetRelease
	for _, b := range buckets {
		if b.minute < cutoffMin || b.durationNs <= 0 {
			continue
		}
		expAt := max((b.minute+windowMin+1)*60, nowUnix+1)
		secs := float64(b.durationNs) / float64(time.Second)
		if n := len(raw); n > 0 && raw[n-1].At == expAt {
			raw[n-1].Seconds += secs
		} else {
			raw = append(raw, BudgetRelease{At: expAt, Seconds: secs})
		}
	}
	if len(raw) <= maxBudgetReleaseSteps {
		return raw
	}

	firstAt := raw[0].At
	lastAt := raw[len(raw)-1].At
	span := max(lastAt-firstAt, 1)
	step := max((span+maxBudgetReleaseSteps-1)/maxBudgetReleaseSteps, 60)

	merged := make([]BudgetRelease, 0, maxBudgetReleaseSteps)
	lastIdx := int64(-1)
	for _, r := range raw {
		idx := min((r.At-firstAt)/step, maxBudgetReleaseSteps-1)
		if idx == lastIdx && len(merged) > 0 {
			merged[len(merged)-1].Seconds += r.Seconds
		} else {
			merged = append(merged, BudgetRelease{At: r.At, Seconds: r.Seconds})
			lastIdx = idx
		}
	}

	return merged
}

func budgetAvailableAt(
	buckets []budgetBucket,
	cutoffMin, windowMin, usedNs, limitNs int64,
	now time.Time,
) int64 {
	// Walk oldest-first to find the first minute whose expiry brings usedNs strictly below limitNs.
	remaining := usedNs
	var availMin int64
	for _, b := range buckets {
		if b.minute < cutoffMin {
			continue
		}
		remaining -= b.durationNs
		availMin = b.minute + windowMin + 1
		if remaining < limitNs {
			break
		}
	}
	if availMin <= 0 {
		return 0
	}

	availTs := availMin * 60
	if minNow := now.UTC().Unix() + 1; availTs < minNow {
		availTs = minNow
	}

	return availTs
}

func (e *Engine) checkBudgetsLocked(userID string, now time.Time) (bool, BudgetStatus, int64) {
	statuses := e.userBudgetStatusesLocked(userID, now, false)
	if len(statuses) == 0 {
		return false, BudgetStatus{}, 0
	}

	var blocking BudgetStatus
	var latestAvail int64
	blocked := false
	for _, bs := range statuses {
		if !bs.Exhausted {
			continue
		}
		if !blocked || bs.AvailableAt > latestAvail {
			blocked = true
			blocking = bs
			latestAvail = bs.AvailableAt
		}
	}

	return blocked, blocking, latestAvail
}

func formatBudgetWait(availUnix int64, now time.Time) string {
	if availUnix <= 0 {
		return "shortly"
	}

	if now.IsZero() {
		now = time.Now()
	}
	wait := time.Unix(availUnix, 0).Sub(now)
	if wait <= 0 {
		return "shortly"
	}
	if wait < time.Minute {
		secs := max(int(math.Ceil(wait.Seconds())), 1)

		return fmt.Sprintf("%ds", secs)
	}
	if wait < time.Hour {
		return fmt.Sprintf("%dm", int(math.Ceil(wait.Minutes())))
	}
	hours := int(wait / time.Hour)
	mins := int((wait % time.Hour) / time.Minute)
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}

	return fmt.Sprintf("%dh %dm", hours, mins)
}
