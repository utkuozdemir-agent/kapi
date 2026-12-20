import { formatGiB } from '../format'

interface ModelRuntimeLike {
  state: 'loaded' | 'loading' | 'unloaded'
  memory_bytes?: number
}

interface ModelRuntimeBadgeProps {
  runtime?: ModelRuntimeLike
}

export function ModelRuntimeBadge({ runtime }: ModelRuntimeBadgeProps) {
  if (!runtime) {
    return null
  }

  if (runtime.state === 'loaded') {
    const hasMem = runtime.memory_bytes !== undefined && runtime.memory_bytes >= 0
    const memLabel =
      hasMem && runtime.memory_bytes === 0
        ? ' · CPU'
        : hasMem
          ? ` · ${formatGiB(runtime.memory_bytes as number)}`
          : ''
    const title =
      hasMem && runtime.memory_bytes === 0
        ? 'Loaded in system RAM (0 bytes VRAM reported)'
        : hasMem
          ? `Loaded in memory (${formatGiB(runtime.memory_bytes as number)})`
          : 'Currently loaded in upstream memory'

    return (
      <span class="runtime-pill loaded num" title={title}>
        <span class="runtime-dot loaded" aria-hidden="true" />
        <span>Loaded{memLabel}</span>
      </span>
    )
  }

  if (runtime.state === 'loading') {
    return (
      <span class="runtime-pill loading" title="Loading into upstream memory">
        <span class="runtime-dot loading" aria-hidden="true" />
        <span>Loading</span>
      </span>
    )
  }

  return (
    <span class="runtime-pill unloaded" title="Not currently loaded in upstream memory">
      Cold
    </span>
  )
}
