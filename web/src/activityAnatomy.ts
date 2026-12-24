export interface AnatomySegment {
  key: 'queued' | 'ttft' | 'decode' | 'tail'
  label: string
  ms: number
  pct: number
}

// computeAnatomySegments splits a finished request into queued, TTFT,
// decode, and tail segments. Queue wait is measured before admission and
// must never be folded into TTFT or tail. TTFT and decode are clamped
// against the remaining total so the segments always sum to the total.
export function computeAnatomySegments(
  totalMs: number,
  ttftMs: number,
  decodeMs: number,
  queuedMs: number,
): AnatomySegment[] {
  const total = Math.max(0, totalMs)
  if (total <= 0) return []
  const queued = Math.min(Math.max(0, queuedMs), total)
  const ttft = Math.min(Math.max(0, ttftMs), total - queued)
  const decode = Math.min(Math.max(0, decodeMs), total - queued - ttft)
  const tail = Math.max(0, total - queued - ttft - decode)
  const segments: Array<[AnatomySegment['key'], string, number]> = [
    ['queued', 'Queued', queued],
    ['ttft', 'TTFT', ttft],
    ['decode', 'Decode', decode],
    ['tail', 'Tail', tail],
  ]
  return segments.map(([key, label, ms]) => ({ key, label, ms, pct: (ms / total) * 100 }))
}
