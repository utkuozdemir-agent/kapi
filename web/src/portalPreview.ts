import type { Status } from './api'
import type { MemberGroupStatus, MemberModel, MemberReservation, MemberStatus, SelfReservationConfig } from './portalApi'

function buildSelfReservation(
  status: Status,
  userId: string,
  access: string,
  paused: boolean,
  selfReserveAllowed: boolean,
  memberGroups?: MemberGroupStatus[],
  allowedModelCount?: number,
  isAdmin?: boolean,
): SelfReservationConfig {
  const maxSecs = status.member_reservation_max_duration_seconds ?? 0
  const maxDur = status.member_reservation_max_duration
  if (maxSecs <= 0) {
    return {
      enabled: false,
      can_reserve: false,
      blocked_reason: 'Self-reservations are disabled by the administrator.',
    }
  }
  if (!selfReserveAllowed) {
    return {
      enabled: false,
      can_reserve: false,
      blocked_reason: 'Self-reservations are not enabled for your account.',
    }
  }

  let canReserve = false
  let blockedReason: string | undefined
  if (status.maintenance.enabled) {
    blockedReason = 'Maintenance mode is active.'
  } else if (paused || access === 'paused') {
    blockedReason = 'Your access is currently paused.'
  } else if (status.users.find((u) => u.id === userId)?.budgets?.some((b) => b.exhausted)) {
    blockedReason = 'Your usage budget is exhausted.'
  } else if (status.groups && status.groups.length > 1) {
    if (status.groups.some((g) => g.reservation?.kind === 'manual' && g.reservation.self_reserved && g.reservation.user === userId)) {
      blockedReason = 'You already hold an active self-reservation.'
    } else if (memberGroups && memberGroups.length === 0) {
      blockedReason = 'No groups have models enabled for your account.'
    } else if (memberGroups && memberGroups.some((g) => !g.reservation || (g.reservation.kind === 'auto' && g.reservation.is_mine))) {
      canReserve = true
    } else {
      blockedReason = 'All available groups are currently reserved.'
    }
  } else if (!isAdmin && allowedModelCount === 0) {
    blockedReason = 'No models are enabled for your account.'
  } else if (status.reservation?.kind === 'manual') {
    blockedReason =
      status.reservation.user === userId
        ? 'You already hold a reservation.'
        : `${status.reservation.user_name} currently holds a reservation.`
  } else if (status.reservation?.kind === 'auto' && status.reservation.user !== userId) {
    blockedReason = `${status.reservation.user_name} is currently auto-reserving the server.`
  } else {
    canReserve = true
  }

  return {
    enabled: true,
    can_reserve: canReserve,
    max_duration: maxDur,
    max_duration_seconds: maxSecs,
    blocked_reason: blockedReason,
  }
}

