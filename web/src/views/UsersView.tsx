import { useEffect, useMemo, useState } from 'preact/hooks'

import { useHashScroll } from '../router'
import { patchURL } from '../urlState'

import {
  apiRequest,
  deleteUser,
  listActivity,
  revokeClientKey,
  type ActivityEvent,
  type Client,
  type ModelAccess,
  type Status,
  type User,
} from '../api'
import { Drawer } from '../components/Drawer'
import { InfoTip } from '../components/InfoTip'
import { Popover } from '../components/Popover'
import { ReasonPill } from '../components/ReasonPill'
import { budgetPercentLabel, budgetTone } from '../components/UsageLimitsCard'
import { formatAge, formatClockWithRemaining, formatElapsedMs, formatTokens } from '../format'

interface UsersViewProps {
  status: Status
  search?: string
  hash?: string
  nowMs: number
  onNavigate: (to: string, replace?: boolean) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onPreviewUser: (userId: string) => void
}

const DURATION_OPTIONS = [
  { value: '30m', label: '30m' },
  { value: '1h', label: '1h' },
  { value: '2h', label: '2h' },
  { value: '4h', label: '4h' },
  { value: '8h', label: '8h' },
  { value: '', label: 'Indefinite' },
]

const COOLDOWN_PRESETS = ['2m', '5m', '10m', '30m', '1h']

