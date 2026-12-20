import { useState } from 'preact/hooks'

import { apiRequest, type Status } from '../api'
import { formatClockWithRemaining, formatTokens } from '../format'
import { InfoTip } from './InfoTip'
import { Popover } from './Popover'

interface StatusStripProps {
  status: Status
  nowMs: number
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

const DURATION_OPTIONS = [
  { value: '30m', label: '30m' },
  { value: '1h', label: '1h' },
  { value: '2h', label: '2h' },
  { value: '4h', label: '4h' },
  { value: '8h', label: '8h' },
  { value: '', label: 'Indefinite' },
]

export function StatusStrip({ status, nowMs, onRefresh, onNotify }: StatusStripProps) {
  const [reserveOpen, setReserveOpen] = useState(false)
  const [noteOpen, setNoteOpen] = useState(false)
  const [user, setUser] = useState(() => status.users[0]?.id ?? '')
  const [duration, setDuration] = useState('2h')
  const [reason, setReason] = useState('')
  const [editNote, setEditNote] = useState('')
  const [busy, setBusy] = useState(false)

  const res = status.reservation
  const maint = status.maintenance

  let stateClass = 'state-open'
  let badgeTone = 'ok'
  let badgeText = 'OPEN'
  let detail = 'All allowed users can run inference.'
  let subReason = ''

  if (maint.enabled) {
    stateClass = 'state-maint'
    badgeTone = 'fail'
    badgeText = 'MAINTENANCE'
    detail =
      status.concurrency.in_flight > 0
        ? `Draining: ${status.concurrency.in_flight} active request(s) running.`
        : 'Drained (0 active requests).'
    subReason = maint.reason ?? ''
  } else if (res?.kind === 'manual') {
    stateClass = 'state-manual'
    badgeTone = 'purple'
    badgeText = `RESERVED · ${res.user_name}`
    detail = res.until
      ? `Until ${formatClockWithRemaining(res.until, nowMs)}.`
      : 'Indefinite exclusive reservation.'
    subReason = res.reason ?? ''
  } else if (res?.kind === 'auto') {
    stateClass = 'state-auto'
    badgeTone = 'info'
    badgeText = `AUTO-RESERVED · ${res.user_name}`
    detail = res.in_use
      ? `In use, releases ${res.cooldown ?? status.auto_reserve_cooldown ?? ''} after last triggering request.`
      : `Until ${formatClockWithRemaining(res.until, nowMs)}.`
  }

  const slotLabel =
    status.concurrency.max > 0
      ? `${status.concurrency.counted}/${status.concurrency.max} slots`
      : `${status.concurrency.in_flight} active`

  const submitReserve = async (e: Event) => {
    e.preventDefault()
    const targetUser = user || status.users[0]?.id
    if (!targetUser) {
      return
    }
    setBusy(true)
    try {
      const payload: { user: string; duration?: string; reason?: string } = { user: targetUser }
      if (duration) {
        payload.duration = duration
      }
      if (reason.trim()) {
        payload.reason = reason.trim()
      }
      await apiRequest('PUT', '/reservation', payload)
      setReserveOpen(false)
      setReason('')
      onNotify('ok', 'Reservation active')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const extendReservation = async (extendBy: string) => {
    if (!res) {
      return
    }
    setBusy(true)
    try {
      const payload: { extend_by: string; start_at?: string } = { extend_by: extendBy }
      if (res.start_at) {
        payload.start_at = res.start_at
      }
      await apiRequest('PATCH', '/reservation', payload)
      onNotify('ok', `Extended reservation by ${extendBy}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const saveNote = async (e: Event) => {
    e.preventDefault()
    if (!res) {
      return
    }
    setBusy(true)
    try {
      const payload: { reason: string; start_at?: string } = { reason: editNote.trim() }
      if (res.start_at) {
        payload.start_at = res.start_at
      }
      await apiRequest('PATCH', '/reservation', payload)
      setNoteOpen(false)
      onNotify('ok', 'Reservation note updated')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const cancelReservation = async () => {
    setBusy(true)
    try {
      await apiRequest('DELETE', '/reservation')
      onNotify('info', 'Reservation canceled')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const abortRequests = async () => {
    setBusy(true)
    try {
      const result = await apiRequest<{ aborted: number }>('DELETE', '/requests')
      onNotify('info', `Aborted ${result.aborted} request(s)`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const nonHolderActive =
    res && !maint.enabled
      ? status.requests.filter((r) => r.user !== res.user).length
      : status.requests.length

  const slotTip =
    status.concurrency.max > 0
      ? 'In-flight inference requests against the configured upstream concurrency cap. Embeddings requests are exempt.'
      : 'Total inference requests currently in flight against the upstream.'

  const stateTip = maint.enabled
    ? 'Maintenance rejects new inference with HTTP 503 while active requests finish.'
    : res?.kind === 'manual'
      ? 'A manual reservation gives one user exclusive access until it expires or is canceled.'
      : res?.kind === 'auto'
        ? 'Auto-Reserve claims exclusive access while an eligible client is active, then releases after its cooldown.'
        : 'All allowed users can run inference against the upstream.'

  return (
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        <span class={`badge ${badgeTone}`}>{badgeText}</span>
        <InfoTip text={stateTip} label="About current status" />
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

        {maint.enabled && status.concurrency.in_flight > 0 && (
          <button type="button" class="btn sm danger" disabled={busy} onClick={() => void abortRequests()}>
            Abort active ({status.concurrency.in_flight})
          </button>
        )}

        {!maint.enabled && res?.kind === 'manual' && (
          <>
            {res.until && (
              <>
                <button type="button" class="btn sm" disabled={busy} onClick={() => void extendReservation('30m')}>
                  +30m
                </button>
                <button type="button" class="btn sm" disabled={busy} onClick={() => void extendReservation('1h')}>
                  +1h
                </button>
              </>
            )}
            <Popover
              open={noteOpen}
              onClose={() => setNoteOpen(false)}
              trigger={
                <button
                  type="button"
                  class="btn sm"
                  disabled={busy}
                  onClick={() => {
                    setEditNote(res.reason ?? '')
                    setNoteOpen((v) => !v)
                  }}
                >
                  {res.reason ? 'Edit note' : 'Add note'}
                </button>
              }
            >
              <form onSubmit={(e) => void saveNote(e)}>
                <div class="popover-title">Reservation note</div>
                <div class="popover-field">
                  <label htmlFor="res-edit-note">Note (leave empty to clear)</label>
                  <input
                    id="res-edit-note"
                    class="input"
                    type="text"
                    maxLength={120}
                    value={editNote}
                    onInput={(e) => setEditNote((e.currentTarget as HTMLInputElement).value)}
                  />
                </div>
                <div class="popover-actions">
                  <button type="button" class="btn sm" onClick={() => setNoteOpen(false)}>
                    Cancel
                  </button>
                  <button type="submit" class="btn sm primary" disabled={busy}>
                    Save
                  </button>
                </div>
              </form>
            </Popover>
            {nonHolderActive > 0 && (
              <button type="button" class="btn sm danger" disabled={busy} onClick={() => void abortRequests()}>
                Abort others ({nonHolderActive})
              </button>
            )}
            <button type="button" class="btn sm danger" disabled={busy} onClick={() => void cancelReservation()}>
              Cancel
            </button>
          </>
        )}

        {!maint.enabled && res?.kind === 'auto' && (
          <button type="button" class="btn sm danger" disabled={busy} onClick={() => void cancelReservation()}>
            Cancel auto-reserve
          </button>
        )}

        {!maint.enabled && !res && status.users.length > 0 && (
          <Popover
            open={reserveOpen}
            onClose={() => setReserveOpen(false)}
            trigger={
              <button
                type="button"
                class="btn sm"
                disabled={busy}
                aria-expanded={reserveOpen}
                onClick={() => {
                  if (!user && status.users[0]) {
                    setUser(status.users[0].id)
                  }
                  setReserveOpen((v) => !v)
                }}
              >
                Reserve for...
              </button>
            }
          >
            <form onSubmit={(e) => void submitReserve(e)}>
              <div class="popover-title">Reserve upstream</div>
              <div class="popover-field">
                <label htmlFor="res-user">User</label>
                <select
                  id="res-user"
                  class="select"
                  value={user || status.users[0]?.id || ''}
                  onChange={(e) => setUser((e.currentTarget as HTMLSelectElement).value)}
                >
                  {status.users.map((u) => (
                    <option key={u.id} value={u.id}>
                      {u.name}
                    </option>
                  ))}
                </select>
              </div>
              <div class="popover-field">
                <label htmlFor="res-duration">Duration</label>
                <select
                  id="res-duration"
                  class="select"
                  value={duration}
                  onChange={(e) => setDuration((e.currentTarget as HTMLSelectElement).value)}
                >
                  {DURATION_OPTIONS.map((opt) => (
                    <option key={opt.value} value={opt.value}>
                      {opt.label}
                    </option>
                  ))}
                </select>
              </div>
              <div class="popover-field">
                <label htmlFor="res-reason">Note (optional)</label>
                <input
                  id="res-reason"
                  class="input"
                  type="text"
                  maxLength={120}
                  placeholder="Benchmark run"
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
