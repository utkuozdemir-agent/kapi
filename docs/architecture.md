# kapi Architecture Specification

`kapi` is a standalone, single-binary Go reverse proxy, access control panel, and Prometheus telemetry exporter for sharing a personal or homelab OpenAI-compatible AI server (`oMLX`, `Ollama`, `vLLM`, `llama.cpp`, `LM Studio`, `SGLang`) with a small group of people.

Domain terms (**User**, **Client**, **Upstream**, **Model**, **Reservation**, **Auto-Reserve**, **Pause**) are defined in [GLOSSARY.md](../GLOSSARY.md). Rationale for major decisions lives in [docs/adr/](adr/).

## 1. Listeners

- `--proxy-listen :8080`: API-key inference routes (`/v1/*`, `/openai/v1/*`) and `/healthz` only.
- `--trusted-proxy-listen`: Optional header-authenticated inference routes plus the member self-service portal (`/`, `/activity`, `/usage`) and member portal API (`/api/v1/me/*`, `/api/v1/shared/usage`, spec in `api/portal/openapi.yaml`).
- `--admin-listen :9090`: Loginless control UI (`/`), the Control API (`/api/v1`, spec in `api/openapi.yaml`, ADR 0008), Prometheus `/metrics`, and `/healthz`.

Admin routes and `/metrics` are never mounted on proxy listeners, and `/api/v1/me/*` routes are never mounted on the admin or API-key proxy listeners.

## 2. Configuration & State

Declarative configuration uses pure `koanf/v2` layering:
1. Built-in struct defaults.
2. Repeatable `--config` YAML files (for example a non-secret ConfigMap plus a mounted secrets YAML).
3. Standard `koanf/providers/env/v2` (`KAPI_` prefix, `TransformFunc` stripping `KAPI_`, lowercasing, and replacing `__` with `.`), plus `mapstructure.StringToSliceHookFunc(",")` and `ErrorUnused: true`.
4. CLI flags (`--proxy-listen`, `--admin-listen`, `--state-file`).

`users` and `clients` are maps keyed by lowercase underscore-safe IDs (`^[a-z0-9]+(_[a-z0-9]+)*$`). `Validate()` fails fast if neither `upstream.url` nor `upstreams` is configured, if any `user.name` is empty or duplicated, if any client has neither `key` nor `identity` (or duplicates one), or if any client references an unknown user. `api_key` is optional so keyless local servers (`Ollama`, `llama.cpp`) work out of the box.

Runtime UI state persists atomically (temp file + rename) to `--state-file` (`state.yaml`): manual **Reservation** `(user_id, start_at, end_at)` (absent `end_at` means indefinite), per-**User** **Pause** `(until, reason)` (absent `until` means indefinite), per-**Model** `member_enabled` map, `user_model_access` per-**User** per-**Model** overrides (`allow` / `deny`), and per-**User** **Auto-Reserve** on/off and cooldown overrides. Active **Auto-Reserve** timers stay ephemeral in memory. Normalized request events are stored separately in embedded pure-Go SQLite (ADR 0010).

## 3. Proxy & Protocol Handling

- **Client auth**: Constant-time lookup on `Authorization: Bearer <key>` or `x-api-key: <key>`. Upstream requests receive `Authorization: Bearer <upstream.api_key>` when `upstream.api_key` is set.
- **Strict route allowlist**: Defined in `internal/proxy/routes.go` (`GET /v1/models`, `GET /v1/kapi/status`, `POST /v1/chat/completions`, `/v1/responses`, `/v1/completions`, `/v1/embeddings`, `/v1/messages`, `/v1/audio/transcriptions`, `/v1/audio/speech`, `/v1/rerank`, `/v1/systemone` for oMLX System One / TypeSafe decision models, `/v1/images/generations`, `/v1/images/edits`), with optional `/openai` prefix strip (`/openai/v1/*` -> `/v1/*`). All other paths return `404`.
- **Body handling**: Buffer inference POSTs up to `max_body_bytes` (`32 MiB` default) to decode `{model, stream, stream_options}` (or extract multipart `model` with pre-trim length validation). Forward the original bytes untouched except when `inject_stream_usage: true`, `"stream": true`, endpoint allows stream splicing, and `stream_options` is absent, in which case splice `,"stream_options":{"include_usage":true}` before the closing `}` without re-marshaling JSON.
- **Streaming**: Zero-buffering SSE and non-token response pass-through with `http.Flusher` per chunk, `http.Client.Timeout: 0`, `ResponseHeaderTimeout` (`5m`), per-chunk `SetWriteDeadline` (`15m`), and immediate upstream context cancellation on client disconnect.
- **Usage normalization**: `kapi_input_tokens_total` records total prompt tokens (cached + uncached) across all protocols. For `/v1/messages`, merge non-nil fields across `message_start` and `message_delta` and compute `input_tokens + cache_creation_input_tokens + cache_read_input_tokens`. For `/v1/responses`, handle both `response.completed` and `response.incomplete`. Record TTFT, decode seconds, and `kapi_stream_output_tokens_total` on streaming responses only (first to last content, reasoning, or tool-call delta).
- **Logging**: Structured JSON metadata logs via `slog` (never logging prompts, answers, or API keys).

