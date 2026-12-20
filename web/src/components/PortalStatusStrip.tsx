import { useEffect, useMemo, useRef, useState } from 'preact/hooks'

import { formatClockWithRemaining, formatTokens } from '../format'
import { cancelMyReservation, setMyReservation, type MemberStatus } from '../portalApi'
import { InfoTip } from './InfoTip'
import { Popover } from './Popover'
import { exhaustedBudgetSummary } from './UsageLimitsCard'

interface PortalStatusStripProps {
  status: MemberStatus
  nowMs: number
  readOnly?: boolean
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

const PRESET_DURATIONS: { value: string; label: string; seconds: number }[] = [
  { value: '15m', label: '15m', seconds: 15 * 60 },
  { value: '30m', label: '30m', seconds: 30 * 60 },
  { value: '1h', label: '1h', seconds: 60 * 60 },
  { value: '2h', label: '2h', seconds: 2 * 60 * 60 },
  { value: '4h', label: '4h', seconds: 4 * 60 * 60 },
  { value: '8h', label: '8h', seconds: 8 * 60 * 60 },
]

export function PortalStatusStrip({ status, nowMs, readOnly = false, onRefresh, onNotify }: PortalStatusStripProps) {
  const [reserveOpen, setReserveOpen] = useState(false)
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [watchOpen, setWatchOpen] = useState(() => {
    try {
      return window.localStorage.getItem('kapi_notify_open') === '1'
    } catch {
      return false
    }
  })

  const isBlockedNow =
    status.maintenance.enabled ||
    status.me.access === 'paused' ||
    status.me.access === 'waiting' ||
    Boolean(exhaustedBudgetSummary(status.me.budgets))

  const prevBlockedRef = useRef(isBlockedNow)

  useEffect(() => {
    if (readOnly) {
      return
    }
    const wasBlocked = prevBlockedRef.current
    prevBlockedRef.current = isBlockedNow

    if (!watchOpen) {
      return
    }
    if (!isBlockedNow) {
      setWatchOpen(false)
      try {
        window.localStorage.removeItem('kapi_notify_open')
      } catch {
        // Ignore storage restrictions.
      }
      if (wasBlocked) {
        onNotify('ok', 'Server is open and ready for your requests')
        if (typeof Notification !== 'undefined' && Notification.permission === 'granted') {
          try {
            new Notification('kapi: server is open', {
              body: 'Your access is available again.',
            })
          } catch {
            // Ignore browser notification restrictions.
          }
        }
      }
    }
  }, [isBlockedNow, watchOpen, onNotify, readOnly])

  useEffect(() => {
    if (readOnly) {
      return
    }
    const baseTitle = 'kapi'
    if (watchOpen && isBlockedNow) {
      document.title = '● Waiting · kapi'
    } else if ((status.concurrency.streaming ?? 0) > 0) {
      document.title = `● ${status.concurrency.streaming} live · kapi`
    } else {
      document.title = baseTitle
    }
    return () => {
      document.title = baseTitle
    }
  }, [readOnly, watchOpen, isBlockedNow, status.concurrency.streaming])

  const toggleNotifyWhenOpen = async () => {
    if (readOnly) {
      return
    }
    if (watchOpen) {
      setWatchOpen(false)
      try {
        window.localStorage.removeItem('kapi_notify_open')
      } catch {
        // Ignore storage restrictions.
      }
      onNotify('info', 'Availability alert turned off')
      return
    }
    if (typeof Notification !== 'undefined' && Notification.permission === 'default') {
      try {
        await Notification.requestPermission()
      } catch {
        // Fall back to in-tab toast and title alert.
      }
    }
    setWatchOpen(true)
    try {
      window.localStorage.setItem('kapi_notify_open', '1')
    } catch {
      // Ignore storage restrictions.
    }
    onNotify('info', 'Will notify you as soon as the server opens')
  }

  const maxSec = status.self_reservation.max_duration_seconds ?? 0
  const maxLabel = status.self_reservation.max_duration

  const durationOptions = useMemo(() => {
    if (maxSec <= 0) {
      return []
    }
    const filtered = PRESET_DURATIONS.filter((opt) => opt.seconds <= maxSec)
    if (maxLabel && !filtered.some((opt) => opt.seconds === maxSec)) {
      return [...filtered, { value: maxLabel, label: maxLabel, seconds: maxSec }]
    }
    return filtered
  }, [maxSec, maxLabel])

  const [duration, setDuration] = useState(() => durationOptions[0]?.value ?? '30m')
  const selectedDuration = durationOptions.some((o) => o.value === duration)
    ? duration
    : (durationOptions[0]?.value ?? '')

  const res = status.reservation
  const maint = status.maintenance
  const me = status.me
  const exhaustedBudget = exhaustedBudgetSummary(me.budgets)

  let stateClass = 'state-open'
  let badgeTone = 'ok'
  let badgeText = 'OPEN'
  let detail = 'All allowed models are ready to use.'
  let subReason = ''

  if (maint.enabled) {
    stateClass = 'state-maint'
    badgeTone = 'fail'
    badgeText = 'MAINTENANCE'
    detail =
      status.concurrency.in_flight > 0
        ? `Draining: ${status.concurrency.in_flight} active request(s) running.`
        : 'Temporarily paused for maintenance.'
    subReason = maint.reason ?? ''
  } else if (me.access === 'paused') {
    stateClass = 'state-maint'
    badgeTone = 'warn'
    badgeText = 'PAUSED'
    detail = me.pause?.until
      ? `Your access is paused until ${formatClockWithRemaining(me.pause.until, nowMs)}.`
      : 'Your access is currently paused.'
    subReason = me.pause?.reason ?? ''
  } else if (res?.kind === 'manual' && !res.is_mine) {
    stateClass = 'state-manual'
    badgeTone = 'purple'
    badgeText = `RESERVED · ${res.user_name}`
    detail = res.until
      ? `Until ${formatClockWithRemaining(res.until, nowMs)}.`
      : 'Indefinite exclusive reservation.'
    subReason = res.reason ?? ''
  } else if (res?.kind === 'auto' && !res.is_mine) {
    stateClass = 'state-auto'
    badgeTone = 'info'
    badgeText = `AUTO-RESERVED · ${res.user_name}`
    if (res.in_use) {
      detail = `In use, releases ${res.cooldown ?? status.auto_reserve_cooldown ?? ''} after last triggering request.`
    } else if (res.until) {
      detail = `Until ${formatClockWithRemaining(res.until, nowMs)}.`
    } else {
      detail = 'Releasing soon.'
    }
  } else if (exhaustedBudget) {
    stateClass = 'state-maint'
    badgeTone = 'warn'
    badgeText = 'BUDGET EXHAUSTED'
    detail = exhaustedBudget.available_at
      ? `${exhaustedBudget.label} exhausted, available again at ${formatClockWithRemaining(exhaustedBudget.available_at, nowMs)}.`
      : `${exhaustedBudget.label} exhausted.`
  } else if (res?.kind === 'manual') {
    stateClass = 'state-manual'
    badgeTone = 'purple'
    badgeText = 'RESERVED · YOU'
    detail = res.until
      ? `Until ${formatClockWithRemaining(res.until, nowMs)}.`
      : 'Indefinite exclusive reservation.'
    subReason = res.reason ?? ''
  } else if (res?.kind === 'auto') {
    stateClass = 'state-auto'
    badgeTone = 'info'
    badgeText = 'AUTO-RESERVED · YOU'
    if (res.in_use) {
      detail = `In use, releases ${res.cooldown ?? status.auto_reserve_cooldown ?? ''} after last triggering request.`
    } else if (res.until) {
      detail = `Until ${formatClockWithRemaining(res.until, nowMs)}.`
    } else {
      detail = 'Releasing soon.'
    }
  }

  const slotLabel =
    status.concurrency.max > 0
      ? `${status.concurrency.counted}/${status.concurrency.max} slots`
      : `${status.concurrency.in_flight} active`

  const slotTip =
    status.concurrency.max > 0
      ? 'In-flight inference requests against the configured upstream concurrency cap. Embeddings requests are exempt.'
      : 'Total inference requests currently in flight against the upstream.'

  const submitReserve = async (e: Event) => {
    e.preventDefault()
    if (!selectedDuration) {
      return
    }
    setBusy(true)
    try {
      await setMyReservation(selectedDuration, reason)
      setReserveOpen(false)
      setReason('')
      onNotify('ok', `Reserved server for ${selectedDuration}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const handleCancel = async () => {
    setBusy(true)
    try {
      await cancelMyReservation()
      onNotify('info', 'Reservation canceled')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const showCancelButton = Boolean(res?.is_mine && res.self_reserved)
  const showReserveButton =
    status.self_reservation.enabled && status.self_reservation.can_reserve && durationOptions.length > 0
  const showBlockedReserveButton =
    status.self_reservation.enabled && !status.self_reservation.can_reserve && !showCancelButton

  return (
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        <span class={`badge ${badgeTone}`}>{badgeText}</span>
        <InfoTip
          text="Current shared server availability. Reservations give one user exclusive access until the timer ends or is canceled."
          label="About current status"
        />
        <span class="status-detail">{detail}</span>
        {subReason && <span class="status-reason">Note: {subReason}</span>}
      </div>

      <div class="status-right">
        {(status.concurrency.streaming ?? 0) > 0 && (
          <span
            class="live-flow-pill num"
            title="SSE output chunks streamed across active requests (roughly 1 to 4 tokens per chunk). Exact token counts are reported when each stream finishes."
          >
            <span class="live-pulse-dot streaming" aria-hidden="true" />
            {status.concurrency.streamed_tokens
              ? `${formatTokens(status.concurrency.streamed_tokens)} chunks`
              : `${status.concurrency.streaming} streaming`}
          </span>
        )}
        <span
          class={`slots-pill num${status.concurrency.in_flight > 0 ? ' active' : ''}`}
          title={`${status.concurrency.in_flight} total in-flight requests`}
        >
          {status.concurrency.in_flight > 0 && <span class="live-pulse-dot" aria-hidden="true" />}
          {slotLabel}
        </span>
        <InfoTip text={slotTip} label="About concurrency slots" />
        {isBlockedNow && !readOnly && (
          <button
            type="button"
            class={`btn sm${watchOpen ? ' primary' : ''}`}
            onClick={() => void toggleNotifyWhenOpen()}
            title="Show a browser alert and toast as soon as your access becomes available"
          >
            {watchOpen ? 'Alert armed' : 'Notify when open'}
          </button>
        )}
        {showCancelButton && (
          <button
            type="button"
            class="btn sm danger"
            disabled={busy || readOnly}
            title={readOnly ? 'Preview mode: use Admin controls to place or cancel reservations.' : undefined}
            onClick={() => void handleCancel()}
          >
            Cancel my reservation
          </button>
        )}
        {showBlockedReserveButton && (
          <button
            type="button"
            class="btn sm"
            disabled
            title={status.self_reservation.blocked_reason || 'Self-reservation is currently unavailable.'}
          >
            Reserve server
          </button>
        )}
        {showReserveButton && (
          <Popover
            open={!readOnly && reserveOpen}
            onClose={() => setReserveOpen(false)}
            trigger={
              <button
                type="button"
                class="btn sm primary"
                disabled={busy || readOnly}
                title={readOnly ? 'Preview mode: use Admin controls to place or cancel reservations.' : undefined}
                aria-expanded={!readOnly && reserveOpen}
                onClick={() => {
                  if (!readOnly) {
                    setReserveOpen((v) => !v)
                  }
                }}
              >
                Reserve server
              </button>
            }
          >
            <form onSubmit={(e) => void submitReserve(e)}>
              <div class="popover-title">
                Reserve server (up to {maxLabel})
              </div>
              <div class="popover-field">
                <label htmlFor="self-res-duration">Duration</label>
                <select
                  id="self-res-duration"
                  class="select"
                  value={selectedDuration}
                  onChange={(e) => setDuration((e.currentTarget as HTMLSelectElement).value)}
                >
                  {durationOptions.map((opt) => (
                    <option key={opt.value} value={opt.value}>
                      {opt.label}
                    </option>
                  ))}
                </select>
              </div>
              <div class="popover-field">
                <label htmlFor="self-res-reason">Reason (optional)</label>
                <input
                  id="self-res-reason"
                  type="text"
                  class="input"
                  maxLength={200}
                  placeholder="Focused coding, eval run..."
                  value={reason}
                  onInput={(e) => setReason((e.currentTarget as HTMLInputElement).value)}
                />
              </div>
              <div class="popover-actions">
                <button type="button" class="btn sm" onClick={() => setReserveOpen(false)}>
                  Cancel
                </button>
                <button type="submit" class="btn sm primary" disabled={busy}>
                  Reserve
                </button>
              </div>
            </form>
          </Popover>
        )}
      </div>
    </section>
  )
}
