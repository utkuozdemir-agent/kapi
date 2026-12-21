import { useState } from 'preact/hooks'

import { apiRequest, type Status } from '../api'
import { formatClockWithRemaining, formatTokens } from '../format'
import { CapacityPopover } from './CapacityPopover'
import { InfoTip } from './InfoTip'
import { LiveHoverCard } from './LiveHoverCard'
import { Popover } from './Popover'

interface StatusStripProps {
  status: Status
  nowMs: number
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate?: (to: string) => void
}

const DURATION_OPTIONS = [
  { value: '30m', label: '30m' },
  { value: '1h', label: '1h' },
  { value: '2h', label: '2h' },
  { value: '4h', label: '4h' },
  { value: '8h', label: '8h' },
  { value: '', label: 'Indefinite' },
]

export function StatusStrip({ status, nowMs, onRefresh, onNotify, onNavigate }: StatusStripProps) {
  const [reserveOpen, setReserveOpen] = useState(false)
  const [noteOpen, setNoteOpen] = useState(false)
  const [targetGroup, setTargetGroup] = useState('')
  const [user, setUser] = useState(() => status.users[0]?.id ?? '')
  const [duration, setDuration] = useState('2h')
  const [reason, setReason] = useState('')
  const [editNote, setEditNote] = useState('')
  const [busy, setBusy] = useState(false)

  const groups = status.groups ?? []
  const queue = status.queue ?? []
  const totalQueued = queue.length
  const isMultiGroup = groups.length > 1
  const res = status.reservation
  const maint = status.maintenance
  const streamingReqs = status.requests.filter(
    (r) => Boolean(r.first_token_at) || (r.streamed_tokens ?? 0) > 0,
  )

  let stateClass = 'state-open'
  let badgeTone = 'ok'
  let badgeText = 'OPEN'
  let detail = 'All allowed users can run inference.'
  let subReason = ''

  if (isMultiGroup && !maint.enabled) {
    const openGroups = groups.filter((g) => !g.reservation).length
    stateClass = openGroups > 0 ? 'state-open' : 'state-manual'
    badgeTone = openGroups > 0 ? 'ok' : 'purple'
    badgeText = `${openGroups}/${groups.length} GROUPS OPEN`
    detail = `${status.concurrency.in_flight} active across ${groups.length} groups.`
  } else if (maint.enabled) {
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
    const maxHint = res.in_use && res.max_until ? ` Latest by ${formatClockWithRemaining(res.max_until, nowMs)}.` : ''
    detail = res.in_use
      ? `In use, releases ${res.cooldown ?? status.auto_reserve_cooldown ?? ''} after last triggering request.${maxHint}`
      : `Until ${formatClockWithRemaining(res.until, nowMs)}.`
  }

  const slotLabel = isMultiGroup
    ? totalQueued > 0
      ? `${status.concurrency.in_flight} active · ${totalQueued} queued`
      : `${status.concurrency.in_flight} active`
    : status.concurrency.max > 0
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
      const payload: { group?: string; user: string; duration?: string; reason?: string } = { user: targetUser }
      if (isMultiGroup) {
        payload.group = targetGroup || groups[0]?.id
      }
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

  const extendReservation = async (extendBy: string, groupId?: string, startAt?: string) => {
    const useStart = startAt ?? res?.start_at
    if (!groupId && !res) {
      return
    }
    setBusy(true)
    try {
      const payload: { group?: string; extend_by: string; start_at?: string } = { extend_by: extendBy }
      if (groupId) {
        payload.group = groupId
      }
      if (useStart) {
        payload.start_at = useStart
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

  const cancelReservation = async (groupId?: string) => {
    setBusy(true)
    try {
      const qs = groupId ? `?group=${encodeURIComponent(groupId)}` : ''
      await apiRequest('DELETE', `/reservation${qs}`)
      onNotify('info', 'Reservation canceled')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const abortRequests = async (groupId?: string) => {
    setBusy(true)
    try {
      const qs = groupId ? `?group=${encodeURIComponent(groupId)}` : ''
      const result = await apiRequest<{ aborted: number }>('DELETE', `/requests${qs}`)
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
      ? status.requests.filter((r) => r.user !== res.user).length +
        queue.filter((q) => q.user !== res.user).length
      : status.requests.length + queue.length
  const totalLive = status.requests.length + queue.length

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
    <>
    {isMultiGroup && (
      <section class="panel" aria-label="Resource groups" style={{ marginBottom: '0.75rem' }}>
        <div class="panel-header">
          <span class="panel-title">Groups</span>
          <span class="muted">{groups.length} contention groups</span>
        </div>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: '0.6rem', padding: '0.75rem' }}>
          {groups.map((g) => {
            const gRes = g.reservation
            let gTone = 'ok'
            let gBadge = 'OPEN'
            if (maint.enabled) {
              gTone = 'fail'
              gBadge = 'MAINTENANCE'
            } else if (gRes?.kind === 'manual') {
              gTone = 'purple'
              gBadge = `RESERVED · ${gRes.user_name}`
            } else if (gRes?.kind === 'auto') {
              gTone = 'info'
              gBadge = `AUTO · ${gRes.user_name}`
            }
            const hasAbortable =
              status.requests.some((r) => r.group === g.id && (!gRes || r.user !== gRes.user)) ||
              queue.some((q) => q.group === g.id && (!gRes || q.user !== gRes.user))
            return (
              <div
                key={g.id}
                style={{
                  border: '1px solid var(--border)',
                  borderRadius: '6px',
                  padding: '0.6rem 0.75rem',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: '0.4rem',
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.4rem' }}>
                  <strong style={{ fontSize: '0.9rem' }}>{g.name}</strong>
                  <span class={`badge ${gTone}`}>{gBadge}</span>
                </div>
                <div class="muted num" style={{ fontSize: '0.78rem', display: 'flex', gap: '0.5rem', flexWrap: 'wrap', alignItems: 'center' }}>
                  <CapacityPopover
                    group={g}
                    isMultiGroup={true}
                    align="left"
                    onRefresh={onRefresh}
                    onNotify={onNotify}
                  />
                  {!g.auto_reserve && <span>auto-reserve off</span>}
                  {gRes?.kind === 'auto' && gRes.in_use && (
                    <span>
                      in use{gRes.max_until ? `, latest by ${formatClockWithRemaining(gRes.max_until, nowMs)}` : ''}
                    </span>
                  )}
                  {gRes?.until && <span>until {formatClockWithRemaining(gRes.until, nowMs)}</span>}
                </div>
                {gRes?.reason && <div class="muted" style={{ fontSize: '0.78rem' }}>Note: {gRes.reason}</div>}
                {!maint.enabled && (
                  <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', marginTop: '0.15rem' }}>
                    {gRes?.kind === 'manual' && gRes.until && (
                      <>
                        <button
                          type="button"
                          class="btn sm"
                          disabled={busy}
                          onClick={() => void extendReservation('30m', g.id, gRes.start_at)}
                        >
                          +30m
                        </button>
                        <button
                          type="button"
                          class="btn sm"
                          disabled={busy}
                          onClick={() => void extendReservation('1h', g.id, gRes.start_at)}
                        >
                          +1h
                        </button>
                      </>
                    )}
                    {gRes && (
                      <button
                        type="button"
                        class="btn sm danger"
                        disabled={busy}
                        onClick={() => void cancelReservation(g.id)}
                      >
                        Cancel
                      </button>
                    )}
                    {!gRes && status.users.length > 0 && (
                      <button
                        type="button"
                        class="btn sm"
                        disabled={busy}
                        onClick={() => {
                          setTargetGroup(g.id)
                          if (!user && status.users[0]) {
                            setUser(status.users[0].id)
                          }
                          setReserveOpen(true)
                        }}
                      >
                        Reserve
                      </button>
                    )}
                    {hasAbortable && (
                      <button
                        type="button"
                        class="btn sm danger"
                        disabled={busy}
                        onClick={() => void abortRequests(g.id)}
                      >
                        Abort
                      </button>
                    )}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      </section>
    )}
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        <span class={`badge ${badgeTone}`}>{badgeText}</span>
        <InfoTip text={stateTip} label="About current status" />
        <span class="status-detail">{detail}</span>
        {subReason && <span class="status-reason">Note: {subReason}</span>}
      </div>

      <div class="status-right">
        {(status.concurrency.streaming ?? 0) > 0 && (
          <LiveHoverCard
            trigger={
              onNavigate ? (
                <button
                  type="button"
                  class="live-flow-pill interactive num"
                  onClick={() => onNavigate('/#live-requests')}
                >
                  <span class="live-pulse-dot streaming" aria-hidden="true" />
                  {status.concurrency.streamed_tokens
                    ? `${formatTokens(status.concurrency.streamed_tokens)} chunks`
                    : `${status.concurrency.streaming} streaming`}
                </button>
              ) : (
                <span class="live-flow-pill num">
                  <span class="live-pulse-dot streaming" aria-hidden="true" />
                  {status.concurrency.streamed_tokens
                    ? `${formatTokens(status.concurrency.streamed_tokens)} chunks`
                    : `${status.concurrency.streaming} streaming`}
                </span>
              )
            }
            content={
              <div class="live-hover-rows">
                <div class="live-hover-title">
                  {streamingReqs.length > 0
                    ? `${streamingReqs.length} streaming now`
                    : 'Streaming active'}
                </div>
                {streamingReqs.slice(0, 4).map((r) => (
                  <div key={r.id} class="live-hover-row">
                    <span class="cell-ellipsis">
                      {r.user_name} · <span class="mono">{r.model.split('/').pop()}</span>
                    </span>
                    <span class="num muted">
                      {r.streamed_tokens ? `${r.streamed_tokens.toLocaleString()} chunks` : 'active'}
                    </span>
                  </div>
                ))}
                <div class="live-hover-foot muted">
                  1 chunk is roughly 1 to 4 tokens. Click to jump to Live Requests.
                </div>
              </div>
            }
          />
        )}
        {!isMultiGroup && groups[0] ? (
          <CapacityPopover
            group={groups[0]}
            isMultiGroup={false}
            onRefresh={onRefresh}
            onNotify={onNotify}
          />
        ) : (
          <>
            <span
              class={`slots-pill num${status.concurrency.in_flight > 0 ? ' active' : ''}`}
              title={`${status.concurrency.in_flight} total in-flight requests`}
            >
              {status.concurrency.in_flight > 0 && <span class="live-pulse-dot" aria-hidden="true" />}
              {slotLabel}
            </span>
            <InfoTip text={slotTip} label="About concurrency slots" />
          </>
        )}

        {maint.enabled && totalLive > 0 && (
          <button type="button" class="btn sm danger" disabled={busy} onClick={() => void abortRequests()}>
            Abort requests ({totalLive})
          </button>
        )}

        {!maint.enabled && !isMultiGroup && res?.kind === 'manual' && (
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

        {!maint.enabled && !isMultiGroup && res?.kind === 'auto' && (
          <button type="button" class="btn sm danger" disabled={busy} onClick={() => void cancelReservation()}>
            Cancel auto-reserve
          </button>
        )}

        {!maint.enabled && (isMultiGroup ? reserveOpen : !res) && status.users.length > 0 && (
          <Popover
            open={reserveOpen}
            onClose={() => setReserveOpen(false)}
            trigger={
              isMultiGroup ? (
                <button type="button" class="btn sm" disabled={busy} onClick={() => setReserveOpen(false)}>
                  Reserving {groups.find((g) => g.id === targetGroup)?.name ?? targetGroup}
                </button>
              ) : (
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
              )
            }
          >
            <form onSubmit={(e) => void submitReserve(e)}>
              <div class="popover-title">Reserve upstream</div>
              {isMultiGroup && (
                <div class="popover-field">
                  <label htmlFor="res-group">Group</label>
                  <select
                    id="res-group"
                    class="select"
                    value={targetGroup || groups[0]?.id || ''}
                    onChange={(e) => setTargetGroup((e.currentTarget as HTMLSelectElement).value)}
                  >
                    {groups.map((g) => (
                      <option key={g.id} value={g.id}>
                        {g.name}
                      </option>
                    ))}
                  </select>
                </div>
              )}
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
    </>
  )
}
