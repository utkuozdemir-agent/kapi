import type { Status } from './api'
import type { MemberModel, MemberReservation, MemberStatus, SelfReservationConfig } from './portalApi'

function buildSelfReservation(status: Status, userId: string, access: string, selfReserveAllowed: boolean): SelfReservationConfig {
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
  } else if (access === 'paused') {
    blockedReason = 'Your access is currently paused.'
  } else if (status.users.find((u) => u.id === userId)?.budgets?.some((b) => b.exhausted)) {
    blockedReason = 'Your usage budget is exhausted.'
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
    concurrency: status.concurrency,
    reservation,
    self_reservation: buildSelfReservation(status, userId, user.access, user.self_reserve),
    max_api_keys: 0,
    proxy_url: status.ui?.proxy_url,
    models,
    requests,
    active_users: activeUsers,
  }
}