function userBadgeInfo(user: User, maintenance: boolean): { tone: string; label: string } {
  if (maintenance) {
    return { tone: 'fail', label: 'MAINTENANCE' }
  }
  switch (user.access) {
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

export function UsersView({ status, search: routeSearch = '', hash = '', nowMs, onNavigate, onRefresh, onNotify, onPreviewUser }: UsersViewProps) {
  const urlParams = useMemo(() => new URLSearchParams(routeSearch), [routeSearch])
  const urlQuery = urlParams.get('q') ?? ''
  const rawFilter = urlParams.get('filter')
  const filter: 'all' | 'paused' | 'auto' =
    rawFilter === 'paused' || rawFilter === 'auto' ? rawFilter : 'all'
  const selectedUserId = urlParams.get('user') || null

  const [search, setSearch] = useState(urlQuery)
  const [pauseMenuUserId, setPauseMenuUserId] = useState<string | null>(null)
  const [duration, setDuration] = useState('2h')
  const [reason, setReason] = useState('')
  const [busyUser, setBusyUser] = useState<string | null>(null)
  const [userEvents, setUserEvents] = useState<ActivityEvent[]>([])
  const [renamingUserId, setRenamingUserId] = useState<string | null>(null)
  const [renameDraft, setRenameDraft] = useState('')

  useHashScroll(hash, true)

  useEffect(() => {
    setSearch(urlQuery)
  }, [urlQuery])

  const setFilter = (next: 'all' | 'paused' | 'auto') => {
    onNavigate(patchURL('/users', routeSearch, { filter: next === 'all' ? null : next }, hash), true)
  }

  const setSelectedUserId = (id: string | null, replace = false) => {
    onNavigate(patchURL('/users', routeSearch, { user: id }), replace)
  }

  const defaultCooldown = status.auto_reserve_cooldown || '10m'

  const filteredUsers = useMemo(() => {
    const q = search.trim().toLowerCase()
    return status.users.filter((u) => {
      if (filter === 'paused' && !u.pause) {
        return false
      }
      if (filter === 'auto' && !u.clients.some((c) => c.auto_reserve)) {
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

  const revokeKey = async (clientId: string, label: string) => {
    try {
      await revokeClientKey(clientId)
      onNotify('ok', `Revoked API key "${label}"`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    }
  }

  const renameProvisionedUser = async (u: User, e: Event) => {
    e.preventDefault()
    const trimmed = renameDraft.trim()
    if (!trimmed) {
      onNotify('err', 'Display name must not be empty')
      return
    }
    setBusyUser(u.id)
    try {
      await apiRequest('PATCH', `/users/${encodeURIComponent(u.id)}`, { name: trimmed })
      setRenamingUserId(null)
      setRenameDraft('')
      onNotify('ok', `Renamed ${u.id} to ${trimmed}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const removeProvisionedUser = async (u: User) => {
    if (!window.confirm(`Remove auto-provisioned user "${u.name}" (${u.id}) and all of their runtime keys and settings?`)) {
      return
    }
    setBusyUser(u.id)
    try {
      await deleteUser(u.id)
      setSelectedUserId(null)
      onNotify('ok', `Removed user ${u.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const resetBudgets = async (u: User) => {
    setBusyUser(u.id)
    try {
      await apiRequest('POST', `/users/${encodeURIComponent(u.id)}/budgets/reset`)
      onNotify('ok', `Reset usage budgets for ${u.name}`)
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
      setPauseMenuUserId(null)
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

  const releaseAutoReserve = async (user: User) => {
    setBusyUser(user.id)
    try {
      await apiRequest('DELETE', `/auto-reserve?user=${encodeURIComponent(user.id)}`)
      onNotify('info', `Released Auto-Reserve for ${user.name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const updateCooldown = async (user: User, value: string) => {
    setBusyUser(user.id)
    try {
      const path = `/users/${encodeURIComponent(user.id)}/auto-reserve-cooldown`
      if (value === 'default') {
        await apiRequest('DELETE', path)
      } else {
        await apiRequest('PUT', path, { cooldown: value })
      }
      onNotify('ok', `Auto-Reserve cooldown for ${user.name} is now ${value === 'default' ? defaultCooldown : value}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const toggleClientAutoReserve = async (user: User, client: Client) => {
    setBusyUser(user.id)
    try {
      const enabled = !client.auto_reserve
      await apiRequest('PUT', `/clients/${encodeURIComponent(client.id)}/auto-reserve`, { enabled })
      onNotify(enabled ? 'ok' : 'info', `${client.key?.name ?? client.id} ${enabled ? 'now claims' : 'no longer claims'} the server`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const clientSwitch = (user: User, client: Client, label?: string) => (
    <button
      type="button"
      class="switch-btn"
      role="switch"
      aria-checked={client.auto_reserve}
      aria-label={`${client.id} claims the server`}
      title={
        client.auto_reserve_overridden
          ? `Changed here. The config file says ${client.auto_reserve ? 'off' : 'on'}.`
          : undefined
      }
      disabled={busyUser === user.id}
      onClick={() => void toggleClientAutoReserve(user, client)}
    >
      <span class="switch-track">
        <span class="switch-thumb" />
      </span>
      {label ? (
        <span class="mono cell-ellipsis" title={label}>
          {label}
        </span>
      ) : (
        <span class="switch-state">{client.auto_reserve ? 'On' : 'Off'}</span>
      )}
    </button>
  )

  const cooldownSelect = (user: User, idPrefix: string) => {
    const custom = user.auto_reserve_cooldown
    return (
      <select
        id={`${idPrefix}-${user.id}`}
        name={`${idPrefix}-${user.id}`}
        class="select sm"
        aria-label={`Auto-Reserve cooldown for ${user.name}`}
        title="How long the server stays held after this user's last claiming request ends"
        disabled={busyUser === user.id}
        value={custom ?? 'default'}
        onChange={(e) => void updateCooldown(user, (e.currentTarget as HTMLSelectElement).value)}
      >
        <option value="default">Default ({defaultCooldown})</option>
        {COOLDOWN_PRESETS.map((cd) => (
          <option key={cd} value={cd}>
            {cd}
          </option>
        ))}
        {custom && !COOLDOWN_PRESETS.includes(custom) && <option value={custom}>{custom}</option>}
      </select>
    )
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
            onInput={(e) => {
              const val = (e.currentTarget as HTMLInputElement).value
              setSearch(val)
              onNavigate(patchURL('/users', routeSearch, { q: val || null }, hash), true)
            }}
          />
          <div class="seg" role="group" aria-label="User filter">
            <button type="button" aria-pressed={filter === 'all'} onClick={() => setFilter('all')}>
              All ({status.users.length})
            </button>
            <button type="button" aria-pressed={filter === 'paused'} onClick={() => setFilter('paused')}>
              Paused ({status.users.filter((u) => Boolean(u.pause)).length})
            </button>
            <button type="button" aria-pressed={filter === 'auto'} onClick={() => setFilter('auto')}>
              Auto-Reserve ({status.users.filter((u) => u.clients.some((c) => c.auto_reserve)).length})
            </button>
          </div>
        </div>

      </div>

      <section id="users" class="panel">
        <div class="table-wrap">
          <table class="data users-table table-fixed">
            <colgroup>
              <col style={{ width: '20%' }} />
              <col style={{ width: '18%' }} />
              <col style={{ width: '29%' }} />
              <col style={{ width: '18%' }} />
              <col style={{ width: '15%' }} />
            </colgroup>
            <thead>
              <tr>
                <th>User</th>
                <th>
                  <span class="th-label">
                    Status
                    <InfoTip
                      text="Current access state for each user: Allowed, Auto-Reserved, Waiting, Paused, or Maintenance."
                      label="About user status"
                    />
                  </span>
                </th>
                <th>
                  <span class="th-label">
                    Auto-Reserve
                    <InfoTip
                      text="A client that is switched on claims the server for its user while it sends requests. Everyone else waits until the cooldown after the last request has passed."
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
                  const isHolder = u.access === 'holding_auto_reserve'
                  const claiming = u.clients.filter((c) => c.auto_reserve).length
                  const modelExceptions =
                    u.role === 'admin' ? 0 : status.user_model_access.filter((r) => r.user === u.id).length
                  const subText =
                    status.maintenance.enabled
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
                          {u.provisioned && <span class="pill warn">auto</span>}
                        </div>
                        <div class="cell-sub mono">
                          {u.id} · {u.clients.length} client{u.clients.length === 1 ? '' : 's'}
                        </div>
                        {modelExceptions > 0 && (
                          <button
                            type="button"
                            class="cell-link"
                            title="Models this user is allowed or denied, different from the default"
                            onClick={() =>
                              onNavigate(patchURL('/users', routeSearch, { user: u.id }, '#user-models'))
                            }
                          >
                            {modelExceptions} model {modelExceptions === 1 ? 'exception' : 'exceptions'}
                          </button>
                        )}
                      </td>
                      <td>
                        <span class={`badge ${badge.tone}`}>{badge.label}</span>
                        {subText && <div class="cell-sub">{subText}</div>}
                      </td>
                      <td>
                        <div class="auto-reserve-cell">
                          <div class="client-switches">
                            {u.clients.map((c) => (
                              <div key={c.id}>{clientSwitch(u, c, c.key?.name ?? c.id)}</div>
                            ))}
                          </div>
                          {claiming > 0 && cooldownSelect(u, 'cooldown')}
                        </div>
                      </td>
                      <td class="right num">
                        <div class="mono">
                          {u.session_requests} req · {formatTokens(u.session_tokens)} tok
                        </div>
                        {u.budgets && u.budgets.length > 0 && (
                          <div class="user-budget-pills">
                            {u.budgets.map((b) => {
                              const pctLabel = budgetPercentLabel(b)
                              const tone = budgetTone(b)
                              return (
                                <span
                                  key={b.id}
                                  class={`pill ${tone} num`}
                                  title={`${b.label}: ${Math.round(b.used_seconds)}s / ${Math.round(b.limit_seconds)}s`}
                                >
                                  {b.id} {pctLabel}
                                </span>
                              )
                            })}
                          </div>
                        )}
                        <div class="cell-sub">
                          {u.last_active ? formatAge(u.last_active, nowMs) : 'idle'}
                        </div>
                      </td>
                      <td class="right">
                        <div class="row-actions">
                          {isHolder && (status.groups?.length ?? 0) <= 1 && (
                            <button
                              type="button"
                              class="btn sm danger"
                              disabled={busyUser === u.id}
                              onClick={() => void releaseAutoReserve(u)}
                            >
                              Release
                            </button>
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
                              open={pauseMenuUserId === u.id}
                              onClose={() => setPauseMenuUserId(null)}
                              trigger={
                                <button
                                  type="button"
                                  class="btn sm danger"
                                  disabled={busyUser === u.id}
                                  onClick={() => {
                                    setDuration('1h')
                                    setReason('')
                                    setPauseMenuUserId(pauseMenuUserId === u.id ? null : u.id)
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
                                  <button type="button" class="btn sm" onClick={() => setPauseMenuUserId(null)}>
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
        onClose={() => {
          setRenamingUserId(null)
          setSelectedUserId(null)
        }}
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
              <dt>Auto-Reserve cooldown</dt>
              <dd>{cooldownSelect(selectedUser, 'drawer-cooldown')}</dd>
              <dt>Portal view</dt>
              <dd>
                <div class="row-actions">
                  <button
                    type="button"
                    class="btn sm"
                    onClick={() => {
                      const id = selectedUser.id
                      setSelectedUserId(null)
                      onPreviewUser(id)
                    }}
                  >
                    View portal as {selectedUser.name}
                  </button>
                  {selectedUser.provisioned && (
                    <>
                      <button
                        type="button"
                        class="btn sm"
                        disabled={busyUser === selectedUser.id}
                        onClick={() => {
                          setRenameDraft(selectedUser.name)
                          setRenamingUserId((prev) => (prev === selectedUser.id ? null : selectedUser.id))
                        }}
                      >
                        Rename
                      </button>
                      <button
                        type="button"
                        class="btn sm danger"
                        disabled={busyUser === selectedUser.id}
                        onClick={() => void removeProvisionedUser(selectedUser)}
                      >
                        Remove user
                      </button>
                    </>
                  )}
                </div>
                {selectedUser.provisioned && renamingUserId === selectedUser.id && (
                  <form
                    class="row-actions"
                    style={{ marginTop: '8px' }}
                    onSubmit={(e) => void renameProvisionedUser(selectedUser, e)}
                  >
                    <input
                      type="text"
                      class="input sm"
                      maxLength={64}
                      aria-label="New display name"
                      value={renameDraft}
                      onInput={(e) => setRenameDraft((e.currentTarget as HTMLInputElement).value)}
                    />
                    <button type="submit" class="btn sm primary" disabled={busyUser === selectedUser.id}>
                      Save
                    </button>
                    <button
                      type="button"
                      class="btn sm"
                      disabled={busyUser === selectedUser.id}
                      onClick={() => setRenamingUserId(null)}
                    >
                      Cancel
                    </button>
                  </form>
                )}
              </dd>
              <dt>Session usage</dt>
              <dd class="mono num">
                {selectedUser.session_requests} requests · {formatTokens(selectedUser.session_tokens)} tokens
              </dd>
              {selectedUser.budgets && selectedUser.budgets.length > 0 && (
                <>
                  <dt>Usage limits</dt>
                  <dd>
                    <div class="drawer-budgets">
                      {selectedUser.budgets.map((b) => {
                        const pct = Math.round(b.utilization * 100)
                        const tone =
                          b.exhausted || b.utilization >= 0.9
                            ? 'fail'
                            : b.utilization >= 0.7
                              ? 'warn'
                              : 'ok'
                        return (
                          <div key={b.id} class="drawer-budget-row">
                            <span>{b.label}</span>
                            <span class={`pill ${tone} num`}>{pct}% used</span>
                          </div>
                        )
                      })}
                      <button
                        type="button"
                        class="btn sm"
                        disabled={busyUser === selectedUser.id}
                        onClick={() => void resetBudgets(selectedUser)}
                      >
                        Reset budgets
                      </button>
                    </div>
                  </dd>
                </>
              )}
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

            <h3 id="user-clients" class="panel-title" style={{ marginBottom: '8px' }}>
              Clients ({selectedUser.clients.length})
              <InfoTip
                text="Authenticated API keys or trusted-header identities belonging to this user. Switch on the ones that should claim the server while they are in use."
                label="About user clients"
              />
            </h3>
            <div class="table-wrap" style={{ marginBottom: '18px' }}>
              <table class="data">
                <thead>
                  <tr>
                    <th>Client ID</th>
                    <th>Details</th>
                    <th>Claims the server</th>
                    <th class="right"></th>
                  </tr>
                </thead>
                <tbody>
                  {selectedUser.clients.map((c) => (
                    <tr key={c.id}>
                      <td class="mono">{c.id}</td>
                      <td>
                        {c.key ? (
                          <span class="muted">
                            {c.key.name} · <span class="mono">{c.key.prefix}...</span>
                          </span>
                        ) : (
                          <span class="muted">config</span>
                        )}
                      </td>
                      <td>
                        {clientSwitch(selectedUser, c)}
                      </td>
                      <td class="right">
                        {c.key && (
                          <button
                            type="button"
                            class="btn sm danger"
                            onClick={() => void revokeKey(c.id, c.key!.name)}
                          >
                            Revoke
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <div class="toolbar">
              <h3 id="user-models" class="panel-title">
                Model Access
                <InfoTip
                  text="Which models this user can use. Default follows the setting on the Models page, where each model is on or off for members. Allow and Deny override it for this user only."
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
                      const defaultLabel = m.member_enabled
                        ? 'Default (on)'
                        : 'Default (off)'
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
                              <option value="inherit">{defaultLabel}</option>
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
                <table class="data table-fixed">
                  <colgroup>
                    <col style={{ width: '76px' }} />
                    <col />
                    <col style={{ width: '158px' }} />
                    <col style={{ width: '90px' }} />
                  </colgroup>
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
                        <td class="muted num nowrap">{formatAge(ev.at, nowMs)}</td>
                        <td class="mono cell-ellipsis" title={ev.model}>
                          {ev.model || '-'}
                        </td>
                        <td>
                          <div class="pill-list">
                            <span class={`badge ${ev.denied ? 'warn' : ev.status >= 400 ? 'fail' : 'ok'} num`}>
                              {ev.status}
                            </span>
                            {ev.reason && <ReasonPill reason={ev.reason} detail={ev.reason_detail} />}
                          </div>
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
