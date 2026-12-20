import { useState } from 'preact/hooks'

import { upstreamTypeLabel } from '../format'
import type { MemberStatus } from '../portalApi'
import { copyTextToClipboard, portalBaseURL } from '../portalBaseUrl'

interface PortalHeaderProps {
  status: MemberStatus
  previewMode?: boolean
  onNavigate: (to: string) => void
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

function compactURL(raw: string): string {
  return raw.replace(/^https?:\/\//i, '').replace(/\/$/, '')
}

export function PortalHeader({ status, previewMode, onNavigate, onNotify }: PortalHeaderProps) {
  const [copied, setCopied] = useState(false)

  const proxyURL = portalBaseURL(previewMode)

  const extraUpstreams = (status.upstreams?.length ?? 0) > 1 ? (status.upstreams?.length ?? 1) - 1 : 0
  const baseLabel = status.upstream.name
    ? `${upstreamTypeLabel(status.upstream.type)} · ${status.upstream.name}`
    : upstreamTypeLabel(status.upstream.type)
  const upstreamLabel = extraUpstreams > 0 ? `${baseLabel} +${extraUpstreams}` : baseLabel

  const upstreamTitle =
    status.upstreams && status.upstreams.length > 1
      ? status.upstreams
          .map((u) => {
            const label = u.name || u.id || 'upstream'
            return u.healthy ? `${label}: ok (${u.model_count ?? 0} models)` : `${label}: down`
          })
          .join('\n')
      : status.upstream.healthy
        ? `${status.upstream.model_count ?? status.models.filter((m) => m.enabled).length} models`
        : 'Upstream unavailable'

  const copyProxyURL = async () => {
    if (!proxyURL) {
      return
    }
    const ok = await copyTextToClipboard(proxyURL)
    if (ok) {
      setCopied(true)
      onNotify('ok', `Copied ${proxyURL}`)
      window.setTimeout(() => setCopied(false), 1500)
    } else {
      onNotify('err', 'Failed to copy proxy URL to clipboard')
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
        {proxyURL && (
          <button
            type="button"
            class={`proxy-chip ${copied ? 'copied' : ''}`}
            onClick={() => void copyProxyURL()}
            title={`Copy proxy URL: ${proxyURL}`}
            aria-label={`Copy proxy URL ${proxyURL}`}
          >
            <span>{compactURL(proxyURL)}</span>
            {copied ? (
              <svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M3.25 8.5L6.5 11.75L12.75 4.75" />
              </svg>
            ) : (
              <svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
                <path d="M10.5 5.5V3.75A1.25 1.25 0 0 0 9.25 2.5h-5.5A1.25 1.25 0 0 0 2.5 3.75v5.5a1.25 1.25 0 0 0 1.25 1.25H5.5" />
              </svg>
            )}
          </button>
        )}
      </div>

      <div class="header-actions">
        <span class="pill" title={status.me.client ? `Client: ${status.me.client}` : undefined}>
          You · {status.me.name}
        </span>
      </div>
    </header>
  )
}
