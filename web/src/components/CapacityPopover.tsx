import { useState } from 'preact/hooks'

import { apiRequest, type GroupStatus } from '../api'
import { Popover } from './Popover'

interface CapacityPopoverProps {
  group: GroupStatus
  isMultiGroup: boolean
  align?: 'left' | 'right'
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

const TIMEOUT_PRESETS = ['15s', '30s', '60s', '2m']

export function formatCapacityTriggerLabel(group: GroupStatus): string {
  const { in_flight: inFlight, counted, max } = group.concurrency
  const queued = group.queued_requests ?? 0
  const maxQueued = group.max_queued_requests ?? 0

  let base: string
  if (max === 0) {
    base = inFlight > 0 ? `Capacity · ${inFlight} active · Unlimited` : 'Capacity · Unlimited'
  } else if (counted > max) {
    base = `Capacity · ${counted} running · limit ${max}`
  } else {
    base = `Capacity · ${counted}/${max}`
  }

  if (queued > 0) {
    return maxQueued === 0 ? `${base} · ${queued} queued (draining)` : `${base} · ${queued} queued`
  }

  return base
}

export function CapacityPopover({
  group,
  isMultiGroup,
  align = 'right',
  onRefresh,
  onNotify,
}: CapacityPopoverProps) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [unlimited, setUnlimited] = useState(group.concurrency.max === 0)
  const [maxConc, setMaxConc] = useState(group.concurrency.max > 0 ? group.concurrency.max : 2)
  const [queueEnabled, setQueueEnabled] = useState((group.max_queued_requests ?? 0) > 0)
  const [maxQueued, setMaxQueued] = useState((group.max_queued_requests ?? 0) > 0 ? group.max_queued_requests! : 4)
  const [queueTimeout, setQueueTimeout] = useState(group.queue_timeout || '30s')

  const syncDraft = () => {
    const curMax = group.concurrency.max
    const curQueued = group.max_queued_requests ?? 0
    setUnlimited(curMax === 0)
    setMaxConc(curMax > 0 ? curMax : 2)
    setQueueEnabled(curMax > 0 && curQueued > 0)
    setMaxQueued(curQueued > 0 ? curQueued : 4)
    setQueueTimeout(group.queue_timeout || '30s')
  }

  const toggleOpen = () => {
    if (!open) {
      syncDraft()
    }
    setOpen((v) => !v)
  }

  const timeoutOptions = TIMEOUT_PRESETS.includes(queueTimeout)
    ? TIMEOUT_PRESETS
    : [...TIMEOUT_PRESETS, queueTimeout]

