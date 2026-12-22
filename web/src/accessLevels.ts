import type { ActiveRequest, GroupStatus, Status, UserAccessLevel } from './api'

export type AccessLevel = UserAccessLevel['level']

export const ACCESS_LEVELS: AccessLevel[] = ['low', 'normal', 'high', 'top', 'exclusive']

export function accessLevelLabel(level: AccessLevel): string {
  return level.charAt(0).toUpperCase() + level.slice(1)
}

export function accessLevelTone(level: AccessLevel): string {
  switch (level) {
    case 'high':
      return 'info'
    case 'top':
      return 'top'
    case 'exclusive':
      return 'exclusive'
    default:
      return 'muted'
  }
}

export function accessLevelHint(level: AccessLevel): string {
  switch (level) {
    case 'low':
      return 'For background jobs. Requests can wait longer while the server is busy. This level stays until you change it.'
    case 'high':
      return 'For work which should not wait long. The model stays loaded, even when others need the RAM.'
    case 'top':
      return 'For urgent work, starts as soon as there is room. The model stays loaded, even when others need the RAM.'
    case 'exclusive':
      return 'Only this user can start requests. Running requests of other users finish, new ones wait or are rejected.'
    default:
      return 'The default. Users take turns when their models do not fit into RAM together.'
  }
}

export function isRaised(level: AccessLevel): boolean {
  return level === 'high' || level === 'top' || level === 'exclusive'
}

export function accessLevelOf(group: GroupStatus | undefined, userId: string): UserAccessLevel | undefined {
  return group?.access_levels?.find((l) => l.user === userId)
}

// Highest level first, as the API returns them.
export function raisedAccessLevels(group: GroupStatus | undefined): UserAccessLevel[] {
  return (group?.access_levels ?? []).filter((l) => isRaised(l.level))
}

// The requests which "Abort requests" stops. The same rule is in AbortRequestsInGroup in internal/policy.
export function abortableRequests(status: Status, groupId?: string): ActiveRequest[] {
  const groups = status.groups ?? []
  const requests = status.requests.filter((r) => !groupId || r.group === groupId)
  if (status.maintenance.enabled) {
    return requests
  }
  return requests.filter((r) => {
    const group = groups.length === 1 ? groups[0] : groups.find((g) => g.id === r.group)
    const raised = raisedAccessLevels(group)
    const kept = raised[0]?.level === 'exclusive' ? raised.slice(0, 1) : raised
    return !kept.some((l) => l.user === r.user)
  })
}
