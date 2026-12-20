# Optional Upstream Runtime Telemetry

`kapi` supports optional, read-only runtime telemetry keyed off the existing `upstream.type` field (`omlx`, `ollama`, `lmstudio`, and `llamacpp`). No new configuration keys are added, and `generic`, `vllm`, `sglang`, or unset types make zero extra HTTP calls.

## Rationale

Local shared-hardware inference servers know which models are currently resident in memory versus cold on disk and (for `oMLX` and `Ollama`) how much memory is in use. Consistent with [ADR 0001](0001-direct-upstream-proxy.md), this telemetry is strictly read-only and never sends vendor control mutations (load, unload, or evict), so admins can spot memory pressure and members can pick warm models without coupling `kapi` to a single server API.

## Design Invariants

- **Read-only and best-effort:** Telemetry never mutates backend state, never blocks inference or client `GET /v1/models`, and never marks an upstream unhealthy when `/v1/models` succeeded.
- **One endpoint per polled upstream:**
  - `omlx`: `GET /v1/models/status` (joined on `model_alias` when present, otherwise `id`). Models absent from the status list or missing an explicit `loaded`/`is_loading` state have unknown residency rather than `unloaded`.
  - `ollama`: `GET /api/ps` (requiring a `models` array and using `size_vram` strictly, preserving explicit `0` for CPU-only models without falling back to `size`). Models absent from `/api/ps` are `unloaded`.
  - `lmstudio`: `GET /api/v0/models` (`state: "loaded"` or `"not-loaded"`).
  - `llamacpp`: parses `data[].status.value` best-effort during the existing `/v1/models` discovery refresh (`60s` interval, zero extra HTTP calls, never failing discovery on unfamiliar `status` shapes). No `/slots` probe is sent because it can trigger wake-up or autoload in `llama.cpp`.
- **Independent polling loop:** One sequential `10s` background ticker (`5s` per-poll timeout, `4 MiB` body cap) runs per polled upstream (`omlx`, `ollama`, `lmstudio`) in both normal and `--demo` modes. No post-inference hook triggers polling. `llamacpp` refreshes with model discovery and clears cached residency on discovery failure.
- **Ephemeral state and clear-on-error:** `policy.Engine` stores runtime snapshots in a separate ephemeral map from `upstreamHealth`, never persisted to `state.yaml`, keyed by `(upstreamID, advertisedModelID)` and joined through `ModelUpstreams` at snapshot time so duplicate model IDs across upstreams never collide. On poll failure, previous memory and model residency readings are replaced immediately with `{Error: msg}`, causing Prometheus `MustNewConstMetric` series to disappear until the next successful poll.
- **Portal privacy boundary:** `/api/v1/me/status` includes disabled models with `enabled: false` and `runtime` omitted (plus `admin_only: true` for admin callers when turned off for members). `runtime.state` (`loaded`, `loading`, or `unloaded`) is exposed only on enabled `MemberModel` rows, with no `MemberUpstream.runtime` aggregate memory or raw loaded count, preventing disabled model residency from leaking. Admitted requests may copy the model's last polled in-memory residency label into SQLite `request_events.runtime_state` (migration v3) strictly for warm vs cold TTFT reporting on models the caller was already allowed to invoke, without extra backend calls or mutations. `GET /v1/models`, `MemberUpstream.model_count`, and `/api/v1/shared/usage` stay filtered to enabled models only.
- **Minimal UI:** Inline residency badges appear next to model names and a neutral memory bar appears on the admin Overview only when an upstream reports memory or a telemetry error. `generic` upstreams render zero extra chrome.