## 4. Policy Engine

Evaluated atomically under one lock against `time.Now()` for the selected upstream's contention **Group** (ADR 0013):
0. Global maintenance drain mode (`503`).
1. Active manual **Reservation** on the target group (exclusive to holder, even when an `admin` reserves for a `member`; overrides **Auto-Reserve** and the holder's own **Pause** on that group only). Non-holders get `503`.
2. Active **Auto-Reserve** on the target group. Non-holders get `503`.
3. **Pause** (manual **Reservation** holder exempt only on the reserved group, timed or indefinite). Paused users get `503`.
4. **Model** member access (`admin` exempt; `member` users including reservation holders require model enabled). Denied requests get `403`.
4.25. Rolling active-time **Budgets** (`admin` exempt; manual **Reservation** holder not exempt). Exhausted budgets get `429`.
4.5. **Group Concurrency** (`groups.<id>.max_concurrent_requests`, defaulting to `upstream.max_concurrent_requests`; `/v1/embeddings` exempt). Overflow requests get `503` (`server_busy`) with jittered `Retry-After` (`< 60s`) and IETF `RateLimit` headers.
5. Post-admission **Auto-Reserve**: only after Steps 0 to 4.5 pass for an eligible **Client** (`clients.<id>.auto_reserve: true`) on a group with `groups.<id>.auto_reserve: true`, on a non-exempt route and non-utility model kind (`embedding`, `rerank`, `decision`), when the **User** is not switched off at runtime and no manual **Reservation** is active on that group, does it acquire or extend **Auto-Reserve** for `auto_reserve_cooldown`.

Policy-generated `503` denials include `x-should-retry: false` and omit multi-hour `Retry-After` headers. On configured `retry_on_status` (default `[507]`) before response bytes are forwarded while other users in the same group have active requests, an `auto_reserve` client waits up to `drain_retry_timeout` (aborting on client disconnect) for conflicting requests in that group to finish, rechecks admission, and retries with brief 250ms backoff.

## 5. Prometheus Metrics & Monitoring Templates

A custom Prometheus collector emits fresh snapshots on every scrape (zero stale label churn):
- `kapi_reservation_state` (`0=open`, `1=auto_reserve`, `2=reservation`)
- `kapi_reservation_until_timestamp_seconds` (`0=open`, `-1=indefinite`, `>0=unix seconds`)
- `kapi_user_access_state{user}` (`0=allowed`, `1=holding_reservation`, `2=holding_auto_reserve`, `3=denied_reservation`, `4=denied_auto_reserve`, `5=denied_blocked`, `6=denied_blocked_indef`)
- `kapi_user_available_at_timestamp_seconds{user}` (`0=now`, `-1=indefinite`, `>0=unix seconds`)
- `kapi_model_member_enabled{model}` (`0`/`1`)
- `kapi_model_loaded{upstream, model}` (`1=loaded`, `0=loading or unloaded`)
- `kapi_active_requests{user, client, model}`
- `kapi_request_active_seconds_total{user, client, model}` (completed + elapsed in-flight)

When multiple contention groups are configured, five additive gauges are also emitted:
- `kapi_group_reservation_state{group}` (`0=open`, `1=auto_reserve`, `2=reservation`)
- `kapi_group_reservation_until_timestamp_seconds{group}` (`0=open`, `-1=indefinite`, `>0=unix seconds`)
- `kapi_group_max_concurrent_requests{group}`
- `kapi_group_active_requests{group}`
- `kapi_group_user_access_state{group, user}` (`0` to `6`, same encoding as `kapi_user_access_state`)

Inference counters and histograms (`kapi_requests_total`, `kapi_input_tokens_total`, `kapi_cache_read_input_tokens_total`, `kapi_output_tokens_total`, `kapi_stream_output_tokens_total`, `kapi_decode_seconds_total`, `kapi_ttft_seconds`, `kapi_request_duration_seconds`, `kapi_denied_requests_total`) normalize unrecognized models to `model="unknown"`.

Generic Grafana Admin and Shared dashboards, `monitoring/generate-shared.sh` (recursive fail-closed stripper), `monitoring/pricing.vmrule.yaml`, and `monitoring/power.vmrule.yaml` ship alongside the binary.
