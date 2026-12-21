import { useEffect, useRef, useState } from 'preact/hooks'

import { formatClockWithRemaining, formatTokens } from '../format'
import type { MemberStatus } from '../portalApi'
import { InfoTip } from './InfoTip'
import { exhaustedBudgetSummary } from './UsageLimitsCard'

interface PortalStatusStripProps {
  status: MemberStatus
  nowMs: number
  readOnly?: boolean
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

export function PortalStatusStrip({ status, nowMs, readOnly = false, onNotify }: PortalStatusStripProps) {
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

  const hold = status.auto_reserve_hold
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
  } else if (hold && !hold.is_mine) {
    stateClass = 'state-auto'
    badgeTone = 'info'
    badgeText = hold.user_name ? `AUTO-RESERVED · ${hold.user_name}` : 'AUTO-RESERVED'
    if (hold.in_use) {
      const subject = hold.user_name ? 'In use' : 'In use by another user'
      const cap = hold.max_until ? ` Latest by ${formatClockWithRemaining(hold.max_until, nowMs)}.` : ''
      detail = `${subject}, releases ${hold.cooldown ?? status.auto_reserve_cooldown ?? ''} after last triggering request.${cap}`
    } else if (hold.until) {
      detail = `Until ${formatClockWithRemaining(hold.until, nowMs)}.`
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
  } else if (hold) {
    stateClass = 'state-auto'
    badgeTone = 'info'
    badgeText = 'AUTO-RESERVED · YOU'
    if (hold.in_use) {
      const cap = hold.max_until ? ` Latest by ${formatClockWithRemaining(hold.max_until, nowMs)}.` : ''
      detail = `In use, releases ${hold.cooldown ?? status.auto_reserve_cooldown ?? ''} after last triggering request.${cap}`
    } else if (hold.until) {
      detail = `Until ${formatClockWithRemaining(hold.until, nowMs)}.`
    } else {
      detail = 'Releasing soon.'
    }
  }

  const groups = status.groups ?? []
  const totalQueued = groups.reduce((acc, g) => acc + (g.queued_requests ?? 0), 0)
  const slotLabelBase =
    status.concurrency.max > 0
      ? `${status.concurrency.counted}/${status.concurrency.max} slots`
      : `${status.concurrency.in_flight} active`
  const slotLabel = totalQueued > 0 ? `${slotLabelBase} · ${totalQueued} queued` : slotLabelBase

  const slotTip =
    status.concurrency.max > 0
      ? 'In-flight inference requests against the configured upstream concurrency cap. Embeddings requests are exempt.'
      : 'Total inference requests currently in flight against the upstream.'

  const isMultiGroup = groups.length > 1

  return (
    <>
    {isMultiGroup && (
      <section class="panel" aria-label="Resource groups" style={{ marginBottom: '0.75rem' }}>
        <div class="panel-header">
          <span class="panel-title">Groups</span>
          <span class="muted">{groups.length} groups</span>
        </div>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: '0.6rem', padding: '0.75rem' }}>
          {groups.map((g) => {
            const gHold = g.auto_reserve_hold
            let gTone = 'ok'
            let gBadge = 'OPEN'
            if (!g.available) {
              gTone = g.access === 'paused' ? 'fail' : 'warn'
              gBadge =
                g.status === 'maintenance'
                  ? 'MAINTENANCE'
                  : g.access === 'paused'
                    ? 'PAUSED'
                    : g.status === 'budget_exhausted'
                      ? 'BUDGET LIMIT'
                      : 'AUTO-RESERVED'
            } else if (gHold?.is_mine) {
              gTone = 'info'
              gBadge = 'AUTO · YOU'
            }
            const gSlotsBase =
              g.concurrency.max > 0
                ? `${g.concurrency.counted}/${g.concurrency.max} slots`
                : `${g.concurrency.in_flight} active`
            const gSlots =
              (g.queued_requests ?? 0) > 0 ? `${gSlotsBase} · ${g.queued_requests} queued` : gSlotsBase
            return (
              <div
                key={g.id}
                style={{
                  border: '1px solid var(--border)',
                  borderRadius: '6px',
                  padding: '0.55rem 0.7rem',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: '0.35rem',
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.4rem' }}>
                  <strong style={{ fontSize: '0.88rem' }}>{g.name}</strong>
                  <span class={`badge ${gTone}`}>{gBadge}</span>
                </div>
                <div class="muted num" style={{ fontSize: '0.78rem' }}>
                  {gSlots}
                  {g.holder && !gHold?.is_mine ? ` · ${g.holder}` : ''}
                </div>
                {g.reason && <div class="muted" style={{ fontSize: '0.76rem' }}>{g.reason}</div>}
              </div>
            )
          })}
        </div>
      </section>
    )}
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        <span class={`badge ${badgeTone}`}>{badgeText}</span>
        <InfoTip
          text="Current shared server availability. Auto-Reserve gives one user exclusive access while they are active and for a short cooldown after."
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
      </div>
    </section>
    </>
  )
}
