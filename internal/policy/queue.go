package policy

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"time"
)

const (
	maxQueuedBodyBytes    int64 = 64 << 20 // 64 MiB process-wide queued body RAM guard.
	maxQueuedRequests           = 32       // Per group. The queue timeout keeps the queue short, this only bounds bursts.
	ewmaAlpha                   = 0.2
	ewmaMinSamples              = 5
	ewmaMinSampleSecs           = 2.0
	ewmaMaxSampleSecs           = 300.0
	maxAdaptiveRetryAfter       = 59
)

type ewmaDuration struct {
	value   float64
	samples int
}

type admitResult struct {
	dec   Decision
	lease *Lease
}

type queueWaiter struct {
	id        uint64
	userID    string
	userName  string
	clientID  string
	model     string
	queuedAt  time.Time
	timeoutAt time.Time
	cancel    context.CancelFunc
	opts      AdmitOptions
	bodyBytes int64
	ch        chan admitResult
}

func (e *Engine) recordGroupDurationLocked(groupID string, elapsed float64) {
	if elapsed <= 0 {
		return
	}
	sample := min(max(elapsed, ewmaMinSampleSecs), ewmaMaxSampleSecs)
	ew := e.groupEWMA[groupID]
	if ew == nil {
		e.groupEWMA[groupID] = &ewmaDuration{value: sample, samples: 1}
		return
	}
	ew.value = ewmaAlpha*sample + (1-ewmaAlpha)*ew.value
	ew.samples++
}

func (e *Engine) capacityDeniedLocked(groupID, targetLabel string, maxConc int, now time.Time) Decision {
	secs := nextCapacityRetryAfterSecs()
	if ew := e.groupEWMA[groupID]; ew != nil && ew.samples >= ewmaMinSamples {
		bestRemaining := 0.0
		found := false
		for _, req := range e.active {
			if req.exemptConcurrency || req.groupID != groupID {
				continue
			}
			rem := ew.value - now.Sub(req.startedAt).Seconds()
			if rem > 0 && (!found || rem < bestRemaining) {
				bestRemaining = rem
				found = true
			}
		}
		if found {
			jitter := rand.IntN(4) //nolint:gosec // Non-cryptographic retry jitter.
			secs = min(max(int(math.Ceil(bestRemaining))+jitter, minRetryAfterSecs), maxAdaptiveRetryAfter)
		}
	}

	return Decision{
		HTTPStatus:        http.StatusServiceUnavailable,
		Reason:            "server_busy",
		Message:           fmt.Sprintf("%s is at capacity, retry in %ds", targetLabel, secs),
		RetryAfterSeconds: secs,
		ConcurrencyLimit:  maxConc,
	}
}

