import { useState } from 'preact/hooks'

import { apiRequest, type Status } from '../api'
import { formatClockWithRemaining, formatTokens } from '../format'
import { CapacityPopover } from './CapacityPopover'
import { InfoTip } from './InfoTip'
import { LiveHoverCard } from './LiveHoverCard'

interface StatusStripProps {
  status: Status
  nowMs: number
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate?: (to: string) => void
}

export function StatusStrip({ status, nowMs, onRefresh, onNotify, onNavigate }: StatusStripProps) {
  const [busy, setBusy] = useState(false)

  const groups = status.groups ?? []
  const queue = status.queue ?? []
  const totalQueued = queue.length
  const isMultiGroup = groups.length > 1
  const hold = status.auto_reserve_hold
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
    const openGroups = groups.filter((g) => !g.auto_reserve_hold).length
    stateClass = openGroups > 0 ? 'state-open' : 'state-auto'
    badgeTone = openGroups > 0 ? 'ok' : 'info'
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
  } else if (hold) {
    stateClass = 'state-auto'
    badgeTone = 'info'
    badgeText = `AUTO-RESERVED · ${hold.user_name}`
    const maxHint = hold.in_use && hold.max_until ? ` Latest by ${formatClockWithRemaining(hold.max_until, nowMs)}.` : ''
    detail = hold.in_use
      ? `In use, releases ${hold.cooldown ?? status.auto_reserve_cooldown ?? ''} after last triggering request.${maxHint}`
      : `Until ${formatClockWithRemaining(hold.until, nowMs)}.`
  }

  const slotLabel = isMultiGroup
    ? totalQueued > 0
      ? `${status.concurrency.in_flight} active · ${totalQueued} queued`
      : `${status.concurrency.in_flight} active`
    : status.concurrency.max > 0
      ? `${status.concurrency.counted}/${status.concurrency.max} slots`
      : `${status.concurrency.in_flight} active`

  const releaseAutoReserve = async (groupId?: string) => {
    setBusy(true)
    try {
      const qs = groupId ? `?group=${encodeURIComponent(groupId)}` : ''
      await apiRequest('DELETE', `/auto-reserve${qs}`)
      onNotify('info', 'Auto-Reserve released')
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
    hold && !maint.enabled
      ? status.requests.filter((r) => r.user !== hold.user).length +
        queue.filter((q) => q.user !== hold.user).length
      : status.requests.length + queue.length
  const totalLive = status.requests.length + queue.length

  const slotTip =
    status.concurrency.max > 0
      ? 'In-flight inference requests against the configured upstream concurrency cap. Embeddings requests are exempt.'
      : 'Total inference requests currently in flight against the upstream.'

  const stateTip = maint.enabled
    ? 'Maintenance rejects new inference with HTTP 503 while active requests finish.'
    : hold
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
            const gHold = g.auto_reserve_hold
            let gTone = 'ok'
            let gBadge = 'OPEN'
            if (maint.enabled) {
              gTone = 'fail'
              gBadge = 'MAINTENANCE'
            } else if (gHold) {
              gTone = 'info'
              gBadge = `AUTO · ${gHold.user_name}`
            }
            const hasAbortable =
              status.requests.some((r) => r.group === g.id && (!gHold || r.user !== gHold.user)) ||
              queue.some((q) => q.group === g.id && (!gHold || q.user !== gHold.user))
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
                  {gHold?.in_use && (
                    <span>
                      in use{gHold.max_until ? `, latest by ${formatClockWithRemaining(gHold.max_until, nowMs)}` : ''}
                    </span>
                  )}
                  {gHold?.until && <span>until {formatClockWithRemaining(gHold.until, nowMs)}</span>}
                </div>
                {!maint.enabled && (
                  <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', marginTop: '0.15rem' }}>
                    {gHold && (
                      <button
                        type="button"
                        class="btn sm danger"
                        disabled={busy}
                        onClick={() => void releaseAutoReserve(g.id)}
                      >
                        Release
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

        {!maint.enabled && !isMultiGroup && hold && (
          <>
            {nonHolderActive > 0 && (
              <button type="button" class="btn sm danger" disabled={busy} onClick={() => void abortRequests()}>
                Abort others ({nonHolderActive})
              </button>
            )}
            <button type="button" class="btn sm danger" disabled={busy} onClick={() => void releaseAutoReserve()}>
              Release Auto-Reserve
            </button>
          </>
        )}
      </div>
    </section>
    </>
  )
}
