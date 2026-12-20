import type { Status } from '../api'
import { formatGiB, upstreamTypeLabel } from '../format'
import { InfoTip } from './InfoTip'

interface UpstreamRuntimePanelProps {
  status: Status
}

export function UpstreamRuntimePanel({ status }: UpstreamRuntimePanelProps) {
  const list =
    status.upstreams && status.upstreams.length > 0 ? status.upstreams : [status.upstream]
  const reporting = list.filter((u) => Boolean(u.runtime))
  if (reporting.length === 0) {
    return null
  }

  return (
    <section class="panel" aria-label="Upstream runtime">
      <div class="panel-head">
        <h2 class="panel-title">
          Upstream Runtime
          <InfoTip
            text="Read-only residency and memory telemetry polled from supported upstreams (oMLX, Ollama, LM Studio, llama.cpp). Never affects routing or admission."
            label="About upstream runtime"
          />
        </h2>
      </div>
      <div class="upstream-runtime-list">
        {reporting.map((u, idx) => {
          const rt = u.runtime!
          const id = u.id ?? (idx === 0 ? 'default' : `upstream-${idx}`)
          const label = u.name || id
          const modelsForUpstream = status.models.filter((m) => (m.upstream ?? 'default') === id)
          const knownModels = modelsForUpstream.filter((m) => Boolean(m.runtime))
          const allKnown =
            modelsForUpstream.length > 0 && knownModels.length === modelsForUpstream.length
          const loadedCount = knownModels.filter((m) => m.runtime?.state === 'loaded').length
          const loadingCount = knownModels.filter((m) => m.runtime?.state === 'loading').length
          const used = rt.memory_used_bytes
          const limit = rt.memory_limit_bytes
          const hasLimit = used !== undefined && limit !== undefined && limit > 0
          const rawPct = hasLimit ? (used / limit) * 100 : 0
          const barPct = hasLimit ? Math.max(0, Math.min(100, rawPct)) : 0
          const memUnit = u.type === 'ollama' ? 'VRAM' : 'memory'

          return (
            <div key={id} class="upstream-runtime-row">
              <div class="upstream-runtime-meta">
                <div class="upstream-runtime-name">
                  <span class="cell-main">{label}</span>
                  {u.type && <span class="pill">{upstreamTypeLabel(u.type)}</span>}
                </div>
                {!rt.error && knownModels.length > 0 ? (
                  <span class="muted upstream-runtime-sub num">
                    {allKnown
                      ? `${loadedCount} / ${modelsForUpstream.length} loaded`
                      : `${loadedCount} reported loaded`}
                    {loadingCount > 0 ? ` · ${loadingCount} loading` : ''}
                  </span>
                ) : null}
              </div>

              <div class="upstream-runtime-meter">
                {rt.error ? (
                  <span class="muted mono upstream-runtime-err" title={rt.error}>
                    {rt.error}
                  </span>
                ) : hasLimit ? (
                  <>
                    <div
                      class="memory-track"
                      role="progressbar"
                      aria-label={`${label} memory`}
                      aria-valuemin={0}
                      aria-valuemax={100}
                      aria-valuenow={Math.round(barPct)}
                    >
                      <div class="memory-fill" style={{ width: `${barPct}%` }} />
                    </div>
                    <span class="upstream-runtime-mem num">
                      {formatGiB(used)} / {formatGiB(limit)}{' '}
                      <span class="muted">({Math.round(rawPct)}%)</span>
                    </span>
                  </>
                ) : used !== undefined ? (
                  used === 0 && loadedCount > 0 && u.type === 'ollama' ? (
                    <span class="upstream-runtime-mem muted">CPU only</span>
                  ) : (
                    <span class="upstream-runtime-mem num">
                      {formatGiB(used)} <span class="muted">{memUnit}</span>
                    </span>
                  )
                ) : null}
              </div>
            </div>
          )
        })}
      </div>
    </section>
  )
}
