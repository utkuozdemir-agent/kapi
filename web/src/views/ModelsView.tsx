import { useMemo, useState } from 'preact/hooks'

import { apiRequest, type Model, type Status } from '../api'
import { formatAge, scoreTone, scoreTooltip } from '../format'

interface ModelsViewProps {
  status: Status
  nowMs: number
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

type ModelFilter = 'all' | 'members' | 'admin' | 'offline'

export function ModelsView({ status, nowMs, onRefresh, onNotify }: ModelsViewProps) {
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState<ModelFilter>('all')
  const [busyKey, setBusyKey] = useState<string | null>(null)

  const memberCount = status.models.filter((m) => m.member_enabled).length
  const adminCount = status.models.length - memberCount

  const filteredModels = useMemo(() => {
    const q = search.trim().toLowerCase()
    return status.models.filter((m) => {
      if (filter === 'offline') {
        return false
      }
      if (filter === 'members' && !m.member_enabled) {
        return false
      }
      if (filter === 'admin' && m.member_enabled) {
        return false
      }
      if (!q) {
        return true
      }
      return (
        m.id.toLowerCase().includes(q) ||
        (m.tags ?? []).some((t) => t.toLowerCase().includes(q)) ||
        (m.kind ?? '').toLowerCase().includes(q)
      )
    })
  }, [status.models, search, filter])

  const filteredStale = useMemo(() => {
    if (filter === 'members' || filter === 'admin') {
      return []
    }
    const q = search.trim().toLowerCase()
    return status.stale_models.filter((id) => !q || id.toLowerCase().includes(q))
  }, [status.stale_models, search, filter])

  const toggleModel = async (model: Model) => {
    setBusyKey(model.id)
    try {
      await apiRequest('PATCH', '/models', {
        model: model.id,
        member_enabled: !model.member_enabled,
      })
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  const setAll = async (enabled: boolean) => {
    setBusyKey('all')
    try {
      await apiRequest('PATCH', '/models', {
        all: true,
        member_enabled: enabled,
      })
      onNotify('ok', enabled ? 'All models enabled for members' : 'All models set to admin only')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  const refreshModels = async () => {
    setBusyKey('refresh')
    try {
      const res = await apiRequest<{ models: string[] }>('POST', '/models/refresh')
      onNotify('ok', `Refreshed ${res.models.length} model(s)`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  const pruneModel = async (modelId: string) => {
    setBusyKey(`prune:${modelId}`)
    try {
      await apiRequest('DELETE', `/models?model=${encodeURIComponent(modelId)}`)
      onNotify('info', `Pruned ${modelId}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  return (
    <div>
      <div class="toolbar">
        <div class="toolbar-group">
          <input
            id="models-search"
            name="models-search"
            type="search"
            class="input sm"
            placeholder="Filter models or tags..."
            value={search}
            onInput={(e) => setSearch((e.currentTarget as HTMLInputElement).value)}
          />
          <div class="seg" role="group" aria-label="Model filter">
            <button type="button" aria-pressed={filter === 'all'} onClick={() => setFilter('all')}>
              All ({status.models.length})
            </button>
            <button type="button" aria-pressed={filter === 'members'} onClick={() => setFilter('members')}>
              Members ({memberCount})
            </button>
            <button type="button" aria-pressed={filter === 'admin'} onClick={() => setFilter('admin')}>
              Admin only ({adminCount})
            </button>
            {status.stale_models.length > 0 && (
              <button type="button" aria-pressed={filter === 'offline'} onClick={() => setFilter('offline')}>
                Offline ({status.stale_models.length})
              </button>
            )}
          </div>
        </div>

        <div class="toolbar-group">
          <button
            type="button"
            class="btn sm"
            disabled={busyKey !== null || status.models.length === 0}
            onClick={() => void setAll(true)}
          >
            Members all
          </button>
          <button
            type="button"
            class="btn sm"
            disabled={busyKey !== null || status.models.length === 0}
            onClick={() => void setAll(false)}
          >
            Admin only all
          </button>
          <button
            type="button"
            class="btn sm"
            disabled={busyKey === 'refresh'}
            onClick={() => void refreshModels()}
          >
            Refresh models
          </button>
        </div>
      </div>

      <section class="panel">
        <div class="table-wrap">
          <table class="data">
            <thead>
              <tr>
                <th>Model</th>
                <th>Kind</th>
                <th>Tags</th>
                <th>Scores</th>
                <th>Access</th>
                <th class="right">Last Used</th>
              </tr>
            </thead>
            <tbody>
              {filteredModels.length === 0 && filteredStale.length === 0 ? (
                <tr>
                  <td colSpan={6} class="empty-state">
                    No matching models.
                  </td>
                </tr>
              ) : (
                <>
                  {filteredModels.map((m) => {
                    const tip = m.scores ? scoreTooltip(m.scores) : ''
                    return (
                      <tr key={m.id}>
                        <td>
                          {m.url ? (
                            <a
                              class="mono"
                              href={m.url}
                              target="_blank"
                              rel="noopener noreferrer"
                              title={m.url}
                            >
                              {m.id}
                            </a>
                          ) : (
                            <span class="mono">{m.id}</span>
                          )}
                        </td>
                        <td>
                          <span class="pill">{m.kind ?? 'chat'}</span>
                        </td>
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
                        <td title={tip || undefined}>
                          {m.scores ? (
                            <div class="pill-list">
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
                        <td>
                          <button
                            type="button"
                            class="switch-btn"
                            role="switch"
                            aria-checked={m.member_enabled}
                            aria-label={`Member access for ${m.id}`}
                            disabled={busyKey === m.id || busyKey === 'all'}
                            onClick={() => void toggleModel(m)}
                          >
                            <span class="switch-track">
                              <span class="switch-thumb" />
                            </span>
                            <span>{m.member_enabled ? 'Members' : 'Admin only'}</span>
                          </button>
                        </td>
                        <td class="right muted num">
                          {m.last_used ? formatAge(m.last_used, nowMs) : '-'}
                        </td>
                      </tr>
                    )
                  })}

                  {filteredStale.map((id) => (
                    <tr key={`stale:${id}`} class="row-offline">
                      <td class="mono">{id}</td>
                      <td>
                        <span class="badge warn">OFFLINE</span>
                      </td>
                      <td colSpan={2} class="muted">
                        Stored in state, not returned by upstream
                      </td>
                      <td>
                        <button
                          type="button"
                          class="btn sm danger"
                          disabled={busyKey === `prune:${id}`}
                          onClick={() => void pruneModel(id)}
                        >
                          Prune
                        </button>
                      </td>
                      <td class="right muted">-</td>
                    </tr>
                  ))}
                </>
              )}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  )
}
