import { useEffect, useState } from 'preact/hooks'

import { apiRequest, listActivity, type ActivityEvent, type Status } from '../api'
import { InfoTip } from '../components/InfoTip'
import { OverviewPulse } from '../components/OverviewPulse'
import { ReasonPill } from '../components/ReasonPill'
import { UpstreamRuntimePanel } from '../components/UpstreamRuntimePanel'
import { formatAge, formatElapsedMs, formatElapsedSince, formatTokens } from '../format'

interface OverviewViewProps {
  status: Status
  version: number
  nowMs: number
  onNavigate: (to: string) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

export function OverviewView({ status, version, nowMs, onNavigate, onRefresh, onNotify }: OverviewViewProps) {
  const [recent, setRecent] = useState<ActivityEvent[]>([])
  const [totalRetained, setTotalRetained] = useState(0)
  const [busyId, setBusyId] = useState<number | 'all' | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    listActivity({ limit: 10, sort: 'newest' }, controller.signal)
      .then((page) => {
        setRecent(page.events)
        setTotalRetained(page.total)
      })
      .catch(() => {
        // Keep previous preview on transient poll failure.
      })
    return () => controller.abort()
  }, [version])

  const cancelRequest = async (id: number) => {
    setBusyId(id)
    try {
      await apiRequest('DELETE', `/requests/${id}`)
      onNotify('info', `Canceled request #${id}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyId(null)
    }
  }

  const abortAll = async () => {
    setBusyId('all')
    try {
      const result = await apiRequest<{ aborted: number }>('DELETE', '/requests')
      onNotify('info', `Aborted ${result.aborted} request(s)`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyId(null)
    }
  }

  const resumeUser = async (userId: string, name: string) => {
    try {
      await apiRequest('DELETE', `/users/${encodeURIComponent(userId)}/pause`)
      onNotify('ok', `Resumed ${name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    }
  }

  const pausedUsers = status.users.filter((u) => Boolean(u.pause))
  const showHolds = pausedUsers.length > 0 || status.stale_models.length > 0

  return (
    <div>
      {showHolds && (
        <div class="holds-strip" aria-label="Active holds and notices">
          {pausedUsers.map((u) => (
            <div key={u.id} class="hold-chip">
              <span class="badge warn">PAUSED</span>
              <span>
                <strong>{u.name}</strong>
                {u.pause?.reason ? ` (${u.pause.reason})` : ''}
              </span>
              <button
                type="button"
                class="btn sm"
                onClick={() => void resumeUser(u.id, u.name)}
              >
                Resume
              </button>
            </div>
          ))}
          {status.stale_models.length > 0 && (
            <div class="hold-chip">
              <span class="badge warn">{status.stale_models.length} OFFLINE</span>
              <span class="muted">stale model(s) in stored state</span>
              <button type="button" class="btn sm" onClick={() => onNavigate('/models')}>
                Review
              </button>
            </div>
          )}
        </div>
      )}

      <UpstreamRuntimePanel status={status} />

      <section class="panel" aria-label="Live requests">
        <div class="panel-head">
          <h2 class="panel-title">
            Live Requests
            <span class="tab-count num">{status.requests.length}</span>
            <InfoTip
              text="Inference requests currently running against the upstream. Cancel stops one request, and Abort active stops non-holder requests (or all requests during maintenance)."
              label="About live requests"
            />
          </h2>
          {status.requests.length > 0 && (
            <button
              type="button"
              class="btn sm danger"
              disabled={busyId === 'all'}
              onClick={() => void abortAll()}
            >
              Abort active
            </button>
          )}
        </div>
        {status.requests.length === 0 ? (
          <div class="empty-state">No active inference requests.</div>
        ) : (
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>User</th>
                  <th>Client</th>
                  <th>Model</th>
                  <th>Progress</th>
                  <th class="right">Elapsed</th>
                  <th class="right">Action</th>
                </tr>
              </thead>
              <tbody>
                {status.requests.map((req) => {
                  const firstMs = req.first_token_at ? Date.parse(req.first_token_at) : 0
                  const streamed = req.streamed_tokens ?? 0
                  const isStreaming = firstMs > 0 || streamed > 0
                  return (
                    <tr key={req.id}>
                      <td class="cell-main">{req.user_name}</td>
                      <td class="mono muted">{req.client}</td>
                      <td class="mono">{req.model}</td>
                      <td>
                        <span class="live-stage num">
                          <span
                            class={`live-pulse-dot ${isStreaming ? 'streaming' : 'waiting'}`}
                            aria-hidden="true"
                          />
                          {isStreaming ? (
                            <>
                              <span class="ok">Streaming</span>
                              {streamed > 0 && (
                                <>
                                  <span class="muted">
                                    · {streamed.toLocaleString()} chunks
                                  </span>
                                  <InfoTip
                                    text="SSE output chunks received so far. Depending on the backend and speculative decoding, one chunk is roughly 1 to 4 tokens. Exact token counts are reported when the stream finishes."
                                    label="About streamed chunks"
                                  />
                                </>
                              )}
                            </>
                          ) : (
                            <span class="warn">Waiting for first token</span>
                          )}
                        </span>
                      </td>
                      <td class="right mono num">{formatElapsedSince(req.started_at, nowMs)}</td>
                      <td class="right">
                        <button
                          type="button"
                          class="btn sm danger"
                          disabled={busyId === req.id}
                          onClick={() => void cancelRequest(req.id)}
                        >
                          Cancel
                        </button>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <OverviewPulse mode="admin" onNavigate={onNavigate} />

      <section class="panel" aria-label="Recent activity">
        <div class="panel-head">
          <h2 class="panel-title">
            Recent Activity
            <span class="tab-count num">{totalRetained}</span>
            <InfoTip
              text="Latest requests retained in the activity buffer. Click any row to open its full metadata in Activity."
              label="About recent activity"
            />
          </h2>
          <a
            href="/activity"
            class="btn sm"
            onClick={(e) => {
              e.preventDefault()
              onNavigate('/activity')
            }}
          >
            View all activity
          </a>
        </div>
        {recent.length === 0 ? (
          <div class="empty-state">No requests recorded yet.</div>
        ) : (
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Time</th>
                  <th>User</th>
                  <th>Model</th>
                  <th>Result</th>
                  <th class="right">Duration</th>
                  <th class="right">
                    <span class="th-label" style={{ justifyContent: 'flex-end' }}>
                      Tokens
                      <InfoTip
                        text="Total input tokens (cached plus uncached) and output tokens."
                        label="About token counts"
                      />
                    </span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {recent.map((ev) => {
                  const statusTone = ev.denied ? 'warn' : ev.status >= 400 ? 'fail' : 'ok'
                  const tokText =
                    (ev.input_tokens ?? 0) > 0 || (ev.output_tokens ?? 0) > 0
                      ? `${formatTokens(ev.input_tokens)} / ${formatTokens(ev.output_tokens)}`
                      : '-'
                  return (
                    <tr
                      key={ev.id}
                      class="clickable"
                      onClick={() => onNavigate(`/activity?id=${ev.id}`)}
                    >
                      <td class="muted num">{formatAge(ev.at, nowMs)}</td>
                      <td>
                        <div class="cell-main">{ev.user_name || ev.user}</div>
                        <div class="cell-sub mono">{ev.client}</div>
                      </td>
                      <td class="mono">{ev.model || '-'}</td>
                      <td>
                        <div class="pill-list">
                          <span class={`badge ${statusTone} num`}>{ev.status}</span>
                          {ev.reason && <ReasonPill reason={ev.reason} detail={ev.reason_detail} />}
                        </div>
                      </td>
                      <td class="right mono num">{ev.duration_ms ? formatElapsedMs(ev.duration_ms) : '-'}</td>
                      <td class="right mono num">{tokText}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  )
}
