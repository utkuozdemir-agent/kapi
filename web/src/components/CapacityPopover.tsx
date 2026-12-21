import { useState } from 'preact/hooks'

import { apiRequest, type GroupStatus } from '../api'
import { InfoTip } from './InfoTip'
import { Popover } from './Popover'

interface CapacityPopoverProps {
  group: GroupStatus
  isMultiGroup: boolean
  align?: 'left' | 'right'
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

// Same as maxQueuedRequests in internal/policy/queue.go.
const QUEUE_PLACES = 32

const TIMEOUT_PRESETS = ['15s', '30s', '60s', '2m']

export function formatCapacityTriggerLabel(group: GroupStatus): string {
  const { in_flight: inFlight, counted, max } = group.concurrency
  const queued = group.queued_requests ?? 0

  let base: string
  if (max === 0) {
    base = inFlight > 0 ? `Capacity · ${inFlight} active · Unlimited` : 'Capacity · Unlimited'
  } else if (counted > max) {
    base = `Capacity · ${counted} running · limit ${max}`
  } else {
    base = `Capacity · ${counted}/${max}`
  }

  if (queued > 0) {
    return !group.queue_timeout ? `${base} · ${queued} queued (draining)` : `${base} · ${queued} queued`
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
  const [queueEnabled, setQueueEnabled] = useState(Boolean(group.queue_timeout))
  const [queueTimeout, setQueueTimeout] = useState(group.queue_timeout || '30s')

  const syncDraft = () => {
    const curMax = group.concurrency.max
    setUnlimited(curMax === 0)
    setMaxConc(curMax > 0 ? curMax : 2)
    setQueueEnabled(curMax > 0 && Boolean(group.queue_timeout))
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
    const nextMax = unlimited ? 0 : draftMax
    const payload: {
      max_concurrent_requests: number
      queue_timeout?: string
    } = {
      max_concurrent_requests: nextMax,
    }
    if (!unlimited && queueEnabled) {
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
  const queued = group.queued_requests ?? 0
  const runningText =
    group.concurrency.max > 0
      ? `${group.concurrency.counted} of ${group.concurrency.max} running`
      : `${group.concurrency.in_flight} running, no limit`
  const nowText = `Right now: ${runningText}${queued > 0 ? `, ${queued} waiting` : ''}`
  const draftMax = Math.max(1, Math.round(maxConc) || 1)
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
          <div class="capacity-label-row">
            <div class="popover-title" style={{ marginBottom: 0 }}>{title}</div>
            <InfoTip
              label="About capacity"
              text="How many requests the server works on at the same time. They all share the same hardware, so the more run at once, the slower each one gets."
            />
          </div>
          <div class="capacity-now num">{nowText}</div>
        </div>

        <div class="popover-field">
          <div class="capacity-label-row">
            <span class="capacity-label">Requests at the same time</span>
            <InfoTip
              label="About requests at the same time"
              text="Counts requests from all users together. Embedding requests are not counted. Lowering the limit does not stop requests that are already running."
            />
          </div>
          <div class="capacity-segmented" role="group" aria-label="Requests at the same time">
            <button
              type="button"
              class={`capacity-seg-btn${unlimited ? ' selected' : ''}`}
              aria-pressed={unlimited}
              data-autofocus={unlimited ? '' : undefined}
              onClick={() => {
                setUnlimited(true)
                setQueueEnabled(false)
              }}
            >
              No limit
            </button>
            <button
              type="button"
              class={`capacity-seg-btn${!unlimited ? ' selected' : ''}`}
              aria-pressed={!unlimited}
              data-autofocus={unlimited ? undefined : ''}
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
                value={maxConc}
                onInput={(e) => setMaxConc(Number((e.currentTarget as HTMLInputElement).value))}
              />
              <button
                type="button"
                class="btn sm"
                aria-label="Increase parallel requests"
                onClick={() => setMaxConc((v) => v + 1)}
              >
                +
              </button>
              <span class="capacity-hint">at most, for everyone together</span>
            </div>
          )}
          {unlimited && (
            <div class="capacity-hint">
              Every request starts right away. When many run at once, they all get slower.
            </div>
          )}
        </div>

        <div class="popover-field">
          <div class="capacity-switch-row">
            <div class="capacity-label-row">
              <span class="capacity-label">Queue</span>
              <InfoTip
                label="About the queue"
                text={`When the limit is reached, new requests wait here instead of failing. The queue shares the server between users: the next request to run comes from the user with the fewest running requests, and users take turns when they are equal. Up to ${QUEUE_PLACES} requests can wait.`}
              />
            </div>
            <button
              type="button"
              class="switch-btn"
              role="switch"
              aria-checked={!unlimited && queueEnabled}
              aria-label="Queue"
              disabled={unlimited}
              onClick={() => setQueueEnabled((v) => !v)}
            >
              <span class="switch-track">
                <span class="switch-thumb" />
              </span>
              <span class="switch-state">{!unlimited && queueEnabled ? 'On' : 'Off'}</span>
            </button>
          </div>
          <div class="capacity-hint">
            {unlimited
              ? 'Not needed without a limit, because no request ever has to wait.'
              : queueEnabled
                ? `When ${draftMax} ${draftMax === 1 ? 'is' : 'are'} running, the next requests wait for a free place. A request that waits longer than ${queueTimeout} gets a "server busy" error (503).`
                : `When ${draftMax} ${draftMax === 1 ? 'is' : 'are'} running, the next request gets a "server busy" error (503) right away. Turn this on to let it wait instead.`}
          </div>
          {!unlimited && queueEnabled && (
            <div class="capacity-queue-grid">
              <div>
                <label htmlFor={`cap-qwait-${group.id}`}>Longest wait</label>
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
          )}
        </div>

        <div class="capacity-note">
          <p>
            Auto-Reserve is separate: it decides <em>who</em> may use the server. Capacity decides{' '}
            <em>how many</em> requests run at once.
          </p>
          {group.auto_reserve_hold && (
            <p>Only {group.auto_reserve_hold.user_name} can run while their Auto-Reserve is active.</p>
          )}
          <p>
            {group.capacity_overridden
              ? 'These limits were changed here. They replace the ones in the config file and survive restarts.'
              : 'These limits come from the config file. Changes you apply here replace them and survive restarts.'}
          </p>
        </div>

        <div class="capacity-actions">
          <div>
            {group.capacity_overridden && (
              <button type="button" class="btn sm" disabled={busy} onClick={() => void resetLimits()}>
                Use config file limits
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
