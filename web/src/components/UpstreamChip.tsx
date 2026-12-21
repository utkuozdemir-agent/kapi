import { useState } from 'preact/hooks'

import { upstreamTypeLabel } from '../format'
import { Popover } from './Popover'

export interface UpstreamChipItem {
  id?: string
  name?: string
  type?: string
  group?: string
  url?: string
  healthy: boolean
  checked_at?: string
  error?: string
  model_count?: number
}

interface UpstreamChipProps {
  primary: UpstreamChipItem
  upstreams?: UpstreamChipItem[]
  fallbackModelCount: number
  groupNames?: Record<string, string>
  showGroups?: boolean
  onSelectUpstream?: (upstreamId: string) => void
}

function compactURL(raw: string): string {
  return raw.replace(/^https?:\/\//i, '').replace(/\/$/, '')
}

function formatModelCount(count: number): string {
  return `${count} ${count === 1 ? 'model' : 'models'}`
}

export function UpstreamChip({
  primary,
  upstreams,
  fallbackModelCount,
  groupNames,
  showGroups,
  onSelectUpstream,
}: UpstreamChipProps) {
  const [open, setOpen] = useState(false)

  if (!upstreams || upstreams.length <= 1) {
    const single = upstreams && upstreams.length === 1 ? { ...primary, ...upstreams[0] } : primary
    const singleId = single.id || 'default'
    const typeLabel = upstreamTypeLabel(single.type)
    const label = single.name ? `${typeLabel} · ${single.name}` : typeLabel
    const modelCount = single.model_count ?? fallbackModelCount
    const title = single.error
      ? `Unreachable: ${single.error}`
      : single.checked_at && !single.healthy
        ? 'Upstream unavailable'
        : single.url
          ? `${single.url} (${formatModelCount(modelCount)})`
          : formatModelCount(modelCount)

    if (onSelectUpstream) {
      return (
        <button
          type="button"
          class="upstream-chip interactive"
          title={title}
          onClick={() => onSelectUpstream(singleId)}
        >
          <span class={`dot ${single.checked_at ? (single.healthy ? 'ok' : 'fail') : ''}`} />
          <span>{label}</span>
          {!single.healthy && single.checked_at && <span class="fail">down</span>}
        </button>
      )
    }

    return (
      <span class="upstream-chip" title={title}>
        <span class={`dot ${single.checked_at ? (single.healthy ? 'ok' : 'fail') : ''}`} />
        <span>{label}</span>
        {!single.healthy && single.checked_at && <span class="fail">down</span>}
      </span>
    )
  }

  const total = upstreams.length
  const checkedCount = upstreams.filter((u) => Boolean(u.checked_at)).length
  const healthyCount = upstreams.filter((u) => u.healthy).length

  let dotTone = ''
  if (checkedCount > 0) {
    if (healthyCount === total) {
      dotTone = 'ok'
    } else if (healthyCount > 0) {
      dotTone = 'warn'
    } else {
      dotTone = 'fail'
    }
  }

  const degraded = checkedCount > 0 && healthyCount < total
  const chipLabel = degraded ? `${healthyCount}/${total} upstreams` : `${total} upstreams`
  const chipTone = degraded ? (healthyCount === 0 ? 'fail' : 'warn') : ''
  const summaryLabel = checkedCount > 0 ? `${healthyCount}/${total} healthy` : `${total} configured`

  return (
    <Popover
      open={open}
      onClose={() => setOpen(false)}
      align="left"
      trigger={
        <button
          type="button"
          class={`upstream-chip interactive ${open ? 'open' : ''}`}
          aria-expanded={open}
          aria-haspopup="dialog"
          onClick={() => setOpen((v) => !v)}
        >
          <span class={`dot ${dotTone}`} />
          <span class={`num ${chipTone}`}>{chipLabel}</span>
          <svg
            class="upstream-chip-chevron"
            viewBox="0 0 12 12"
            width="10"
            height="10"
            fill="none"
            stroke="currentColor"
            stroke-width="1.6"
            stroke-linecap="round"
            stroke-linejoin="round"
            aria-hidden="true"
          >
            <path d="M2.5 4.5L6 8l3.5-3.5" />
          </svg>
        </button>
      }
    >
      <div class="upstream-popover-body">
        <div class="upstream-popover-head">
          <span class="popover-title" style={{ margin: 0 }}>Upstreams</span>
          <span class="muted num">{summaryLabel}</span>
        </div>
        <div class="upstream-popover-list">
          {upstreams.map((u, idx) => {
            const name = u.name || u.id || 'upstream'
            const targetId = u.id || u.name || 'default'
            const modelCount = u.model_count ?? 0
            const typeLabel = u.type ? upstreamTypeLabel(u.type) : null
            const groupLabel = showGroups && u.group ? (groupNames?.[u.group] ?? u.group) : null
            const urlLabel = u.url ? compactURL(u.url) : null
            const subParts = [groupLabel, urlLabel].filter(Boolean) as string[]
            const rowDot = u.checked_at ? (u.healthy ? 'ok' : 'fail') : ''

            const inner = (
              <>
                <span class={`upstream-pop-dot ${rowDot}`} />
                <div class="upstream-popover-meta">
                  <div class="upstream-popover-main">
                    <span class="upstream-popover-name">{name}</span>
                    {typeLabel && <span class="upstream-popover-type">{typeLabel}</span>}
                    <span class="upstream-popover-count muted num">{formatModelCount(modelCount)}</span>
                  </div>
                  {subParts.length > 0 && (
                    <div class="upstream-popover-sub muted mono">{subParts.join(' · ')}</div>
                  )}
                  {!u.healthy && u.checked_at && (
                    <div class="upstream-popover-err fail">{u.error || 'Unavailable'}</div>
                  )}
                </div>
                {onSelectUpstream && (
                  <svg
                    class="upstream-pop-chevron"
                    viewBox="0 0 12 12"
                    width="12"
                    height="12"
                    fill="none"
                    stroke="currentColor"
                    stroke-width="1.6"
                    stroke-linecap="round"
                    stroke-linejoin="round"
                    aria-hidden="true"
                  >
                    <path d="M4.5 2.5L8 6l-3.5 3.5" />
                  </svg>
                )}
              </>
            )

            if (onSelectUpstream) {
              return (
                <button
                  key={u.id ?? `${name}-${idx}`}
                  type="button"
                  class="upstream-popover-row interactive"
                  onClick={() => {
                    setOpen(false)
                    onSelectUpstream(targetId)
                  }}
                >
                  {inner}
                </button>
              )
            }

            return (
              <div key={u.id ?? `${name}-${idx}`} class="upstream-popover-row">
                {inner}
              </div>
            )
          })}
        </div>
      </div>
    </Popover>
  )
}