// AdmitWait evaluates admission atomically and, when the target group is full and has
// fair queueing enabled, parks the caller until a slot opens, the queue timeout expires,
// or ctx is canceled. Waiters never enter e.active and never acquire Auto-Reserve while waiting.
func (e *Engine) AdmitWait(
	ctx context.Context,
	userID, clientID, model string,
	cancel context.CancelFunc,
	opts AdmitOptions,
) (Decision, *Lease) {
	e.mu.Lock()
	now := e.now()
	dec, lease := e.admitLocked(userID, clientID, model, cancel, opts, now, false, 0)
	if dec.Allowed || dec.Reason != "server_busy" {
		e.mu.Unlock()
		return dec, lease
	}

	groupID := e.resolveAdmitGroupLocked(model, opts)
	g, ok := e.effectiveGroupLocked(groupID)
	bodyBytes := max(int64(opts.BodyBytes), 0)
	if !ok ||
		opts.ExemptConcurrency ||
		g.MaxConcurrentRequests <= 0 ||
		g.QueueTimeout <= 0 ||
		len(e.waiters[groupID]) >= maxQueuedRequests ||
		e.queuedBodyBytes+bodyBytes > maxQueuedBodyBytes {
		e.mu.Unlock()
		return dec, nil
	}

	timeout := g.QueueTimeout
	e.nextReqID++
	w := &queueWaiter{
		id:        e.nextReqID,
		userID:    userID,
		userName:  e.cfg.Users[userID].Name,
		clientID:  clientID,
		model:     model,
		queuedAt:  now,
		timeoutAt: now.Add(timeout),
		cancel:    cancel,
		opts:      opts,
		bodyBytes: bodyBytes,
		ch:        make(chan admitResult, 1),
	}
	e.waiters[groupID] = append(e.waiters[groupID], w)
	e.queuedBodyBytes += w.bodyBytes
	e.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case res := <-w.ch:
		return res.dec, res.lease
	case <-ctx.Done():
		e.mu.Lock()
		removed := e.removeWaiterLocked(groupID, w)
		e.mu.Unlock()
		if !removed {
			res := <-w.ch
			if res.lease != nil {
				res.lease.Release()
			}
		}

		return Decision{
			HTTPStatus: 499,
			Reason:     "client_canceled",
			Message:    "Client disconnected while queued",
		}, nil
	case <-timer.C:
		e.mu.Lock()
		removed := e.removeWaiterLocked(groupID, w)
		var capDec Decision
		if removed {
			curMaxConc := e.groupMaxConcurrentLocked(groupID)
			capDec = e.capacityDeniedLocked(
				groupID,
				e.groupTargetLabelLocked(groupID),
				curMaxConc,
				e.now(),
			)
		}
		e.mu.Unlock()
		if !removed {
			res := <-w.ch
			return res.dec, res.lease
		}

		return capDec, nil
	}
}

func (e *Engine) removeWaiterLocked(groupID string, target *queueWaiter) bool {
	list := e.waiters[groupID]
	for i, w := range list {
		if w == target {
			e.waiters[groupID] = append(list[:i], list[i+1:]...)
			if len(e.waiters[groupID]) == 0 {
				delete(e.waiters, groupID)
			}
			e.queuedBodyBytes -= w.bodyBytes
			if e.queuedBodyBytes < 0 {
				e.queuedBodyBytes = 0
			}

			return true
		}
	}

	return false
}

// dispatchLocked fills free slots from the queue. The user with the fewest running requests goes
// first. On a tie, the user whose last request started longest ago goes first, so users take turns
// even when the group runs one request at a time.
func (e *Engine) dispatchLocked(groupID string, now time.Time) {
	maxConc := e.groupMaxConcurrentLocked(groupID)

	for len(e.waiters[groupID]) > 0 && (maxConc <= 0 || e.countedActiveInGroupLocked(groupID) < maxConc) {
		list := e.waiters[groupID]
		activeByUser := make(map[string]int)
		for _, req := range e.active {
			if !req.exemptConcurrency && req.groupID == groupID {
				activeByUser[req.userID]++
			}
		}

		seenUser := make(map[string]bool)
		bestIdx := -1
		bestActive := 0
		var bestStart uint64
		for i, w := range list {
			// Only the oldest queued request per user is eligible (FIFO within a user).
			if seenUser[w.userID] {
				continue
			}
			seenUser[w.userID] = true
			count := activeByUser[w.userID]
			lastStart := e.lastStartSeq[groupUserKey{group: groupID, user: w.userID}]
			if bestIdx == -1 || count < bestActive || (count == bestActive && lastStart < bestStart) {
				bestIdx = i
				bestActive = count
				bestStart = lastStart
			}
		}
		if bestIdx < 0 {
			break
		}

		w := list[bestIdx]
		e.removeWaiterLocked(groupID, w)

		dec, lease := e.admitLocked(w.userID, w.clientID, w.model, w.cancel, w.opts, now, true, w.id)
		w.ch <- admitResult{dec: dec, lease: lease}
		if !dec.Allowed && dec.Reason == "server_busy" {
			break
		}
	}
}

func requestAbortedDecision() Decision {
	return Decision{
		HTTPStatus: http.StatusServiceUnavailable,
		Reason:     "request_aborted",
		Message:    "Request canceled by administrator",
		NoRetry:    true,
	}
}
