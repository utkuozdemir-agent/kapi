import { useEffect, useRef, useState } from 'preact/hooks'

import { getConfig, type ConfigSummary, type Status } from '../api'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { formatAge, formatBytes, formatGiB, upstreamTypeLabel } from '../format'
import { useHashScroll } from '../router'
import { buildURL } from '../urlState'

interface SettingsViewProps {
  status: Status
  search?: string
  hash?: string
  nowMs?: number
  onNavigate?: (to: string, replace?: boolean) => void
}

function upstreamRowKey(u: { id?: string; name?: string; url: string }, idx: number): string {
  return u.id ?? `${u.name ?? ''}-${u.url}-${idx}`
}

export function SettingsView({ status, search = '', hash = '', nowMs = Date.now(), onNavigate }: SettingsViewProps) {
  const [cfg, setCfg] = useState<ConfigSummary | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [copiedProxy, setCopiedProxy] = useState(false)
  const [expandedUpstreams, setExpandedUpstreams] = useState<Record<string, boolean>>({})
  const manualToggleRef = useRef<string | null>(null)

  const focusedUpstream = new URLSearchParams(search).get('upstream') ?? ''
  useHashScroll(hash, Boolean(cfg))

  useEffect(() => {
    if (!cfg || !focusedUpstream) {
      return
    }
    if (manualToggleRef.current === focusedUpstream) {
      manualToggleRef.current = null
      return
    }
    const list = cfg.upstreams && cfg.upstreams.length > 0 ? cfg.upstreams : [cfg.upstream]
    const matchIdx = list.findIndex(
      (u) => (u.id || u.name || 'default') === focusedUpstream || u.name === focusedUpstream,
    )
    if (matchIdx < 0) {
      return
    }
    const key = upstreamRowKey(list[matchIdx], matchIdx)
    if (list.length > 1) {
      setExpandedUpstreams((prev) => (prev[key] ? prev : { ...prev, [key]: true }))
    }
    const raf = window.requestAnimationFrame(() => {
      const targetId = list.length > 1 ? `upstream-${key}` : 'upstream'
      document.getElementById(targetId)?.scrollIntoView({ behavior: 'smooth', block: 'center' })
    })
    return () => window.cancelAnimationFrame(raf)
  }, [cfg, focusedUpstream])

  const toggleUpstream = (key: string) => {
    const nextExpanded = !expandedUpstreams[key]
    setExpandedUpstreams((prev) => ({ ...prev, [key]: nextExpanded }))
    if (onNavigate) {
      manualToggleRef.current = nextExpanded ? key : null
      onNavigate(buildURL('/settings', { upstream: nextExpanded ? key : undefined }, hash), true)
    }
  }

  const copyProxyURL = async (url: string) => {
    try {
      await navigator.clipboard.writeText(url)
      setCopiedProxy(true)
      window.setTimeout(() => setCopiedProxy(false), 1500)
    } catch {
      setCopiedProxy(false)
    }
  }

  useEffect(() => {
    const controller = new AbortController()
    getConfig(controller.signal)
      .then((data) => {
        setCfg(data)
        setError(null)
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) {
          setError(err instanceof Error ? err.message : String(err))
        }
      })
    return () => controller.abort()
  }, [])

  if (error) {
    return (
      <section class="panel">
        <div class="empty-state fail">Failed to load configuration: {error}</div>
      </section>
    )
  }

  if (!cfg) {
    return (
      <section class="panel">
        <div class="empty-state">Loading effective configuration...</div>
      </section>
    )
  }

  const upstreams = cfg.upstreams && cfg.upstreams.length > 0 ? cfg.upstreams : [cfg.upstream]
  const isMultiUpstream = upstreams.length > 1
  const groups = cfg.groups ?? []
  const isMultiGroup = groups.length > 1
  const groupNames = Object.fromEntries(groups.map((g) => [g.id, g.name]))
  const statusGroupsById = Object.fromEntries((status.groups ?? []).map((g) => [g.id, g]))
  const upstreamNames = Object.fromEntries(
    upstreams.filter((u) => u.id).map((u) => [u.id!, u.name || u.id!]),
  )
  const defaultGroup = groups[0]
  const defaultLiveGroup = defaultGroup ? statusGroupsById[defaultGroup.id] : undefined
  const defaultConfiguredCap = defaultGroup?.max_concurrent_requests ?? upstreams[0].max_concurrent_requests
  const defaultGroupCap = defaultLiveGroup ? defaultLiveGroup.concurrency.max : defaultConfiguredCap
  const defaultGroupOverridden = Boolean(defaultLiveGroup?.capacity_overridden)
  const defaultMaxQueued = defaultLiveGroup ? (defaultLiveGroup.max_queued_requests ?? 0) : (defaultGroup?.max_queued_requests ?? 0)
  const defaultQueueTimeout = defaultLiveGroup ? defaultLiveGroup.queue_timeout : defaultGroup?.queue_timeout
  const formatQueueSummary = (maxQueued?: number, timeout?: string) =>
    maxQueued && maxQueued > 0
      ? `Up to ${maxQueued} waiting, ${timeout || '30s'} max`
      : 'off'
  const liveUpstreamsById = Object.fromEntries(
    (status.upstreams && status.upstreams.length > 0 ? status.upstreams : [status.upstream]).map((lu, idx) => [
      lu.id || (idx === 0 ? 'default' : `upstream-${idx}`),
      lu,
    ]),
  )
  const formatLiveMemory = (rt?: { memory_used_bytes?: number; memory_limit_bytes?: number; error?: string }) => {
    if (!rt || rt.error) {
      return null
    }
    if (rt.memory_used_bytes !== undefined && rt.memory_limit_bytes !== undefined && rt.memory_limit_bytes > 0) {
      const pct = Math.round((rt.memory_used_bytes / rt.memory_limit_bytes) * 100)
      return `${formatGiB(rt.memory_used_bytes)} / ${formatGiB(rt.memory_limit_bytes)} (${pct}%)`
    }
    if (rt.memory_used_bytes !== undefined) {
      return formatGiB(rt.memory_used_bytes)
    }
    return null
  }
  const single = upstreams[0]
  const singleId = single.id || 'default'
  const singleLive = liveUpstreamsById[singleId] ?? status.upstream
  const singleMem = formatLiveMemory(singleLive?.runtime)
  const singleModelsCount = singleLive?.model_count ?? status.models.length

  const instancePanel = (
    <section id="instance" class="panel">
      <div class="panel-head">
        <h2 class="panel-title">
          Instance &amp; Listeners
          <InfoTip
            text="Split listener addresses: proxy for API keys, optional trusted proxy for identity headers, and admin for this console and /metrics."
            label="About listeners"
          />
        </h2>
        <div class="row-actions">
          <a class="btn sm" href="/api/v1/openapi.yaml" target="_blank" rel="noopener noreferrer">
            OpenAPI spec
          </a>
          <a class="btn sm" href="/metrics" target="_blank" rel="noopener noreferrer">
            Metrics
          </a>
        </div>
      </div>
      <div class="panel-body">
        <dl class="dl" style={{ marginBottom: 0 }}>
          <dt>Version</dt>
          <dd class="mono">{status.version}</dd>
          <dt>Proxy listen</dt>
          <dd class="mono">{cfg.proxy_listen}</dd>
          <dt>Trusted proxy</dt>
          <dd class="mono">{cfg.trusted_proxy_listen || 'disabled'}</dd>
          <dt>Trusted header</dt>
          <dd class="mono">{cfg.trusted_header || '-'}</dd>
          <dt>Trusted name header</dt>
          <dd class="mono">{cfg.trusted_name_header || '-'}</dd>
          <dt>Auto-provision</dt>
          <dd>
            <span class={`pill ${cfg.trusted_auto_provision && cfg.trusted_auto_provision !== 'disabled' ? 'info' : ''}`}>
              {cfg.trusted_auto_provision || 'disabled'}
            </span>
          </dd>
          <dt>MCP mode</dt>
          <dd class="mono">{cfg.mcp?.mode || 'disabled'}</dd>
          <dt>Admin listen</dt>
          <dd class="mono">{cfg.admin_listen}</dd>
          <dt>State file</dt>
          <dd class="mono">{cfg.state_file || 'in-memory'}</dd>
          <dt>Event storage</dt>
          <dd class="mono">{cfg.storage?.path || 'in-memory (:memory:)'}</dd>
          <dt>Event retention</dt>
          <dd class="mono">{cfg.storage?.retention || 'none'}</dd>
          {(cfg.ui.proxy_url || status.ui?.proxy_url) && (
            <>
              <dt>Proxy URL</dt>
              <dd class="mono">
                <span style={{ marginRight: '8px' }}>{cfg.ui.proxy_url || status.ui?.proxy_url}</span>
                <button
                  type="button"
                  class="btn sm"
                  onClick={() => void copyProxyURL(cfg.ui.proxy_url || status.ui?.proxy_url || '')}
                >
                  {copiedProxy ? 'Copied' : 'Copy'}
                </button>
              </dd>
            </>
          )}
          {(cfg.ui.dashboard_url || status.ui?.dashboard_url) && (
            <>
              <dt>Dashboard URL</dt>
              <dd class="mono">
                <a
                  href={cfg.ui.dashboard_url || status.ui?.dashboard_url}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  {cfg.ui.dashboard_url || status.ui?.dashboard_url}
                </a>
              </dd>
            </>
          )}
        </dl>
      </div>
    </section>
  )

  const policyPanel = (
    <section id="policy" class="panel">
      <div class="panel-head">
        <h2 class="panel-title">
          Policy Defaults
          <InfoTip
            text="Declarative defaults loaded from config files, environment variables, and flags. Runtime switches are persisted separately in state.yaml."
            label="About policy defaults"
          />
        </h2>
      </div>
      <div class="panel-body">
        <dl class="dl" style={{ marginBottom: 0 }}>
          <dt>Default access</dt>
          <dd class="mono">{cfg.policy.default_member_access}</dd>
          <dt>Auto-Reserve</dt>
          <dd class="mono">{cfg.policy.auto_reserve_cooldown}</dd>
          <dt>Drain retry</dt>
          <dd class="mono">{cfg.policy.drain_retry_timeout}</dd>
          <dt>Member max auto</dt>
          <dd class="mono">{cfg.policy.member_auto_reserve_max_duration}</dd>
          <dt>Member reacquire</dt>
          <dd class="mono">{cfg.policy.member_auto_reserve_reacquire_cooldown}</dd>
          <dt>Member self-reserve max</dt>
          <dd class="mono">
            {cfg.policy.member_reservation_max_duration === '0s'
              ? 'disabled'
              : cfg.policy.member_reservation_max_duration}
          </dd>
          {isMultiUpstream && !isMultiGroup && (
            <>
              <dt>Max concurrency</dt>
              <dd class="mono num">
                {defaultGroupCap > 0 ? defaultGroupCap : 'unlimited'}
                {defaultGroupOverridden && (
                  <>
                    <span class="pill info" style={{ marginLeft: '6px' }}>custom limits active</span>
                    <span class="muted" style={{ marginLeft: '6px', fontSize: '11.5px' }}>
                      (configured: {defaultConfiguredCap > 0 ? defaultConfiguredCap : 'unlimited'})
                    </span>
                  </>
                )}
              </dd>
              <dt>Fair queue</dt>
              <dd class="mono">
                {formatQueueSummary(defaultMaxQueued, defaultQueueTimeout)}
              </dd>
            </>
          )}
          <dt>Max user API keys</dt>
          <dd class="mono num">
            {cfg.policy.max_user_api_keys && cfg.policy.max_user_api_keys > 0
              ? cfg.policy.max_user_api_keys
              : 'disabled'}
          </dd>
          <dt>Activity buffer</dt>
          <dd class="mono num">{cfg.policy.activity_buffer_size} events</dd>
          {cfg.policy.budgets && Object.keys(cfg.policy.budgets).length > 0 && (
            <>
              <dt>Budgets</dt>
              <dd class="mono">
                {Object.entries(cfg.policy.budgets)
                  .sort(([a], [b]) => a.localeCompare(b))
                  .map(([id, b]) => `${id}: ${b.max_active_time} / ${b.window}`)
                  .join(', ')}
              </dd>
            </>
          )}
        </dl>
      </div>
    </section>
  )

  return (
    <div>
      {!isMultiUpstream && !isMultiGroup ? (
        <>
          <div class="settings-grid">
            {instancePanel}
            <section id="upstream" class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  Upstream
                  <InfoTip
                    text="Target OpenAI-compatible inference server and transport limits configured for this instance."
                    label="About upstream settings"
                  />
                </h2>
              </div>
              <div class="panel-body">
                <dl class="dl" style={{ marginBottom: 0 }}>
                  <dt>Health</dt>
                  <dd>
                    {singleLive?.checked_at ? (
                      <span class={`pill ${singleLive.healthy ? 'ok' : 'fail'}`}>
                        {singleLive.healthy ? 'healthy' : 'down'}
                      </span>
                    ) : (
                      <span class="muted">pending</span>
                    )}
                    {singleLive?.checked_at && (
                      <span class="muted num" style={{ marginLeft: '6px' }}>
                        {formatAge(singleLive.checked_at, nowMs)}
                      </span>
                    )}
                    {singleLive?.error && (
                      <div class="fail mono" style={{ marginTop: '2px', fontSize: '11.5px' }}>
                        {singleLive.error}
                      </div>
                    )}
                  </dd>
                  <dt>Models</dt>
                  <dd>
                    {onNavigate ? (
                      <a
                        href={buildURL('/models', { upstream: singleId })}
                        class="link-plain num"
                        onClick={(e) => {
                          e.preventDefault()
                          onNavigate(buildURL('/models', { upstream: singleId }))
                        }}
                      >
                        {singleModelsCount} {singleModelsCount === 1 ? 'model' : 'models'}
                      </a>
                    ) : (
                      <span class="num">{singleModelsCount}</span>
                    )}
                  </dd>
                  {singleMem && (
                    <>
                      <dt>Memory</dt>
                      <dd class="mono num">{singleMem}</dd>
                    </>
                  )}
                  <dt>ID</dt>
                  <dd class="mono">{single.id || '-'}</dd>
                  <dt>Name</dt>
                  <dd class="mono">{single.name || '-'}</dd>
                  <dt>Type</dt>
                  <dd class="mono">{single.type ? upstreamTypeLabel(single.type) : '-'}</dd>
                  <dt>URL</dt>
                  <dd class="mono">{single.url}</dd>
                  {single.default_model_kind && (
                    <>
                      <dt>Fallback model kind</dt>
                      <dd><KindPill kind={single.default_model_kind} /></dd>
                    </>
                  )}
                  <dt>API key</dt>
                  <dd>
                    {single.has_api_key ? (
                      <span class="pill ok">configured</span>
                    ) : (
                      <span class="muted">none</span>
                    )}
                  </dd>
                  <dt>Stream usage</dt>
                  <dd>{single.inject_stream_usage ? 'inject enabled' : 'pass-through'}</dd>
                  <dt>Max body</dt>
                  <dd class="mono num">{formatBytes(single.max_body_bytes)}</dd>
                  <dt>Max concurrency</dt>
                  <dd class="mono num">
                    {defaultGroupCap > 0 ? defaultGroupCap : 'unlimited'}
                    {defaultGroupOverridden && (
                      <>
                        <span class="pill info" style={{ marginLeft: '6px' }}>custom limits active</span>
                        <span class="muted" style={{ marginLeft: '6px', fontSize: '11.5px' }}>
                          (configured: {defaultConfiguredCap > 0 ? defaultConfiguredCap : 'unlimited'})
                        </span>
                      </>
                    )}
                  </dd>
                  <dt>Fair queue</dt>
                  <dd class="mono">
                    {formatQueueSummary(defaultMaxQueued, defaultQueueTimeout)}
                  </dd>
                  <dt>Header timeout</dt>
                  <dd class="mono">{single.header_timeout}</dd>
                  <dt>Stream write</dt>
                  <dd class="mono">{single.stream_write_timeout}</dd>
                  {single.strip_model_prefixes && single.strip_model_prefixes.length > 0 && (
                    <>
                      <dt>Strip prefixes</dt>
                      <dd class="mono">{single.strip_model_prefixes.join(', ')}</dd>
                    </>
                  )}
                  {single.retry_on_status && single.retry_on_status.length > 0 && (
                    <>
                      <dt>Retry statuses</dt>
                      <dd class="mono">{single.retry_on_status.join(', ')}</dd>
                    </>
                  )}
                </dl>
              </div>
            </section>
          </div>
          {policyPanel}
        </>
      ) : (
        <>
          <div class="settings-grid">
            {instancePanel}
            {policyPanel}
          </div>

          {isMultiGroup && (
            <section id="groups" class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  Contention Groups
                  <span class="tab-count num">{groups.length}</span>
                  <InfoTip
                    text="Upstreams in the same contention group share reservations, Auto-Reserve, and concurrency limits."
                    label="About contention groups"
                  />
                </h2>
              </div>
              <div class="table-wrap">
                <table class="data">
                  <thead>
                    <tr>
                      <th>Group</th>
                      <th>Auto-Reserve</th>
                      <th>Max Concurrency</th>
                      <th>Fair Queue</th>
                      <th>Upstreams</th>
                    </tr>
                  </thead>
                  <tbody>
                    {groups.map((g) => {
                      const liveG = statusGroupsById[g.id]
                      const effCap = liveG ? liveG.concurrency.max : g.max_concurrent_requests
                      const effQueued = liveG ? (liveG.max_queued_requests ?? 0) : (g.max_queued_requests ?? 0)
                      const effTimeout = liveG ? liveG.queue_timeout : g.queue_timeout
                      const isOv = Boolean(liveG?.capacity_overridden)
                      return (
                      <tr key={g.id}>
                        <td>
                          <div class="cell-main">{g.name}</div>
                          {g.name !== g.id && <div class="muted mono cell-sub">{g.id}</div>}
                        </td>
                        <td>
                          {g.auto_reserve ? (
                            <span class="pill info">enabled</span>
                          ) : (
                            <span class="muted">disabled</span>
                          )}
                        </td>
                        <td>
                          <span class={effCap > 0 ? 'mono num' : 'muted'}>
                            {effCap > 0 ? effCap : 'unlimited'}
                          </span>
                          {isOv && (
                            <span class="pill info" style={{ marginLeft: '6px' }}>custom</span>
                          )}
                        </td>
                        <td>
                          <span class={effQueued > 0 ? 'mono num' : 'muted'}>
                            {formatQueueSummary(effQueued, effTimeout)}
                          </span>
                        </td>
                        <td>
                          {g.upstreams.length > 0 ? (
                            <div class="pill-list">
                              {g.upstreams.map((uid) =>
                                onNavigate ? (
                                  <a
                                    key={uid}
                                    href={buildURL('/settings', { upstream: uid })}
                                    class="pill mono link-plain"
                                    onClick={(e) => {
                                      e.preventDefault()
                                      onNavigate(buildURL('/settings', { upstream: uid }))
                                    }}
                                  >
                                    {upstreamNames[uid] ?? uid}
                                  </a>
                                ) : (
                                  <span key={uid} class="pill mono">
                                    {upstreamNames[uid] ?? uid}
                                  </span>
                                ),
                              )}
                            </div>
                          ) : (
                            <span class="muted">-</span>
                          )}
                        </td>
                      </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            </section>
          )}

          <section id="upstreams" class="panel">
            <div class="panel-head">
              <h2 class="panel-title">
                Upstreams
                <span class="tab-count num">{upstreams.length}</span>
                <InfoTip
                  text="Configured OpenAI-compatible inference servers. Click a row to view its transport limits and timeouts."
                  label="About configured upstreams"
                />
              </h2>
            </div>
            <div class="table-wrap">
              <table class="data table-fixed" style={{ minWidth: '700px' }}>
                <colgroup>
                  <col style={{ width: '24%' }} />
                  {isMultiGroup && <col style={{ width: '14%' }} />}
                  <col style={{ width: '13%' }} />
                  <col />
                  <col style={{ width: '110px' }} />
                  <col style={{ width: '48px' }} />
                </colgroup>
                <thead>
                  <tr>
                    <th>Upstream</th>
                    {isMultiGroup && <th>Group</th>}
                    <th>Type</th>
                    <th>URL</th>
                    <th>API Key</th>
                    <th class="right" aria-label="Details" />
                  </tr>
                </thead>
                <tbody>
                  {upstreams.map((u, idx) => {
                    const rowKey = upstreamRowKey(u, idx)
                    const live = liveUpstreamsById[u.id ?? '']
                    const liveMem = formatLiveMemory(live?.runtime)
                    const isFocused = Boolean(
                      focusedUpstream &&
                        (rowKey === focusedUpstream || u.name === focusedUpstream || u.id === focusedUpstream),
                    )
                    const expanded = Boolean(expandedUpstreams[rowKey])
                    const displayLabel = u.name || u.id || u.url
                    const colCount = isMultiGroup ? 6 : 5
                    return (
                      <>
                        <tr
                          id={`upstream-${rowKey}`}
                          key={rowKey}
                          class={`clickable${isFocused ? ' row-focused' : ''}`}
                          onClick={(e) => {
                            const target = e.target as HTMLElement | null
                            if (target?.closest('button, a')) {
                              return
                            }
                            toggleUpstream(rowKey)
                          }}
                        >
                          <td>
                            <div class="cell-main">{u.name || u.id || '-'}</div>
                            {u.name && u.id && u.name !== u.id && (
                              <div class="muted mono cell-sub">{u.id}</div>
                            )}
                          </td>
                          {isMultiGroup && (
                            <td>{u.group ? (groupNames[u.group] ?? u.group) : 'default'}</td>
                          )}
                          <td class="muted">{u.type ? upstreamTypeLabel(u.type) : '-'}</td>
                          <td class="mono">{u.url}</td>
                          <td>
                            {u.has_api_key ? (
                              <span class="pill ok">configured</span>
                            ) : (
                              <span class="muted">none</span>
                            )}
                          </td>
                          <td class="right">
                            <button
                              type="button"
                              class={`row-expand-btn ${expanded ? 'open' : ''}`}
                              aria-expanded={expanded}
                              aria-label={`Toggle transport details for ${displayLabel}`}
                              onClick={() => toggleUpstream(rowKey)}
                            >
                              <svg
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
                            </button>
                          </td>
                        </tr>
                        {expanded && (
                          <tr key={`${rowKey}:detail`} class="upstream-detail-row">
                            <td colSpan={colCount}>
                              <div class="upstream-detail-grid">
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Health</span>
                                  <span class="upstream-detail-value">
                                    {live?.checked_at ? (
                                      <span class={`pill ${live.healthy ? 'ok' : 'fail'}`}>
                                        {live.healthy ? 'healthy' : 'down'}
                                      </span>
                                    ) : (
                                      <span class="muted">pending</span>
                                    )}
                                    {live?.checked_at && (
                                      <span class="muted num" style={{ marginLeft: '6px', fontSize: '11.5px' }}>
                                        {formatAge(live.checked_at, nowMs)}
                                      </span>
                                    )}
                                  </span>
                                </div>
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Models</span>
                                  <span class="upstream-detail-value num">
                                    {onNavigate && u.id ? (
                                      <a
                                        href={buildURL('/models', { upstream: u.id })}
                                        class="link-plain"
                                        onClick={(e) => {
                                          e.preventDefault()
                                          onNavigate(buildURL('/models', { upstream: u.id! }))
                                        }}
                                      >
                                        {live?.model_count ?? 0}{' '}
                                        {(live?.model_count ?? 0) === 1 ? 'model' : 'models'}
                                      </a>
                                    ) : (
                                      `${live?.model_count ?? 0}`
                                    )}
                                  </span>
                                </div>
                                {liveMem && (
                                  <div class="upstream-detail-item">
                                    <span class="upstream-detail-label">Memory</span>
                                    <span class="upstream-detail-value mono num">{liveMem}</span>
                                  </div>
                                )}
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Stream usage</span>
                                  <span class="upstream-detail-value">
                                    {u.inject_stream_usage ? 'inject enabled' : 'pass-through'}
                                  </span>
                                </div>
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Max body</span>
                                  <span class="upstream-detail-value mono num">
                                    {formatBytes(u.max_body_bytes)}
                                  </span>
                                </div>
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Header timeout</span>
                                  <span class="upstream-detail-value mono">{u.header_timeout}</span>
                                </div>
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Stream write</span>
                                  <span class="upstream-detail-value mono">{u.stream_write_timeout}</span>
                                </div>
                                {u.default_model_kind && (
                                  <div class="upstream-detail-item">
                                    <span class="upstream-detail-label">Fallback model kind</span>
                                    <span class="upstream-detail-value">
                                      <KindPill kind={u.default_model_kind} />
                                    </span>
                                  </div>
                                )}
                                {u.strip_model_prefixes && u.strip_model_prefixes.length > 0 && (
                                  <div class="upstream-detail-item">
                                    <span class="upstream-detail-label">Strip prefixes</span>
                                    <span class="upstream-detail-value mono">
                                      {u.strip_model_prefixes.join(', ')}
                                    </span>
                                  </div>
                                )}
                                {u.retry_on_status && u.retry_on_status.length > 0 && (
                                  <div class="upstream-detail-item">
                                    <span class="upstream-detail-label">Retry statuses</span>
                                    <span class="upstream-detail-value mono">
                                      {u.retry_on_status.join(', ')}
                                    </span>
                                  </div>
                                )}
                              </div>
                            </td>
                          </tr>
                        )}
                      </>
                    )
                  })}
                </tbody>
              </table>
            </div>
          </section>
        </>
      )}

      <section id="clients" class="panel">
        <div class="panel-head">
          <h2 class="panel-title">
            Configured Clients
            <span class="tab-count num">{cfg.clients.length}</span>
            <InfoTip
              text="Callers mapped to users. API key secrets are never returned by the Control API."
              label="About configured clients"
            />
          </h2>
        </div>
        <div class="table-wrap">
          <table class="data">
            <thead>
              <tr>
                <th>Client ID</th>
                <th>User</th>
                <th>API Key</th>
                <th>Identity</th>
                <th>Model Kinds</th>
                <th>Triggers Auto-Reserve</th>
              </tr>
            </thead>
            <tbody>
              {cfg.clients.map((c) => (
                <tr key={c.id}>
                  <td class="mono">{c.id}</td>
                  <td class="mono">{c.user}</td>
                  <td>
                    {c.has_key ? (
                      <span class="pill ok">set</span>
                    ) : (
                      <span class="muted">none</span>
                    )}
                  </td>
                  <td class="mono muted">{c.identity || '-'}</td>
                  <td>
                    {c.model_kinds && c.model_kinds.length > 0 ? (
                      <span class="pill-list">
                        {c.model_kinds.map((k) => (
                          <KindPill key={k} kind={k} />
                        ))}
                      </span>
                    ) : (
                      <span class="muted">all</span>
                    )}
                  </td>
                  <td>
                    {c.auto_reserve ? (
                      <span class="pill info">yes</span>
                    ) : (
                      <span class="muted">no</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  )
}
