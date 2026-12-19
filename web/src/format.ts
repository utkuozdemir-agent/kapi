import type { ModelScores } from './api'

export function formatAge(iso: string | undefined, nowMs: number): string {
  if (!iso) {
    return ''
  }
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) {
    return ''
  }
  const secs = Math.max(0, Math.floor((nowMs - ts) / 1000))
  if (secs < 60) {
    return `${secs}s ago`
  }
  if (secs < 3600) {
    return `${Math.floor(secs / 60)}m ago`
  }
  if (secs < 86400) {
    return `${Math.floor(secs / 3600)}h ago`
  }
  return `${Math.floor(secs / 86400)}d ago`
}

export function formatElapsedSince(iso: string, nowMs: number): string {
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) {
    return '0s'
  }
  return formatElapsedMs(Math.max(0, nowMs - ts))
}

export function formatElapsedMs(ms: number | undefined): string {
  if (ms === undefined || ms < 0) {
    return ''
  }
  if (ms < 1000) {
    return `${Math.round(ms)}ms`
  }
  const secs = Math.floor(ms / 1000)
  if (secs < 60) {
    return `${secs}s`
  }
  const mins = Math.floor(secs / 60)
  const rem = secs % 60
  return `${mins}m${rem < 10 ? '0' : ''}${rem}s`
}

export function formatCompactDuration(ms: number): string {
  const mins = Math.max(1, Math.round(ms / 60000))
  if (mins < 60) {
    return `${mins}m`
  }
  const hours = Math.floor(mins / 60)
  const remMins = mins % 60
  if (remMins === 0) {
    return `${hours}h`
  }
  return `${hours}h ${remMins}m`
}

export function formatClockWithRemaining(iso: string | undefined, nowMs: number): string {
  if (!iso) {
    return ''
  }
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) {
    return ''
  }
  const date = new Date(ts)
  const clock = date.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false })
  const rem = ts - nowMs
  if (rem < 60000) {
    return clock
  }
  return `${clock} (in ${formatCompactDuration(rem)})`
}

export function formatTimestamp(iso: string | undefined): string {
  if (!iso) {
    return ''
  }
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) {
    return iso
  }
  return date.toLocaleString([], {
    year: 'numeric',
    month: 'short',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  })
}

export function formatTokens(n: number | undefined): string {
  if (n === undefined || n === null) {
    return '0'
  }
  if (n >= 1_000_000) {
    return `${(n / 1_000_000).toFixed(1)}M`
  }
  if (n >= 1_000) {
    return `${(n / 1_000).toFixed(1)}K`
  }
  return String(n)
}

export function formatBytes(bytes: number): string {
  if (bytes >= 1024 * 1024) {
    return `${(bytes / (1024 * 1024)).toFixed(bytes % (1024 * 1024) === 0 ? 0 : 1)} MiB`
  }
  if (bytes >= 1024) {
    return `${(bytes / 1024).toFixed(0)} KiB`
  }
  return `${bytes} B`
}

export function upstreamTypeLabel(t: string | undefined): string {
  switch (t) {
    case 'omlx':
      return 'oMLX'
    case 'ollama':
      return 'Ollama'
    case 'vllm':
      return 'vLLM'
    case 'llamacpp':
      return 'llama.cpp'
    case 'lmstudio':
      return 'LM Studio'
    case 'sglang':
      return 'SGLang'
    default:
      return 'Upstream'
  }
}

export function scoreTone(score: number): 'ok' | 'info' | 'warn' | 'muted' {
  if (score >= 80) {
    return 'ok'
  }
  if (score >= 65) {
    return 'info'
  }
  if (score >= 50) {
    return 'warn'
  }
  return 'muted'
}

export function scoreTooltip(sc: ModelScores): string {
  const parts: string[] = []
  if (sc.overall !== undefined) {
    parts.push(`Overall ${sc.overall}/100`)
  }
  if (sc.coding !== undefined) {
    parts.push(`Coding ${sc.coding}/100`)
  }
  if (sc.general !== undefined) {
    parts.push(`General ${sc.general}/100`)
  }
  if (sc.rank && sc.scored_total && sc.scored_total >= 2) {
    parts.push(`Rank #${sc.rank} of ${sc.scored_total}`)
  }
  if (sc.source?.trim()) {
    parts.push(`Source: ${sc.source.trim()}`)
  }
  return parts.join(' · ')
}

export function denialReasonLabel(reason: string | undefined): string {
  switch (reason) {
    case 'reservation':
      return 'Reserved'
    case 'auto_reserve':
      return 'Auto-reserved'
    case 'paused':
      return 'Paused'
    case 'maintenance':
      return 'Maintenance'
    case 'model_disabled':
      return 'Model disabled'
    case 'server_busy':
      return 'Server busy'
    case 'unknown_identity':
      return 'Unknown identity'
    case 'aborted':
      return 'Aborted'
    case 'client_disconnected':
      return 'Disconnected'
    case 'upstream_error':
      return 'Upstream error'
    default:
      return reason || ''
  }
}