  const applyLimits = async (e: Event) => {
    e.preventDefault()
    const nextMax = unlimited ? 0 : Math.max(1, Math.min(256, Math.round(maxConc) || 1))
    const nextQueue = !unlimited && queueEnabled ? Math.max(1, Math.min(100, Math.round(maxQueued) || 1)) : 0
    const payload: {
      max_concurrent_requests: number
      max_queued_requests: number
      queue_timeout?: string
    } = {
      max_concurrent_requests: nextMax,
      max_queued_requests: nextQueue,
    }
    if (nextQueue > 0) {
      payload.queue_timeout = queueTimeout || '30s'
    }

    setBusy(true)
    try {
      await apiRequest('PUT', `/groups/${encodeURIComponent(group.id)}/capacity`, payload)
      setOpen(false)
      onNotify('ok', isMultiGroup ? `Updated capacity for ${group.name}` : 'Capacity limits updated')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const resetLimits = async () => {
    setBusy(true)
    try {
      await apiRequest('DELETE', `/groups/${encodeURIComponent(group.id)}/capacity`)
      setOpen(false)
      onNotify('info', isMultiGroup ? `Restored configured limits for ${group.name}` : 'Restored configured limits')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const label = formatCapacityTriggerLabel(group)
  const hasActive = group.concurrency.in_flight > 0
  const hasQueued = (group.queued_requests ?? 0) > 0
  const title = isMultiGroup ? `Capacity · ${group.name}` : 'Capacity'

  return (
    <Popover
      open={open}
      onClose={() => setOpen(false)}
      align={align}
      ariaLabel={title}
      trigger={
        <button
          type="button"
          class={`capacity-trigger num${hasActive ? ' active' : ''}${hasQueued ? ' queued' : ''}`}
          aria-expanded={open}
          aria-haspopup="dialog"
          onClick={toggleOpen}
        >
          {hasActive && <span class="live-pulse-dot" aria-hidden="true" />}
          <span>{label}</span>
          <span class="capacity-chevron" aria-hidden="true">⌄</span>
        </button>
      }
    >
      <form class="capacity-popover" onSubmit={(e) => void applyLimits(e)}>
        <div class="capacity-head">
          <div class="popover-title" style={{ marginBottom: 0 }}>{title}</div>
          <div class="capacity-provenance">
            {group.capacity_overridden ? 'Custom limits, survives restarts' : 'Configured limits'}
          </div>
        </div>

        <div class="popover-field">
          <label>Parallel requests</label>
          <div class="capacity-segmented" role="group" aria-label="Parallel requests mode">
            <button
              type="button"
              class={`capacity-seg-btn${unlimited ? ' selected' : ''}`}
              aria-pressed={unlimited}
              onClick={() => {
                setUnlimited(true)
                setQueueEnabled(false)
              }}
            >
              Unlimited
            </button>
            <button
              type="button"
              class={`capacity-seg-btn${!unlimited ? ' selected' : ''}`}
              aria-pressed={!unlimited}
              onClick={() => setUnlimited(false)}
            >
              Limit
            </button>
          </div>
          {!unlimited && (
            <div class="capacity-stepper">
              <button
                type="button"
                class="btn sm"
                aria-label="Decrease parallel requests"
                onClick={() => setMaxConc((v) => Math.max(1, v - 1))}
              >
                -
              </button>
              <input
                aria-label="Maximum parallel requests"
                class="input num capacity-num-input"
                type="number"
                min={1}
                max={256}
                value={maxConc}
                onInput={(e) => setMaxConc(Number((e.currentTarget as HTMLInputElement).value))}
              />
              <button
                type="button"
                class="btn sm"
                aria-label="Increase parallel requests"
                onClick={() => setMaxConc((v) => Math.min(256, v + 1))}
              >
                +
              </button>
            </div>
          )}
        </div>

        <div class="popover-field">
          <div class="capacity-switch-row">
            <label htmlFor={`cap-queue-${group.id}`} style={{ margin: 0 }}>Fair queue</label>
            <input
              id={`cap-queue-${group.id}`}
              class="capacity-switch"
              type="checkbox"
              checked={!unlimited && queueEnabled}
              disabled={unlimited}
              onChange={(e) => setQueueEnabled((e.currentTarget as HTMLInputElement).checked)}
            />
          </div>
          {unlimited ? (
            <div class="capacity-hint">Set a parallel limit to enable queueing.</div>
          ) : queueEnabled ? (
            <div class="capacity-queue-grid">
              <div>
                <label htmlFor={`cap-qsize-${group.id}`}>Queue size</label>
                <input
                  id={`cap-qsize-${group.id}`}
                  class="input num"
                  type="number"
                  min={1}
                  max={100}
                  value={maxQueued}
                  onInput={(e) => setMaxQueued(Number((e.currentTarget as HTMLInputElement).value))}
                />
              </div>
              <div>
                <label htmlFor={`cap-qwait-${group.id}`}>Maximum wait</label>
                <select
                  id={`cap-qwait-${group.id}`}
                  class="select"
                  value={queueTimeout}
                  onChange={(e) => setQueueTimeout((e.currentTarget as HTMLSelectElement).value)}
                >
                  {timeoutOptions.map((opt) => (
                    <option key={opt} value={opt}>
                      {opt}
                    </option>
                  ))}
                </select>
              </div>
            </div>
          ) : null}
        </div>

        <div class="capacity-note">
          <p>Reservations decide who runs. Capacity decides how many run at once.</p>
          {!unlimited && queueEnabled && <p>Users with fewer running requests go first.</p>}
          {group.reservation && (
            <p>Only {group.reservation.user_name} can run while this reservation is active.</p>
          )}
        </div>

        <div class="capacity-actions">
          <div>
            {group.capacity_overridden && (
              <button type="button" class="btn sm" disabled={busy} onClick={() => void resetLimits()}>
                Use configured limits
              </button>
            )}
          </div>
          <div class="capacity-actions-right">
            <button type="button" class="btn sm" disabled={busy} onClick={() => setOpen(false)}>
              Cancel
            </button>
            <button type="submit" class="btn sm primary" disabled={busy}>
              Apply
            </button>
          </div>
        </div>
      </form>
    </Popover>
  )
}