export function deriveMemberStatus(status: Status, userId: string): MemberStatus | null {
  const user = status.users.find((u) => u.id === userId)
  if (!user) {
    return null
  }

  const overrides = new Map<string, 'allow' | 'deny'>()
  for (const rule of status.user_model_access) {
    if (rule.user === userId && (rule.access === 'allow' || rule.access === 'deny')) {
      overrides.set(rule.model, rule.access)
    }
  }

  const models: MemberModel[] = []
  const countsByUpstream = new Map<string, number>()
  let enabledCount = 0
  for (const m of status.models) {
    let allowed = m.member_enabled
    if (user.role === 'admin') {
      allowed = true
    } else if (overrides.has(m.id)) {
      allowed = overrides.get(m.id) === 'allow'
    }
    const scores = m.scores
      ? (() => {
          const { rank: _rank, scored_total: _total, ...rest } = m.scores
          return rest
        })()
      : undefined
    models.push({
      id: m.id,
      enabled: allowed,
      admin_only: user.role === 'admin' && !m.member_enabled ? true : undefined,
      kind: m.kind,
      upstream: m.upstream,
      upstreams: allowed ? m.upstreams : undefined,
      group: allowed && m.upstream ? status.upstreams?.find((u) => u.id === m.upstream)?.group : undefined,
      url: m.url,
      tags: m.tags,
      scores,
      context_window: m.context_window,
      max_output_tokens: m.max_output_tokens,
      capabilities: m.capabilities,
      runtime: allowed && m.runtime ? { state: m.runtime.state } : undefined,
    })
    if (allowed) {
      enabledCount++
      if (m.upstream) {
        countsByUpstream.set(m.upstream, (countsByUpstream.get(m.upstream) ?? 0) + 1)
      }
    }
  }

  // Recompute overall ranks over only the enabled models for this user, matching Go computeOverallRanks.
  const scored = models
    .filter((m) => m.enabled && m.scores?.overall !== undefined)
    .map((m) => ({ model: m, overall: m.scores!.overall! }))
    .sort((a, b) => b.overall - a.overall)
  if (scored.length >= 2) {
    let rank = 1
    for (let i = 0; i < scored.length; i++) {
      if (i > 0 && scored[i].overall < scored[i - 1].overall) {
        rank = i + 1
      }
      scored[i].model.scores = {
        ...scored[i].model.scores,
        rank,
        scored_total: scored.length,
      }
    }
  }

  const upstreams = status.upstreams?.map((u) => ({
    id: u.id,
    name: u.name,
    type: u.type,
    group: u.group,
    healthy: u.healthy,
    checked_at: u.checked_at,
    model_count: u.id ? (countsByUpstream.get(u.id) ?? 0) : enabledCount,
  }))

  const topId = status.upstream.id
  const topCount =
    upstreams && upstreams.length > 1 && topId
      ? (countsByUpstream.get(topId) ?? 0)
      : enabledCount

  const requests = status.requests.filter((r) => r.user === userId)
  const activeSet = new Set<string>()
  for (const r of status.requests) {
    if (r.user_name) {
      activeSet.add(r.user_name)
    }
  }
  const activeUsers = Array.from(activeSet).sort()

  const reservation: MemberReservation | undefined = status.reservation
    ? {
        kind: status.reservation.kind,
        user_name: status.reservation.user_name,
        until: status.reservation.until,
        reason: status.reservation.reason,
        in_use: status.reservation.in_use,
        cooldown: status.reservation.cooldown,
        is_mine: status.reservation.user === userId,
        self_reserved: Boolean(status.reservation.self_reserved),
      }
    : undefined

  const visibleGroupIds = new Set<string>()
  const isAdmin = user.role === 'admin'
  if (isAdmin) {
    for (const g of status.groups ?? []) {
      visibleGroupIds.add(g.id)
    }
  } else {
    for (const g of status.groups ?? []) {
      if (g.reservation?.kind === 'manual' && g.reservation.user === userId) {
        visibleGroupIds.add(g.id)
      }
    }
    for (const m of models) {
      if (m.enabled && m.group) {
        visibleGroupIds.add(m.group)
      }
    }
  }

  const isPaused = Boolean(user.pause)
  const exhaustedBudget = user.budgets?.find((b) => b.exhausted)
  const groups: MemberGroupStatus[] | undefined =
    status.groups && status.groups.length > 1
      ? status.groups
          .filter((g) => visibleGroupIds.has(g.id))
          .map((g) => {
            const gRes: MemberReservation | undefined = g.reservation
              ? {
                  kind: g.reservation.kind,
                  user_name: g.reservation.user_name,
                  until: g.reservation.until,
                  reason: g.reservation.reason,
                  in_use: g.reservation.in_use,
                  cooldown: g.reservation.cooldown,
                  is_mine: g.reservation.user === userId,
                  self_reserved: Boolean(g.reservation.self_reserved),
                }
              : undefined
            let access: MemberGroupStatus['access'] = 'allowed'
            let available = true
            let statusLabel = 'available'
            let reason = gRes?.reason
            if (status.maintenance.enabled) {
              access = 'waiting'
              available = false
              statusLabel = 'maintenance'
              reason = status.maintenance.reason
            } else if (gRes?.kind === 'manual') {
              access = gRes.is_mine ? 'holding_reservation' : 'waiting'
              available = gRes.is_mine
              statusLabel = gRes.is_mine ? 'holding_reservation' : 'reserved'
            } else if (gRes?.kind === 'auto' && !gRes.is_mine && !isAdmin) {
              access = 'waiting'
              available = false
              statusLabel = 'auto_reserved'
            } else if (isPaused) {
              access = 'paused'
              available = false
              statusLabel = 'paused'
              reason = user.pause?.reason
            } else if (gRes?.kind === 'auto' && gRes.is_mine) {
              access = 'holding_auto_reserve'
              available = true
              statusLabel = 'holding_auto_reserve'
            }
            if (available && exhaustedBudget) {
              available = false
              statusLabel = 'budget_exhausted'
              reason = `${exhaustedBudget.label} exhausted`
            }
            return {
              id: g.id,
              name: g.name,
              access,
              available,
              status: statusLabel,
              holder: gRes?.user_name,
              reason,
              concurrency: g.concurrency,
              reservation: gRes,
            }
          })
      : undefined

  const topReservation = groups
    ? groups.length === 1
      ? groups[0].reservation
      : undefined
    : reservation
  const topConcurrency = groups
    ? groups.length === 1
      ? { ...status.concurrency, counted: groups[0].concurrency.counted, max: groups[0].concurrency.max }
      : { ...status.concurrency, counted: 0, max: 0 }
    : status.concurrency

  return {
    version: status.version,
    now: status.now,
    auto_reserve_cooldown: status.auto_reserve_cooldown,
    me: {
      id: user.id,
      name: user.name,
      role: user.role,
      client: '',
      access: user.access,
      available_at: user.available_at,
      indefinite: user.indefinite,
      pause: user.pause,
      auto_reserve: user.auto_reserve,
      clients: user.clients,
      session_requests: user.session_requests,
      session_tokens: user.session_tokens,
      budgets: user.budgets,
    },
    maintenance: status.maintenance,
    upstream: {
      id: status.upstream.id,
      name: status.upstream.name,
      type: status.upstream.type,
      healthy: status.upstream.healthy,
      checked_at: status.upstream.checked_at,
      model_count: topCount,
    },
    upstreams,
    groups,
    concurrency: topConcurrency,
    reservation: topReservation,
    self_reservation: buildSelfReservation(status, userId, user.access, isPaused, user.self_reserve, groups, enabledCount, isAdmin),
    max_api_keys: 0,
    proxy_url: status.ui?.proxy_url,
    models,
    requests,
    active_users: activeUsers,
  }
}
