import { useEffect, useState } from 'preact/hooks'

import { getConfig, type ConfigSummary, type Status } from '../api'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { formatBytes } from '../format'

interface SettingsViewProps {
  status: Status
}

export function SettingsView({ status }: SettingsViewProps) {
  const [cfg, setCfg] = useState<ConfigSummary | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [copiedProxy, setCopiedProxy] = useState(false)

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

  return (
    <div>
      <div class="settings-grid">
        <section class="panel">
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

        <section class="panel">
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
              <dt>ID</dt>
              <dd class="mono">{cfg.upstream.id || '-'}</dd>
              <dt>Name</dt>
              <dd class="mono">{cfg.upstream.name || '-'}</dd>
              <dt>Type</dt>
              <dd class="mono">{cfg.upstream.type || '-'}</dd>
              <dt>URL</dt>
              <dd class="mono">{cfg.upstream.url}</dd>
              <dt>API key</dt>
              <dd>
                <span class={`pill ${cfg.upstream.has_api_key ? 'ok' : ''}`}>
                  {cfg.upstream.has_api_key ? 'configured' : 'none'}
                </span>
              </dd>
              <dt>Stream usage</dt>
              <dd>{cfg.upstream.inject_stream_usage ? 'inject enabled' : 'pass-through'}</dd>
              <dt>Max body</dt>
              <dd class="mono num">{formatBytes(cfg.upstream.max_body_bytes)}</dd>
              <dt>Max concurrency</dt>
              <dd class="mono num">
                {cfg.upstream.max_concurrent_requests > 0
                  ? cfg.upstream.max_concurrent_requests
                  : 'unlimited'}
              </dd>
              <dt>Header timeout</dt>
              <dd class="mono">{cfg.upstream.header_timeout}</dd>
              <dt>Stream write</dt>
              <dd class="mono">{cfg.upstream.stream_write_timeout}</dd>
              {cfg.upstream.strip_model_prefixes && cfg.upstream.strip_model_prefixes.length > 0 && (
                <>
                  <dt>Strip prefixes</dt>
                  <dd class="mono">{cfg.upstream.strip_model_prefixes.join(', ')}</dd>
                </>
              )}
              {cfg.upstream.retry_on_status && cfg.upstream.retry_on_status.length > 0 && (
                <>
                  <dt>Retry statuses</dt>
                  <dd class="mono">{cfg.upstream.retry_on_status.join(', ')}</dd>
                </>
              )}
            </dl>
          </div>
        </section>
      </div>

      {cfg.upstreams && (cfg.upstreams.length > 1 || (cfg.upstreams.length > 0 && !cfg.upstream.url)) && (
        <section class="panel">
          <div class="panel-head">
            <h2 class="panel-title">
              All Upstreams
              <span class="tab-count num">{cfg.upstreams.length}</span>
              <InfoTip
                text="All configured upstreams sharing this instance's reservations, pauses, and concurrency cap."
                label="About configured upstreams"
              />
            </h2>
          </div>
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>ID</th>
                  <th>Name</th>
                  <th>Type</th>
                  <th>URL</th>
                  <th>Default Kind</th>
                  <th>API Key</th>
                </tr>
              </thead>
              <tbody>
                {cfg.upstreams.map((u) => (
                  <tr key={`${u.id ?? ''}-${u.name ?? ''}-${u.url}`}>
                    <td class="mono muted">{u.id || '-'}</td>
                    <td class="mono">{u.name || '-'}</td>
                    <td class="mono muted">{u.type || '-'}</td>
                    <td class="mono">{u.url}</td>
                    <td>{u.default_model_kind ? <KindPill kind={u.default_model_kind} /> : <span class="muted">auto</span>}</td>
                    <td>
                      <span class={`pill ${u.has_api_key ? 'ok' : ''}`}>
                        {u.has_api_key ? 'configured' : 'none'}
                      </span>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}

      <section class="panel">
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

      <section class="panel">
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
                <th>Triggers Auto-Reserve</th>
              </tr>
            </thead>
            <tbody>
              {cfg.clients.map((c) => (
                <tr key={c.id}>
                  <td class="mono">{c.id}</td>
                  <td class="mono">{c.user}</td>
                  <td>
                    <span class={`pill ${c.has_key ? 'ok' : ''}`}>{c.has_key ? 'set' : 'none'}</span>
                  </td>
                  <td class="mono muted">{c.identity || '-'}</td>
                  <td>{c.auto_reserve ? <span class="pill info">yes</span> : <span class="muted">no</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  )
}
