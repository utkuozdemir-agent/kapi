import { useState } from 'preact/hooks'

import { apiRequest, type Status } from '../api'
import { upstreamTypeLabel } from '../format'
import { Popover } from './Popover'

interface HeaderProps {
  status: Status
  onNavigate: (to: string) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

export function Header({ status, onNavigate, onRefresh, onNotify }: HeaderProps) {
  const [helpOpen, setHelpOpen] = useState(false)
  const [maintOpen, setMaintOpen] = useState(false)
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)

  const upstreamLabel = status.upstream.name
    ? `${upstreamTypeLabel(status.upstream.type)} · ${status.upstream.name}`
    : upstreamTypeLabel(status.upstream.type)

  const upstreamTitle = status.upstream.error
    ? `Unreachable: ${status.upstream.error}`
    : status.upstream.url
      ? `${status.upstream.url} (${status.upstream.model_count ?? status.models.length} models)`
      : `${status.models.length} models`

  const copyProxyURL = async () => {
    const url = status.ui?.proxy_url
    if (!url) {
      return
    }
    try {
      await navigator.clipboard.writeText(url)
      onNotify('ok', `Copied ${url}`)
    } catch {
      onNotify('err', 'Failed to copy proxy URL to clipboard')
    }
  }

  const enableMaintenance = async (e: Event) => {
    e.preventDefault()
    setBusy(true)
    try {
      const payload = reason.trim() ? { reason: reason.trim() } : {}
      await apiRequest('PUT', '/maintenance', payload)
      setReason('')
      setMaintOpen(false)
      onNotify('info', 'Maintenance mode enabled')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const disableMaintenance = async () => {
    setBusy(true)
    try {
      await apiRequest('DELETE', '/maintenance')
      onNotify('ok', 'Maintenance mode ended')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <header class="header">
      <div class="brand-group">
        <a
          class="brand"
          href="/"
          onClick={(e) => {
            e.preventDefault()
            onNavigate('/')
          }}
        >
          <img src="/static/logo.png" alt="kapi logo" />
          <span>kapi</span>
        </a>
        <span class="upstream-chip" title={upstreamTitle}>
          <span class={`dot ${status.upstream.checked_at ? (status.upstream.healthy ? 'ok' : 'fail') : ''}`} />
          <span>{upstreamLabel}</span>
          {!status.upstream.healthy && status.upstream.checked_at && <span class="fail">down</span>}
        </span>
      </div>

      <div class="header-actions">
        {status.ui?.proxy_url && (
          <button type="button" class="btn sm" onClick={() => void copyProxyURL()} title={status.ui.proxy_url}>
            Copy proxy URL
          </button>
        )}
        {status.ui?.dashboard_url && (
          <a class="btn sm" href={status.ui.dashboard_url} target="_blank" rel="noopener noreferrer">
            Grafana
          </a>
        )}
        <Popover
          open={helpOpen}
          onClose={() => setHelpOpen(false)}
          trigger={
            <button
              type="button"
              class="btn sm icon"
              aria-label="How access works"
              aria-expanded={helpOpen}
              onClick={() => setHelpOpen((v) => !v)}
            >
              ?
            </button>
          }
        >
          <div class="popover-title">How access works</div>
          <ul class="help-list">
            <li>
              <strong>Maintenance:</strong> rejects new inference with HTTP 503 while in-flight requests finish.
            </li>
            <li>
              <strong>Reservation:</strong> gives one user exclusive access to the upstream until canceled or expired.
            </li>
            <li>
              <strong>Auto-Reserve:</strong> claims an ephemeral reservation while an eligible client is active, then
              releases after its cooldown.
            </li>
            <li>
              <strong>Pause:</strong> stops one user from starting inference without affecting others. Manual
              reservation holders remain exempt.
            </li>
            <li>
              <strong>Models:</strong> admin users can access every model. Toggle member access in the Models tab.
            </li>
          </ul>
        </Popover>

        {status.maintenance.enabled ? (
          <button type="button" class="btn sm danger solid" disabled={busy} onClick={() => void disableMaintenance()}>
            End maintenance
          </button>
        ) : (
          <Popover
            open={maintOpen}
            onClose={() => setMaintOpen(false)}
            trigger={
              <button
                type="button"
                class="btn sm danger"
                disabled={busy}
                aria-expanded={maintOpen}
                onClick={() => setMaintOpen((v) => !v)}
              >
                Maintenance
              </button>
            }
          >
            <form onSubmit={(e) => void enableMaintenance(e)}>
              <div class="popover-title">Enable maintenance drain</div>
              <div class="popover-field">
                <label htmlFor="maint-reason">Reason (optional)</label>
                <input
                  id="maint-reason"
                  class="input"
                  type="text"
                  maxLength={120}
                  placeholder="Swapping models"
                  value={reason}
                  onInput={(e) => setReason((e.currentTarget as HTMLInputElement).value)}
                />
              </div>
              <div class="popover-actions">
                <button type="button" class="btn sm" onClick={() => setMaintOpen(false)}>
                  Cancel
                </button>
                <button type="submit" class="btn sm danger solid" disabled={busy}>
                  Enable
                </button>
              </div>
            </form>
          </Popover>
        )}
      </div>
    </header>
  )
}
