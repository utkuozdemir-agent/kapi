import { useEffect, useMemo, useState } from 'preact/hooks'

import {
  apiRequest,
  listActivity,
  type ActivityEvent,
  type ModelAccess,
  type Status,
  type User,
} from '../api'
import { Drawer } from '../components/Drawer'
import { InfoTip } from '../components/InfoTip'
import { Popover } from '../components/Popover'
import { denialReasonLabel, formatAge, formatClockWithRemaining, formatElapsedMs, formatTokens } from '../format'

interface UsersViewProps {
  status: Status
  nowMs: number
  onNavigate: (to: string) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

const DURATION_OPTIONS = [
  { value: '30m', label: '30m' },
  { value: '1h', label: '1h' },
  { value: '2h', label: '2h' },
  { value: '4h', label: '4h' },
  { value: '8h', label: '8h' },
  { value: '', label: 'Indefinite' },
]

const COOLDOWN_PRESETS = ['5m', '10m', '15m', '20m', '30m', '1h']

function userBadgeInfo(user: User, maintenance: boolean): { tone: string; label: string } {
  if (maintenance) {
    return { tone: 'fail', label: 'MAINTENANCE' }
  }
  switch (user.access) {
    case 'holding_reservation':
      return { tone: 'purple', label: 'RESERVED' }
    case 'holding_auto_reserve':
      return { tone: 'info', label: 'AUTO-RESERVED' }
    case 'waiting':
      return { tone: 'muted', label: 'WAITING' }
    case 'paused':
      return { tone: user.indefinite ? 'fail' : 'warn', label: 'PAUSED' }
    default:
      return { tone: 'ok', label: 'ALLOWED' }
  }
}

export function UsersView({ status, nowMs, onNavigate, onRefresh, onNotify }: UsersViewProps) {
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState<'all' | 'paused' | 'auto'>('all')
  const [openMenu, setOpenMenu] = useState<{ userId: string; kind: 'reserve' | 'pause' } | null>(null)
  const [duration, setDuration] = useState('2h')
  const [reason, setReason] = useState('')
  const [busyUser, setBusyUser] = useState<string | null>(null)
  const [selectedUserId, setSelectedUserId] = useState<string | null>(null)
  const [userEvents, setUserEvents] = useState<ActivityEvent[]>([])

  const defaultCooldown = status.auto_reserve_cooldown || '10m'

  const filteredUsers = useMemo(() => {
    const q = search.trim().toLowerCase()
    return status.users.filter((u) => {
      if (filter === 'paused' && !u.pause) {
        return false
      }
      if (filter === 'auto' && !u.auto_reserve.enabled) {
        return false
      }
      if (!q) {
        return true
      }
      return (
        u.name.toLowerCase().includes(q) ||
        u.id.toLowerCase().includes(q) ||
        u.clients.some((c) => c.id.toLowerCase().includes(q))
      )
    })
  }, [status.users, search, filter])

  const selectedUser = selectedUserId ? status.users.find((u) => u.id === selectedUserId) ?? null : null

  useEffect(() => {
    if (!selectedUserId) {
      setUserEvents([])
      return
    }
    const controller = new AbortController()
    listActivity({ user: selectedUserId, limit: 10, sort: 'newest' }, controller.signal)
      .then((page) => setUserEvents(page.events))
      .catch(() => setUserEvents([]))
    return () => controller.abort()
  }, [selectedUserId])

  const submitReserve = async (e: Event, user: User) => {
    e.preventDefault()
    setBusyUser(user.id)
    try {
      const payload: { user: string; duration?: string; reason?: string } = { user: user.id }
      if (duration) {
        payload.duration = duration
      }
      if (reason.trim()) {
        payload.reason = reason.trim()
      }
      await apiRequest('PUT', '/reservation', payload)
      setOpenMenu(null)
      setReason('')
      onNotify('ok', `Reserved upstream for ${user.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const submitPause = async (e: Event, user: User) => {
    e.preventDefault()
    setBusyUser(user.id)
    try {
      const payload: { duration?: string; reason?: string } = {}
      if (duration) {
        payload.duration = duration
      }
      if (reason.trim()) {
        payload.reason = reason.trim()
      }
      await apiRequest('PUT', `/users/${encodeURIComponent(user.id)}/pause`, payload)
      setOpenMenu(null)
      setReason('')
      onNotify('info', `Paused ${user.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const resumeUser = async (user: User) => {
    setBusyUser(user.id)
    try {
      await apiRequest('DELETE', `/users/${encodeURIComponent(user.id)}/pause`)
      onNotify('ok', `Resumed ${user.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const cancelReservation = async (user: User) => {
    setBusyUser(user.id)
    try {
      await apiRequest('DELETE', `/reservation?user=${encodeURIComponent(user.id)}`)
      onNotify('info', `Canceled reservation for ${user.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const updateAutoReserve = async (user: User, value: string) => {
    setBusyUser(user.id)
    try {
      if (value === 'off') {
        await apiRequest('PUT', `/users/${encodeURIComponent(user.id)}/auto-reserve`, { enabled: false })
        onNotify('info', `Auto-Reserve disabled for ${user.name}`)
      } else if (value === 'default') {
        await apiRequest('PUT', `/users/${encodeURIComponent(user.id)}/auto-reserve`, { enabled: true })
        onNotify('ok', `Auto-Reserve set to default (${defaultCooldown}) for ${user.name}`)
      } else {
        await apiRequest('PUT', `/users/${encodeURIComponent(user.id)}/auto-reserve`, {
          enabled: true,
          cooldown: value,
        })
        onNotify('ok', `Auto-Reserve set to ${value} for ${user.name}`)
      }
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const setUserModelAccess = async (user: User, modelId: string, access: ModelAccess) => {
    setBusyUser(user.id)
    try {
      await apiRequest('PATCH', '/models/access', {
        rules: [{ user: user.id, model: modelId, access }],
      })
      onNotify('ok', `Updated ${modelId} access for ${user.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const resetUserModelAccess = async (user: User) => {
    const overrides = status.user_model_access.filter((r) => r.user === user.id)
    if (overrides.length === 0) {
      return
    }
    setBusyUser(user.id)
    try {
      await apiRequest('PATCH', '/models/access', {
        rules: overrides.map((r) => ({ user: r.user, model: r.model, access: 'inherit' })),
      })
      onNotify('ok', `Reset model exceptions for ${user.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  return (
    <div>
      <div class="toolbar">
        <div class="toolbar-group">
          <input
            id="users-search"
            name="users-search"
            type="search"
            class="input sm"
            placeholder="Filter users or clients..."
            value={search}
            onInput={(e) => setSearch((e.currentTarget as HTMLInputElement).value)}
          />
          <div class="seg" role="group" aria-label="User filter">
            <button type="button" aria-pressed={filter === 'all'} onClick={() => setFilter('all')}>
              All ({status.users.length})
            </button>
            <button type="button" aria-pressed={filter === 'paused'} onClick={() => setFilter('paused')}>
              Paused ({status.users.filter((u) => Boolean(u.pause)).length})
            </button>
            <button type="button" aria-pressed={filter === 'auto'} onClick={() => setFilter('auto')}>
              Auto-Reserve ({status.users.filter((u) => u.auto_reserve.enabled).length})
            </button>
          </div>
        </div>
      </div>

      <section class="panel">
        <div class="table-wrap">
          <table class="data users-table">
            <colgroup>
              <col style={{ width: '26%' }} />
              <col style={{ width: '24%' }} />
              <col style={{ width: '16%' }} />
              <col style={{ width: '18%' }} />
              <col style={{ width: '16%' }} />
            </colgroup>
            <thead>
              <tr>
                <th>User</th>
                <th>
                  <span class="th-label">
                    Status
                    <InfoTip
                      text="Current access state for each user: Allowed, Reserved, Auto-Reserved, Waiting, Paused, or Maintenance. Manual reservation holders remain exempt from pauses."
                      label="About user status"
                    />
                  </span>
                </th>
                <th>
                  <span class="th-label">
                    Auto-Reserve
                    <InfoTip
                      text="When enabled, eligible clients automatically claim exclusive access while active and hold it for the selected cooldown after their last request ends."
                      label="About Auto-Reserve"
                    />
                  </span>
                </th>
                <th class="right">
                  <span class="th-label" style={{ justifyContent: 'flex-end' }}>
                    Session
                    <InfoTip
                      text="Completed requests and total tokens (prompt plus output) recorded since kapi started."
                      label="About session usage"
                    />
                  </span>
                </th>
                <th class="right">Actions</th>
              </tr>
            </thead>
            <tbody>
              {filteredUsers.length === 0 ? (
                <tr>
                  <td colSpan={5} class="empty-state">
                    No matching users.
                  </td>
                </tr>
              ) : (
                filteredUsers.map((u) => {
                  const badge = userBadgeInfo(u, status.maintenance.enabled)
                  const isHolder =
                    u.access === 'holding_reservation' || u.access === 'holding_auto_reserve'
                  const selectValue = !u.auto_reserve.enabled
                    ? 'off'
                    : u.auto_reserve.cooldown || 'default'
                  const customCooldown =
                    u.auto_reserve.enabled &&
                    u.auto_reserve.cooldown &&
                    !COOLDOWN_PRESETS.includes(u.auto_reserve.cooldown)
                      ? u.auto_reserve.cooldown
                      : null
                  const subText =
                    status.maintenance.enabled || u.access === 'holding_reservation'
                      ? ''
                      : u.pause?.reason
                        ? u.pause.reason
                        : u.available_at
                          ? `Available ${formatClockWithRemaining(u.available_at, nowMs)}`
                          : u.indefinite
                            ? 'Indefinite'
                            : ''

                  return (
                    <tr
                      key={u.id}
                      class="clickable"
                      onClick={(e) => {
                        const target = e.target as HTMLElement
                        if (target.closest('button, select, input, .popover')) {
                          return
                        }
                        setSelectedUserId(u.id)
                      }}
                    >
                      <td>
                        <div class="cell-main">
                          {u.name}{' '}
                          {u.role === 'admin' && <span class="pill info">admin</span>}
                        </div>
                        <div class="cell-sub mono">
                          {u.id} · {u.clients.length} client{u.clients.length === 1 ? '' : 's'}
                        </div>
                      </td>
                      <td>
                        <span class={`badge ${badge.tone}`}>{badge.label}</span>
                        {subText && <div class="cell-sub">{subText}</div>}
                      </td>
                      <td>
                        <select
                          id={`auto-reserve-${u.id}`}
                          name={`auto-reserve-${u.id}`}
                          class="select sm"
                          aria-label={`Auto-Reserve for ${u.name}`}
                          disabled={busyUser === u.id}
                          value={selectValue}
                          onChange={(e) =>
                            void updateAutoReserve(u, (e.currentTarget as HTMLSelectElement).value)
                          }
                        >
                          <option value="off">Off</option>
                          <option value="default">Default ({defaultCooldown})</option>
                          {COOLDOWN_PRESETS.map((cd) => (
                            <option key={cd} value={cd}>
                              {cd}
                            </option>
                          ))}
                          {customCooldown && <option value={customCooldown}>{customCooldown}</option>}
                        </select>
                      </td>
                      <td class="right num">
                        <div class="mono">
                          {u.session_requests} req · {formatTokens(u.session_tokens)} tok
                        </div>
                        <div class="cell-sub">
                          {u.last_active ? formatAge(u.last_active, nowMs) : 'idle'}
                        </div>
                      </td>
                      <td class="right">
                        <div class="row-actions">
                          {isHolder ? (
                            <button
                              type="button"
                              class="btn sm danger"
                              disabled={busyUser === u.id}
                              onClick={() => void cancelReservation(u)}
                            >
                              Release
                            </button>
                          ) : (
                            <Popover
                              open={openMenu?.userId === u.id && openMenu.kind === 'reserve'}
                              onClose={() => setOpenMenu(null)}
                              trigger={
                                <button
                                  type="button"
                                  class="btn sm"
                                  disabled={busyUser === u.id}
                                  onClick={() => {
                                    setDuration('2h')
                                    setReason('')
                                    setOpenMenu(
                                      openMenu?.userId === u.id && openMenu.kind === 'reserve'
                                        ? null
                                        : { userId: u.id, kind: 'reserve' },
                                    )
                                  }}
                                >
                                  Reserve
                                </button>
                              }
                            >
                              <form onSubmit={(e) => void submitReserve(e, u)}>
                                <div class="popover-title">Reserve for {u.name}</div>
                                <div class="popover-field">
                                  <label htmlFor={`res-dur-${u.id}`}>Duration</label>
                                  <select
                                    id={`res-dur-${u.id}`}
                                    class="select"
                                    value={duration}
                                    onChange={(e) =>
                                      setDuration((e.currentTarget as HTMLSelectElement).value)
                                    }
                                  >
                                    {DURATION_OPTIONS.map((opt) => (
                                      <option key={opt.value} value={opt.value}>
                                        {opt.label}
                                      </option>
                                    ))}
                                  </select>
                                </div>
                                <div class="popover-field">
                                  <label htmlFor={`res-note-${u.id}`}>Note (optional)</label>
                                  <input
                                    id={`res-note-${u.id}`}
                                    class="input"
                                    type="text"
                                    maxLength={120}
                                    placeholder="Benchmark run"
                                    value={reason}
                                    onInput={(e) =>
                                      setReason((e.currentTarget as HTMLInputElement).value)
                                    }
                                  />
                                </div>
                                <div class="popover-actions">
                                  <button type="button" class="btn sm" onClick={() => setOpenMenu(null)}>
                                    Cancel
                                  </button>
                                  <button type="submit" class="btn sm primary" disabled={busyUser === u.id}>
                                    Reserve
                                  </button>
                                </div>
                              </form>
                            </Popover>
                          )}

                          {u.pause ? (
                            <button
                              type="button"
                              class="btn sm"
                              disabled={busyUser === u.id}
                              onClick={() => void resumeUser(u)}
                            >
                              Resume
                            </button>
                          ) : (
                            <Popover
                              open={openMenu?.userId === u.id && openMenu.kind === 'pause'}
                              onClose={() => setOpenMenu(null)}
                              trigger={
                                <button
                                  type="button"
                                  class="btn sm danger"
                                  disabled={busyUser === u.id}
                                  onClick={() => {
                                    setDuration('1h')
                                    setReason('')
                                    setOpenMenu(
                                      openMenu?.userId === u.id && openMenu.kind === 'pause'
                                        ? null
                                        : { userId: u.id, kind: 'pause' },
                                    )
                                  }}
                                >
                                  Pause
                                </button>
                              }
                            >
                              <form onSubmit={(e) => void submitPause(e, u)}>
                                <div class="popover-title">Pause {u.name}</div>
                                <div class="popover-field">
                                  <label htmlFor={`pause-dur-${u.id}`}>Duration</label>
                                  <select
                                    id={`pause-dur-${u.id}`}
                                    class="select"
                                    value={duration}
                                    onChange={(e) =>
                                      setDuration((e.currentTarget as HTMLSelectElement).value)
                                    }
                                  >
                                    {DURATION_OPTIONS.map((opt) => (
                                      <option key={opt.value} value={opt.value}>
                                        {opt.label}
                                      </option>
                                    ))}
                                  </select>
                                </div>
                                <div class="popover-field">
                                  <label htmlFor={`pause-note-${u.id}`}>Reason (optional)</label>
                                  <input
                                    id={`pause-note-${u.id}`}
                                    class="input"
                                    type="text"
                                    maxLength={120}
                                    placeholder="Nightly batch"
                                    value={reason}
                                    onInput={(e) =>
                                      setReason((e.currentTarget as HTMLInputElement).value)
                                    }
                                  />
                                </div>
                                <div class="popover-actions">
                                  <button type="button" class="btn sm" onClick={() => setOpenMenu(null)}>
                                    Cancel
                                  </button>
                                  <button
                                    type="submit"
                                    class="btn sm danger solid"
                                    disabled={busyUser === u.id}
                                  >
                                    Pause
                                  </button>
                                </div>
                              </form>
                            </Popover>
                          )}
                        </div>
                      </td>
                    </tr>
                  )
                })
              )}
            </tbody>
          </table>
        </div>
      </section>

      <Drawer
        open={selectedUser !== null}
        title={selectedUser?.name ?? ''}
        subtitle={selectedUser ? `${selectedUser.id} · ${selectedUser.role}` : ''}
        onClose={() => setSelectedUserId(null)}
      >
        {selectedUser && (
          <div>
            <dl class="dl">
              <dt>Access</dt>
              <dd>
                <span class={`badge ${userBadgeInfo(selectedUser, status.maintenance.enabled).tone}`}>
                  {userBadgeInfo(selectedUser, status.maintenance.enabled).label}
                </span>
              </dd>
              <dt>Auto-Reserve</dt>
              <dd>
                {selectedUser.auto_reserve.enabled
                  ? `Enabled (${selectedUser.auto_reserve.cooldown || defaultCooldown})`
                  : 'Disabled'}
              </dd>
              <dt>Session usage</dt>
              <dd class="mono num">
                {selectedUser.session_requests} requests · {formatTokens(selectedUser.session_tokens)} tokens
              </dd>
              <dt>Last active</dt>
              <dd>{selectedUser.last_active ? formatAge(selectedUser.last_active, nowMs) : 'Never'}</dd>
              {selectedUser.active_models && selectedUser.active_models.length > 0 && (
                <>
                  <dt>Active models</dt>
                  <dd class="mono">{selectedUser.active_models.join(', ')}</dd>
                </>
              )}
              {selectedUser.pause?.reason && (
                <>
                  <dt>Pause reason</dt>
                  <dd>{selectedUser.pause.reason}</dd>
                </>
              )}
            </dl>

            <h3 class="panel-title" style={{ marginBottom: '8px' }}>
              Clients ({selectedUser.clients.length})
              <InfoTip
                text="Authenticated API keys or trusted-header identities belonging to this user. Clients marked eligible can trigger Auto-Reserve."
                label="About user clients"
              />
            </h3>
            <div class="table-wrap" style={{ marginBottom: '18px' }}>
              <table class="data">
                <thead>
                  <tr>
                    <th>Client ID</th>
                    <th>Auto-Reserve</th>
                  </tr>
                </thead>
                <tbody>
                  {selectedUser.clients.map((c) => (
                    <tr key={c.id}>
                      <td class="mono">{c.id}</td>
                      <td>
                        {c.auto_reserve ? (
                          <span class="pill info">eligible</span>
                        ) : (
                          <span class="muted">default</span>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <div class="toolbar">
              <h3 class="panel-title">
                Model Access
                <InfoTip
                  text="Per-user Allow or Deny overrides for this user. Inherit follows each model's global default."
                  label="About user model access"
                />
              </h3>
              {selectedUser.role === 'member' &&
                status.user_model_access.some((r) => r.user === selectedUser.id) && (
                  <button
                    type="button"
                    class="btn sm"
                    disabled={busyUser === selectedUser.id}
                    onClick={() => void resetUserModelAccess(selectedUser)}
                  >
                    Reset all
                  </button>
                )}
            </div>
            {selectedUser.role === 'admin' ? (
              <div class="cell-sub" style={{ marginBottom: '18px' }}>
                Admin users can access every model.
              </div>
            ) : (
              <div class="table-wrap" style={{ marginBottom: '18px' }}>
                <table class="data">
                  <thead>
                    <tr>
                      <th>Model</th>
                      <th class="right">Access</th>
                    </tr>
                  </thead>
                  <tbody>
                    {status.models.map((m) => {
                      const override =
                        status.user_model_access.find(
                          (r) => r.user === selectedUser.id && r.model === m.id,
                        )?.access ?? 'inherit'
                      const inheritLabel = m.member_enabled
                        ? 'Inherit (Members)'
                        : 'Inherit (Admin)'
                      const fieldId = `user-model-access-${selectedUser.id}-${m.id}`
                      return (
                        <tr key={m.id}>
                          <td class="mono">{m.id}</td>
                          <td class="right">
                            <select
                              id={fieldId}
                              name={fieldId}
                              class="select sm"
                              aria-label={`${selectedUser.name} access for ${m.id}`}
                              disabled={busyUser === selectedUser.id}
                              value={override}
                              onChange={(e) =>
                                void setUserModelAccess(
                                  selectedUser,
                                  m.id,
                                  (e.currentTarget as HTMLSelectElement).value as ModelAccess,
                                )
                              }
                            >
                              <option value="inherit">{inheritLabel}</option>
                              <option value="allow">Allow</option>
                              <option value="deny">Deny</option>
                            </select>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            )}

            <div class="toolbar">
              <h3 class="panel-title">Recent Activity</h3>
              <button
                type="button"
                class="btn sm"
                onClick={() => onNavigate(`/activity?user=${encodeURIComponent(selectedUser.id)}`)}
              >
                View all in Activity
              </button>
            </div>
            {userEvents.length === 0 ? (
              <div class="empty-state">No recent activity for this user.</div>
            ) : (
              <div class="table-wrap">
                <table class="data">
                  <thead>
                    <tr>
                      <th>Time</th>
                      <th>Model</th>
                      <th>Result</th>
                      <th class="right">Duration</th>
                    </tr>
                  </thead>
                  <tbody>
                    {userEvents.map((ev) => (
                      <tr
                        key={ev.id}
                        class="clickable"
                        onClick={() => onNavigate(`/activity?id=${ev.id}`)}
                      >
                        <td class="muted num">{formatAge(ev.at, nowMs)}</td>
                        <td class="mono">{ev.model || '-'}</td>
                        <td>
                          <span class={`badge ${ev.denied ? 'warn' : ev.status >= 400 ? 'fail' : 'ok'} num`}>
                            {ev.status}
                          </span>{' '}
                          {ev.reason && <span class="cell-sub">{denialReasonLabel(ev.reason)}</span>}
                        </td>
                        <td class="right mono num">
                          {ev.duration_ms ? formatElapsedMs(ev.duration_ms) : '-'}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        )}
      </Drawer>
    </div>
  )
}
