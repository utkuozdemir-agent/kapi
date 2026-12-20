import { useMemo, useState } from 'preact/hooks'

import {
  formatElapsedMs,
  formatTokens,
  scoreTone,
  scoreTooltip,
  upstreamDisplayName,
} from '../format'
import type { MemberStatus } from '../portalApi'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { ModelRuntimeBadge } from '../components/ModelRuntimeBadge'
import { OverviewPulse } from '../components/OverviewPulse'
import { exhaustedBudgetSummary, UsageLimitsCard } from '../components/UsageLimitsCard'

interface PortalOverviewViewProps {
  status: MemberStatus
  nowMs: number
  previewMode?: boolean
  onNavigate: (to: string) => void
}

function accessLabel(
  access: MemberStatus['me']['access'],
  hasExhaustedBudget: boolean,
): { label: string; tone: string } {
  switch (access) {
    case 'waiting':
      return { label: 'Waiting', tone: 'warn' }
    case 'paused':
      return { label: 'Paused', tone: 'fail' }
    case 'holding_reservation':
      return hasExhaustedBudget
        ? { label: 'Budget exhausted', tone: 'warn' }
        : { label: 'Holding reservation', tone: 'purple' }
    case 'holding_auto_reserve':
      return hasExhaustedBudget
        ? { label: 'Budget exhausted', tone: 'warn' }
        : { label: 'Holding auto-reserve', tone: 'info' }
    default:
      return hasExhaustedBudget
        ? { label: 'Budget exhausted', tone: 'warn' }
        : { label: 'Available', tone: 'ok' }
  }
}

