import { useEffect, useMemo, useState } from 'preact/hooks'

import { useHashScroll } from '../router'
import { patchURL } from '../urlState'

import {
  apiRequest,
  deleteUser,
  listActivity,
  revokeClientKey,
  type ActivityEvent,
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

const COOLDOWN_PRESETS = ['5m', '10m', '15m', '20m', '30m', '1h']
const SELF_RESERVE_CAP_PRESETS = ['15m', '30m', '1h', '2h', '4h', '8h']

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

export function UsersView({ status, search: routeSearch = '', hash = '', nowMs, onNavigate, onRefresh, onNotify, onPreviewUser }: UsersViewProps) {
  const urlParams = useMemo(() => new URLSearchParams(routeSearch), [routeSearch])
  const urlQuery = urlParams.get('q') ?? ''
  const rawFilter = urlParams.get('filter')
  const filter: 'all' | 'paused' | 'auto' =
    rawFilter === 'paused' || rawFilter === 'auto' ? rawFilter : 'all'
  const selectedUserId = urlParams.get('user') || null

  const [search, setSearch] = useState(urlQuery)
  const [openMenu, setOpenMenu] = useState<{ userId: string; kind: 'reserve' | 'pause' } | null>(null)
  const [duration, setDuration] = useState('2h')
  const [reason, setReason] = useState('')
  const [busyUser, setBusyUser] = useState<string | null>(null)
  const [userEvents, setUserEvents] = useState<ActivityEvent[]>([])
  const [renamingUserId, setRenamingUserId] = useState<string | null>(null)
  const [renameDraft, setRenameDraft] = useState('')

  useHashScroll(hash)

  useEffect(() => {
    setSearch(urlQuery)
  }, [urlQuery])

  const setFilter = (next: 'all' | 'paused' | 'auto') => {
    onNavigate(patchURL('/users', routeSearch, { filter: next === 'all' ? null : next }, hash), true)
  }

  const setSelectedUserId = (id: string | null, replace = false) => {
    onNavigate(patchURL('/users', routeSearch, { user: id }, hash), replace)
  }

  const defaultCooldown = status.auto_reserve_cooldown || '10m'
  const globalSelfReserveSecs = status.member_reservation_max_duration_seconds ?? 0
  const globalSelfReserveCap = globalSelfReserveSecs > 0 ? (status.member_reservation_max_duration || '') : 'off'
  const customSelfReserveCap =
    globalSelfReserveCap &&
    globalSelfReserveCap !== 'off' &&
    !SELF_RESERVE_CAP_PRESETS.includes(globalSelfReserveCap)
      ? globalSelfReserveCap
      : null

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

  const updateGlobalSelfReserveCap = async (value: string) => {
    setBusyUser('__policy__')
    try {
      if (value === 'off') {
        await apiRequest('PUT', '/policy/self-reservation', { max_duration: '0s' })
        onNotify('info', 'Self-reservations disabled for all users')
      } else {
        await apiRequest('PUT', '/policy/self-reservation', { max_duration: value })
        onNotify('ok', `Self-reservation cap set to ${value}`)
      }
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyUser(null)
    }
  }

  const toggleUserSelfReserve = async (user: User) => {
    setBusyUser(user.id)
    try {
      const next = !user.self_reserve
      await apiRequest('PUT', `/users/${encodeURIComponent(user.id)}/self-reserve`, { enabled: next })
      onNotify(next ? 'ok' : 'info', `Self-reservation ${next ? 'enabled' : 'disabled'} for ${user.name}`)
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
              Auto-Reserve ({status.users.filter((u) => u.auto_reserve.enabled).length})
            </button>
          </div>
        </div>

        <div class="toolbar-group">
          <span class="cell-sub" style={{ display: 'inline-flex', alignItems: 'center', gap: '4px', marginTop: 0 }}>
            <span>Self-reserve cap</span>
            <InfoTip
              text="Global maximum duration for portal self-reservations. Set to Off (all) to block self-reservations for every user regardless of per-user toggles."
              label="About global self-reservation cap"
            />
          </span>
          <select
            id="global-self-reserve-cap"
            class="select sm"
            aria-label="Global self-reservation cap"
            disabled={busyUser === '__policy__'}
            value={globalSelfReserveCap || 'off'}
            onChange={(e) => void updateGlobalSelfReserveCap((e.currentTarget as HTMLSelectElement).value)}
          >
            <option value="off">Off (all)</option>
            {SELF_RESERVE_CAP_PRESETS.map((cap) => (
              <option key={cap} value={cap}>
                {cap}
              </option>
            ))}
            {customSelfReserveCap && <option value={customSelfReserveCap}>{customSelfReserveCap}</option>}
          </select>
        </div>
      </div>

      <section id="users" class="panel">
        <div class="table-wrap">
          <table class="data users-table table-fixed">
            <colgroup>
              <col style={{ width: '22%' }} />
              <col style={{ width: '20%' }} />
              <col style={{ width: '15%' }} />
              <col style={{ width: '11%' }} />
              <col style={{ width: '16%' }} />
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
                <th>
                  <span class="th-label">
                    Self-Reserve
                    <InfoTip
                      text="Allows this user to place bounded self-reservations from the member portal when the global self-reserve cap is enabled."
                      label="About per-user self-reserve"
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
                  <td colSpan={6} class="empty-state">
                    No matching users.
                  </td>
                </tr>
              ) : (
                filteredUsers.map((u) => {
                  const badge = userBadgeInfo(u, status.maintenance.enabled)
                  const isHolder =
                    u.access === 'holding_reservation' || u.access === 'holding_auto_reserve'
                  const triggeringClients = u.clients.filter((c) => c.auto_reserve)
                  const hasTriggerClient = triggeringClients.length > 0
                  const selectValue =
                    !hasTriggerClient || !u.auto_reserve.enabled
                      ? 'off'
                      : u.auto_reserve.cooldown || 'default'
                  const customCooldown =
                    hasTriggerClient &&
                    u.auto_reserve.enabled &&
                    u.auto_reserve.cooldown &&
                    !COOLDOWN_PRESETS.includes(u.auto_reserve.cooldown)
                      ? u.auto_reserve.cooldown
                      : null
                  const triggerHint = triggeringClients.map((c) => c.id).join(', ')
                  const triggerSummary =
                    triggeringClients.length <= 2
                      ? `via ${triggerHint}`
                      : `via ${triggeringClients.length} clients`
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
                          {u.provisioned && <span class="pill warn">auto</span>}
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
                          disabled={busyUser === u.id || !hasTriggerClient}
                          title={
                            hasTriggerClient
                              ? undefined
                              : 'Set auto_reserve: true on a client in config to enable Auto-Reserve for this user.'
                          }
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
                        {!hasTriggerClient ? (
                          <div class="cell-sub">No triggering client</div>
                        ) : u.auto_reserve.enabled ? (
                          <div class="cell-sub mono" title={triggerHint}>
                            {triggerSummary}
                          </div>
                        ) : null}
                      </td>
                      <td>
                        <button
                          type="button"
                          class="switch-btn"
                          role="switch"
                          aria-checked={u.self_reserve}
                          aria-label={`Self-Reserve for ${u.name}`}
                          title={
                            globalSelfReserveSecs <= 0
                              ? 'Global self-reserve cap is currently Off. Toggle to pre-configure this user.'
                              : undefined
                          }
                          disabled={busyUser === u.id}
                          onClick={() => void toggleUserSelfReserve(u)}
                        >
                          <span class="switch-track">
                            <span class="switch-thumb" />
                          </span>
                          <span class={globalSelfReserveSecs <= 0 ? 'muted' : undefined}>
                            {u.self_reserve ? 'On' : 'Off'}
                          </span>
                        </button>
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
                          {(status.groups?.length ?? 0) > 1 ? null : isHolder ? (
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
              <dt>Auto-Reserve</dt>
              <dd>
                {!selectedUser.clients.some((c) => c.auto_reserve)
                  ? 'No triggering client'
                  : !selectedUser.auto_reserve.enabled
                    ? 'Off'
                    : selectedUser.auto_reserve.cooldown
                      ? `On, ${selectedUser.auto_reserve.cooldown}`
                      : `On, ${defaultCooldown} (default)`}
              </dd>
              <dt>Self-Reserve</dt>
              <dd>
                {selectedUser.self_reserve
                  ? globalSelfReserveSecs > 0
                    ? `Enabled (up to ${globalSelfReserveCap})`
                    : 'Enabled (global cap off)'
                  : 'Disabled'}
              </dd>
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

            <h3 class="panel-title" style={{ marginBottom: '8px' }}>
              Clients ({selectedUser.clients.length})
              <InfoTip
                text="Authenticated API keys or trusted-header identities belonging to this user. Trigger eligibility is configured per client with clients.<id>.auto_reserve."
                label="About user clients"
              />
            </h3>
            <div class="table-wrap" style={{ marginBottom: '18px' }}>
              <table class="data">
                <thead>
                  <tr>
                    <th>Client ID</th>
                    <th>Details</th>
                    <th>Auto-Reserve</th>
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
                        {c.auto_reserve ? (
                          <span class="pill info">triggers</span>
                        ) : (
                          <span class="muted">does not trigger</span>
                        )}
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
                          {ev.reason && <ReasonPill reason={ev.reason} detail={ev.reason_detail} />}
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
