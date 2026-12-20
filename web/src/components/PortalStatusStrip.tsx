import { useMemo, useState } from 'preact/hooks'

import { formatClockWithRemaining } from '../format'
import { cancelMyReservation, setMyReservation, type MemberStatus } from '../portalApi'
import { InfoTip } from './InfoTip'
import { Popover } from './Popover'

interface PortalStatusStripProps {
  status: MemberStatus
  nowMs: number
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

function parseDurationSeconds(raw: string | undefined): number {
  if (!raw) {
    return 0
  }
  let total = 0
  const re = /(\d+)(h|m|s)/g
  let match: RegExpExecArray | null = re.exec(raw)
  while (match !== null) {
    const n = Number(match[1])
    if (match[2] === 'h') total += n * 3600
    else if (match[2] === 'm') total += n * 60
    else total += n
    match = re.exec(raw)
  }
  return total
}

export function PortalStatusStrip({ status, nowMs, onRefresh, onNotify }: PortalStatusStripProps) {
  const [reserveOpen, setReserveOpen] = useState(false)
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)

  const maxSec = useMemo(
    () => parseDurationSeconds(status.self_reservation.max_duration),
    [status.self_reservation.max_duration],
  )

  const durationOptions = useMemo(() => {
    const filtered = PRESET_DURATIONS.filter((opt) => maxSec > 0 && opt.seconds <= maxSec)
    if (filtered.length > 0) {
      return filtered
    }
    if (status.self_reservation.max_duration && maxSec > 0) {
      return [{ value: status.self_reservation.max_duration, label: status.self_reservation.max_duration, seconds: maxSec }]
    }
    return []
  }, [maxSec, status.self_reservation.max_duration])

  const [duration, setDuration] = useState(() => durationOptions[0]?.value ?? '30m')
  const selectedDuration = durationOptions.some((o) => o.value === duration)
    ? duration
    : (durationOptions[0]?.value ?? '')

  const res = status.reservation
  const maint = status.maintenance
  const me = status.me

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
  } else if (res?.kind === 'manual') {
    stateClass = 'state-manual'
    badgeTone = 'purple'
    badgeText = res.is_mine ? 'RESERVED · YOU' : `RESERVED · ${res.user_name}`
    detail = res.until
      ? `Until ${formatClockWithRemaining(res.until, nowMs)}.`
      : 'Indefinite exclusive reservation.'
    subReason = res.reason ?? ''
  } else if (res?.kind === 'auto') {
    stateClass = 'state-auto'
    badgeTone = 'info'
    badgeText = res.is_mine ? 'AUTO-RESERVED · YOU' : `AUTO-RESERVED · ${res.user_name}`
    detail = res.in_use
      ? `In use, releases ${res.cooldown ?? status.auto_reserve_cooldown ?? ''} after last request.`
      : `Until ${formatClockWithRemaining(res.until, nowMs)}.`
  }

  const slotLabel =
    status.concurrency.max > 0
      ? `${status.concurrency.counted}/${status.concurrency.max} slots`
      : `${status.concurrency.in_flight} active`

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

  const showReserveButton = status.self_reservation.enabled && status.self_reservation.can_reserve && durationOptions.length > 0
  const showCancelButton = Boolean(res?.is_mine)

  return (
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        <span class={`badge ${badgeTone}`}>{badgeText}</span>
        <InfoTip
          text="Current shared server availability. Reservations give one user exclusive access until the timer ends or is canceled."
          label="About current status"
        />
        <div class="status-text">
          <span>{detail}</span>
          {subReason && <span class="status-reason">({subReason})</span>}
        </div>
      </div>

      <div class="status-controls">
        <span class="slot-meter mono num" title="Active concurrency slots on the shared hardware">
          {slotLabel}
        </span>
        {showCancelButton && (
          <button
            type="button"
            class="btn sm danger"
            disabled={busy}
            onClick={() => void handleCancel()}
          >
            Cancel my reservation
          </button>
        )}
        {showReserveButton && (
          <Popover
            open={reserveOpen}
            onClose={() => setReserveOpen(false)}
            trigger={
              <button
                type="button"
                class="btn sm primary"
                disabled={busy}
                aria-expanded={reserveOpen}
                onClick={() => setReserveOpen((v) => !v)}
              >
                Reserve server
              </button>
            }
          >
            <form onSubmit={(e) => void submitReserve(e)}>
              <div class="popover-title">
                Reserve server (up to {status.self_reservation.max_duration})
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