export function PortalOverviewView({
  status,
  nowMs,
  previewMode,
  onNavigate,
}: PortalOverviewViewProps) {
  const [search, setSearch] = useState('')
  const showUpstreamCol = (status.upstreams?.length ?? 0) > 1
  const badge = accessLabel(status.me.access, Boolean(exhaustedBudgetSummary(status.me.budgets)))
  const enabledModels = useMemo(() => status.models.filter((m) => m.enabled), [status.models])
  const disabledCount = status.models.length - enabledModels.length
  const adminOnlyCount = useMemo(
    () => status.models.filter((m) => m.enabled && m.admin_only).length,
    [status.models],
  )

  const filteredModels = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) {
      return status.models
    }
    return status.models.filter((m) => {
      if (m.id.toLowerCase().includes(q)) return true
      if (m.kind?.toLowerCase().includes(q)) return true
      if (!m.enabled && ('disabled'.includes(q) || 'admin'.includes(q))) return true
      if (m.admin_only && 'admin'.includes(q)) return true
      return Boolean(m.tags?.some((t) => t.toLowerCase().includes(q)))
    })
  }, [status.models, search])

  return (
    <div>
      <div class="kpi-grid cols-4">
        <div class="kpi-card">
          <div class="kpi-label">
            My Access
            <InfoTip
              text="Your current access state based on reservations, maintenance mode, and account pauses."
              label="About my access"
            />
          </div>
          <div class="kpi-value">
            <span class={`badge ${badge.tone}`}>{badge.label}</span>
          </div>
          <div class="kpi-sub">
            {(() => {
              if (!status.me.auto_reserve.enabled) {
                return 'Auto-Reserve off'
              }
              const cd = status.me.auto_reserve.cooldown ?? status.auto_reserve_cooldown ?? '-'
              if (status.me.client) {
                const meClient = status.me.clients.find((c) => c.id === status.me.client)
                return meClient?.auto_reserve
                  ? `Auto-Reserve on (${cd}), this client triggers`
                  : `Auto-Reserve on (${cd}), this client does not trigger`
              }
              const names = status.me.clients
                .filter((c) => c.auto_reserve)
                .map((c) => c.id)
                .join(', ')
              return names ? `Auto-Reserve on (${cd}), via ${names}` : `Auto-Reserve on (${cd})`
            })()}
          </div>
        </div>

        <div class="kpi-card">
          <div class="kpi-label">
            Session Requests
            <InfoTip
              text="Requests you have sent since kapi started. Switch to Usage & Team for retained multi-day totals."
              label="About session requests"
            />
          </div>
          <div class="kpi-value num">{status.me.session_requests}</div>
          <div class="kpi-sub num">{formatTokens(status.me.session_tokens)} tokens</div>
        </div>

        <div class="kpi-card">
          <div class="kpi-label">
            Available Models
            <InfoTip
              text="Models currently enabled for your account across all connected upstreams."
              label="About available models"
            />
          </div>
          <div class="kpi-value num">{enabledModels.length}</div>
          <div class="kpi-sub">
            {(() => {
              const parts: string[] = []
              const allKnown =
                enabledModels.length > 0 && enabledModels.every((m) => Boolean(m.runtime))
              if (allKnown) {
                const loadedCount = enabledModels.filter((m) => m.runtime?.state === 'loaded').length
                parts.push(`${loadedCount} loaded`)
              }
              if (disabledCount > 0) {
                parts.push(`${disabledCount} disabled`)
              } else if (adminOnlyCount > 0) {
                parts.push(`${adminOnlyCount} admin only`)
              }
              return parts.length > 0 ? `${parts.join(' · ')} · ` : ''
            })()}
            <a
              href="/usage"
              onClick={(e) => {
                e.preventDefault()
                onNavigate('/usage')
              }}
            >
              View Usage &amp; Team
            </a>
          </div>
        </div>

        <div class="kpi-card">
          <div class="kpi-label">
            Active Now
            <InfoTip
              text="Users currently running inference on the shared hardware."
              label="About active users"
            />
          </div>
          <div class="kpi-value num">{status.active_users.length}</div>
          <div class="kpi-sub">
            {status.active_users.length > 0 ? status.active_users.join(', ') : 'Server idle'}
          </div>
        </div>
      </div>

      <UsageLimitsCard budgets={status.me.budgets} nowMs={nowMs} />

      <OverviewPulse
        mode={previewMode ? 'preview' : 'portal'}
        previewUserId={previewMode ? status.me.id : undefined}
        compact
        onNavigate={onNavigate}
      />

      <section class="panel">
        <div class="panel-head">
          <h2 class="panel-title">
            My Active Requests
            <span class="tab-count num">{status.requests.length}</span>
          </h2>
          <button type="button" class="btn sm" onClick={() => onNavigate('/activity')}>
            My Activity
          </button>
        </div>
        {status.requests.length === 0 ? (
          <div class="empty-state">No requests from your account are currently running.</div>
        ) : (
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Model</th>
                  <th>Client</th>
                  <th class="right">Elapsed</th>
                </tr>
              </thead>
              <tbody>
                {status.requests.map((req) => {
                  const elapsed = Math.max(0, nowMs - Date.parse(req.started_at))
                  return (
                    <tr key={req.id}>
                      <td class="mono">{req.model}</td>
                      <td class="mono muted">{req.client}</td>
                      <td class="right mono num">{formatElapsedMs(elapsed)}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section class="panel">
        <div class="panel-head">
          <h2 class="panel-title">
            Available Models
            <span class="tab-count num">{filteredModels.length}</span>
          </h2>
          <div class="toolbar-group">
            <input
              id="portal-model-search"
              name="model_search"
              type="search"
              class="input sm"
              aria-label="Filter models or tags"
              placeholder="Filter models or tags..."
              value={search}
              onInput={(e) => setSearch((e.currentTarget as HTMLInputElement).value)}
            />
            <button type="button" class="btn sm" onClick={() => onNavigate('/connect')}>
              Connect a client
            </button>
          </div>
        </div>
        {filteredModels.length === 0 ? (
          <div class="empty-state">No models match your filter.</div>
        ) : (
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Model</th>
                  <th>Kind</th>
                  {showUpstreamCol && <th>Upstream</th>}
                  <th>Tags</th>
                  <th class="right">Scores</th>
                </tr>
              </thead>
              <tbody>
                {filteredModels.map((m) => (
                  <tr key={m.id} class={m.enabled ? undefined : 'row-disabled'}>
                    <td>
                      <div class="model-cell">
                        {m.url ? (
                          <a
                            href={m.url}
                            target="_blank"
                            rel="noopener noreferrer"
                            class={m.enabled ? 'mono' : 'mono muted'}
                          >
                            {m.id}
                          </a>
                        ) : (
                          <span class={m.enabled ? 'mono' : 'mono muted'}>{m.id}</span>
                        )}
                        {!m.enabled && (
                          <>
                            <span class="pill">Disabled by admin</span>
                            <InfoTip
                              text="This model is turned off for your account by the administrator."
                              label="Model disabled by admin"
                            />
                          </>
                        )}
                        {m.enabled && m.admin_only && (
                          <>
                            <span class="pill purple">Admin only</span>
                            <InfoTip
                              text="Turned off for members. Available to your account because you are an admin."
                              label="Admin only model"
                            />
                          </>
                        )}
                        <ModelRuntimeBadge runtime={m.runtime} />
                      </div>
                    </td>
                    <td>
                      <KindPill kind={m.kind} />
                    </td>
                    {showUpstreamCol && (
                      <td class="mono muted" title={m.upstream || undefined}>
                        {upstreamDisplayName(m.upstream, status.upstreams)}
                      </td>
                    )}
                    <td>
                      {m.tags && m.tags.length > 0 ? (
                        <div class="pill-list">
                          {m.tags.map((tag) => (
                            <span key={tag} class="pill">
                              {tag}
                            </span>
                          ))}
                        </div>
                      ) : (
                        <span class="muted">-</span>
                      )}
                    </td>
                    <td class="right" title={m.scores ? scoreTooltip(m.scores) : undefined}>
                      {m.scores ? (
                        <div class="pill-list right scores">
                          {m.scores.overall !== undefined && (
                            <span class={`pill ${scoreTone(m.scores.overall)} num`}>
                              {m.scores.overall}
                            </span>
                          )}
                          {m.scores.coding !== undefined && (
                            <span class={`pill ${scoreTone(m.scores.coding)} num`}>
                              C {m.scores.coding}
                            </span>
                          )}
                          {m.scores.general !== undefined && (
                            <span class={`pill ${scoreTone(m.scores.general)} num`}>
                              G {m.scores.general}
                            </span>
                          )}
                        </div>
                      ) : (
                        <span class="muted">-</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  )
}
