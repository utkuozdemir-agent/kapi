import type { components } from './api.gen'

export type Status = components['schemas']['Status']
export type User = components['schemas']['User']
export type Client = components['schemas']['Client']
export type Model = components['schemas']['Model']
export type ModelAccess = components['schemas']['ModelAccess']
export type UserModelAccessRule = components['schemas']['UserModelAccessRule']
export type ModelKind = components['schemas']['ModelKind']
export type ModelScores = components['schemas']['ModelScores']
export type ActiveRequest = components['schemas']['ActiveRequest']
export type Reservation = components['schemas']['Reservation']
export type Maintenance = components['schemas']['Maintenance']
export type ActivityPage = components['schemas']['ActivityPage']
export type ActivityEvent = components['schemas']['ActivityEvent']
export type ConfigSummary = components['schemas']['ConfigSummary']
export type Session = components['schemas']['Session']
export type ErrorPayload = components['schemas']['Error']

export class APIError extends Error {
  status: number
  code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'APIError'
    this.status = status
    this.code = code
  }
}

export async function apiRequest<T = void>(
  method: string,
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const headers: Record<string, string> = {}
  const init: RequestInit = { method, headers, signal }

  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }

  const res = await fetch(`/api/v1${path}`, init)
  if (res.status === 204) {
    return undefined as T
  }

  const contentType = res.headers.get('content-type') || ''
  if (!res.ok) {
    if (contentType.includes('application/json')) {
      try {
        const data = (await res.json()) as Partial<ErrorPayload>
        if (data.error?.message) {
          throw new APIError(res.status, data.error.code || 'error', data.error.message)
        }
      } catch (err) {
        if (err instanceof APIError) {
          throw err
        }
      }
    }
    const text = await res.text().catch(() => '')
    throw new APIError(res.status, 'error', text.trim() || res.statusText || `HTTP ${res.status}`)
  }

  if (contentType.includes('application/json')) {
    return (await res.json()) as T
  }

  return (await res.text()) as T
}

export function getStatus(signal?: AbortSignal): Promise<Status> {
  return apiRequest<Status>('GET', '/status', undefined, signal)
}

export function getSession(signal?: AbortSignal): Promise<Session> {
  return apiRequest<Session>('GET', '/session', undefined, signal)
}

export function getConfig(signal?: AbortSignal): Promise<ConfigSummary> {
  return apiRequest<ConfigSummary>('GET', '/config', undefined, signal)
}

export interface ActivityQuery {
  user?: string
  client?: string
  model?: string
  kind?: string
  endpoint?: string
  result?: 'all' | 'ok' | 'denied' | 'error'
  reason?: string
  since?: string
  until?: string
  sort?: 'newest' | 'oldest' | 'duration_desc'
  before?: number
  after?: number
  limit?: number
}

export function listActivity(query: ActivityQuery, signal?: AbortSignal): Promise<ActivityPage> {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined && value !== '') {
      params.set(key, String(value))
    }
  }
  const qs = params.toString()
  return apiRequest<ActivityPage>('GET', qs ? `/activity?${qs}` : '/activity', undefined, signal)
}

export function getActivity(id: number, signal?: AbortSignal): Promise<ActivityEvent> {
  return apiRequest<ActivityEvent>('GET', `/activity/${encodeURIComponent(String(id))}`, undefined, signal)
}
