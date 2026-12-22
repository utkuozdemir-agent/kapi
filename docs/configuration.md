# Configuration reference

`kapi` reads its declarative configuration once at startup. Runtime switches made in the control UI or the Control API (pauses, model toggles, access levels, capacity limits) are not configuration: they live in the state file, see [State file](#state-file).

Ready-to-use configs for common setups are in [examples/](../examples/):

- [single-host.yaml](../examples/single-host.yaml): one host, callers authenticate with API keys.
- [multi-upstream.yaml](../examples/multi-upstream.yaml): shared-hardware setup routing chat and image models to separate local servers.
- [secrets.yaml](../examples/secrets.yaml): the keys for it as a second `--config` file.
- [trusted-header.yaml](../examples/trusted-header.yaml): behind Tailscale Serve, callers need no API key.
- [helm-values.yaml](../examples/helm-values.yaml): values for the Helm chart in [charts/kapi](../charts/kapi/), with keys from a Kubernetes Secret.

## How configuration is loaded

Four layers are merged in this order, and a later layer wins:

1. Built-in defaults (listed in the tables below).
2. YAML files given with `--config`, in the order given. The flag is repeatable.
3. `KAPI_*` environment variables.
4. CLI flags, only the ones set explicitly.

Maps merge across layers, so one file can declare `clients.bob_default.user` and another can add `clients.bob_default.key`. Lists are replaced as a whole. The merged result must be complete: a client defined only through an environment variable still needs its `user`.

An unknown key stops startup with an error such as `'upstream' has invalid keys: retry_on_staus`, so a typo never goes unnoticed.

Memory sizes are numbers with a unit, for example `96GiB` or `104GB`. A number without a unit means bytes.

Durations are Go duration strings, for example `90s`, `10m` or `1h30m`. Optional day suffixes such as `30d` or `1d12h` are also accepted.

### Environment variables

An environment variable name is the key path in upper case, prefixed with `KAPI_`, with `__` (two underscores) between path segments. A single underscore stays part of the name, which is why user and client IDs may contain underscores:

| Key | Environment variable |
|---|---|
| `admin_listen` | `KAPI_ADMIN_LISTEN` |
| `upstream.api_key` | `KAPI_UPSTREAM__API_KEY` |
| `policy.default_member_access` | `KAPI_POLICY__DEFAULT_MEMBER_ACCESS` |
| `clients.bob_default.key` | `KAPI_CLIENTS__BOB_DEFAULT__KEY` |

Lists are comma-separated: `KAPI_UPSTREAM__RETRY_ON_STATUS=507,503`. Keys under `models` are upstream model IDs, which usually contain characters an environment variable name cannot hold, so set them in a file.

The variables Kubernetes injects for a Service named `kapi` or `kapi-*` (such as `KAPI_SERVICE_HOST` or `KAPI_PORT_8080_TCP_ADDR`) are ignored.

### CLI flags

| Flag | Key |
|---|---|
| `--config` | none, a YAML file to load (repeatable) |
| `--proxy-listen` | `proxy_listen` |
| `--trusted-proxy-listen` | `trusted_proxy_listen` |
| `--trusted-header` | `trusted_header` |
| `--admin-listen` | `admin_listen` |
| `--state-file` | `state_file` |
| `--demo` | none, starts in-memory mock upstreams and seeds 30 days of synthetic history |

## Listeners and state

| Key | Default | Meaning |
|---|---|---|
| `proxy_listen` | `:8080` | Address of the inference proxy. Callers authenticate with a client `key`, sent as `Authorization: Bearer <key>` or `x-api-key: <key>`. Identity headers are ignored here. |
| `trusted_proxy_listen` | empty | Address of the optional trusted-header proxy. Callers authenticate by the `trusted_header` an authenticating reverse proxy sets, matched against client `identity`. Set it together with `trusted_header`. Anyone who can reach this address can claim any identity, so bind it to loopback or isolate it with a `NetworkPolicy`. |
| `trusted_header` | empty | The header carrying the authenticated identity, for example `Tailscale-User-Login` or `Remote-User`. Headers such as `Authorization`, `Cookie` and `x-api-key` are refused. |
| `trusted_name_header` | empty | Optional header carrying a display name for auto-provisioned users, for example `Tailscale-User-Name` (RFC 2047 decoded when present once). Requires `trusted_proxy_listen` and `trusted_header`, must differ from `trusted_header`, and is stripped on outbound upstream requests. |
| `trusted_auto_provision` | `disabled` | Controls unknown identities on valid inference and portal page routes of `trusted_proxy_listen`: `disabled` (reject with `401`), `allow` (create an active `member` user in `state.yaml` under `runtime_users`), or `paused` (create a `member` user paused indefinitely until an admin resumes them). Switching back to `disabled` stops new onboarding while previously provisioned users remain active and deletable, matching `max_user_api_keys: 0`. Capped at `64` active provisioned users (`403 user_limit_reached` at cap, `503 provision_failed` on save failure). Deleting a user removes their runtime record and owned keys, and they can re-enroll if the reverse proxy still grants them access. Persistence requires a non-empty `state_file`. Requires `trusted_proxy_listen` and `trusted_header`. |
| `admin_listen` | `:9090` | Address of the control UI, the Control API (`/api/v1`), Prometheus `/metrics` and `/healthz`. It has no login, so keep it on a trusted network. |
| `state_file` | `state.yaml` | Path of the [state file](#state-file). The directory must be writable. |

The three addresses must differ. Run `kapi config print` with the same server flags to inspect a redacted configuration summary as JSON (omitting `models`) without starting listeners or touching `state_file` or SQLite.

## `storage`

Embedded pure-Go SQLite storage for normalized request events (metadata, timings, tokens, and denial reasons, never prompts, responses, or raw API keys). Policy state always stays separate in `state_file`, so a missing or damaged history database never stops inference or drops policy rules.

| Key | Default | Meaning |
|---|---|---|
| `path` | empty (`:memory:`) | Optional filesystem path for persistent request history in WAL mode, for example `/var/lib/kapi/events.db`. Empty or `:memory:` keeps events in memory only. Must differ from `state_file`. |
| `retention` | `30d` | How long request events are kept before periodic background pruning deletes older rows. Set to `0s` to disable time-based pruning. Accepts Go durations and day suffixes (`7d`, `30d`, `720h`). |

When `storage.path` is set, writes are batched asynchronously off the inference path and WAL is checkpointed cleanly on `SIGTERM` / `SIGINT`. External backup tools such as [Litestream](https://litestream.io/) can replicate the SQLite file as a sidecar without any backup code inside `kapi`.

## `upstream`

The OpenAI-compatible server `kapi` proxies to.

| Key | Default | Meaning |
|---|---|---|
| `url` | required unless `upstreams` is set | Base URL without `/v1`, for example `http://127.0.0.1:8000`. Must be `http` or `https`. |
| `api_key` | empty | Sent to the upstream as `Authorization: Bearer <api_key>` on every request, including model discovery. Only for upstreams that require a key. |
| `name` | empty | Display name in the control UI header. |
| `type` | empty | One of `omlx`, `ollama`, `vllm`, `llamacpp`, `lmstudio`, `sglang`, `generic`. Display label in the control UI, and enables optional read-only runtime telemetry for `omlx` (`GET /v1/models/status`), `ollama` (`GET /api/ps`, plus cached background `POST /api/show`), `lmstudio` (`GET /api/v0/models`), and `llamacpp` (router `status.value` in `/v1/models`). `generic`, `vllm`, `sglang`, and empty make no extra calls. |
| `default_model_kind` | empty | Fallback workload kind (`chat`, `embedding`, `image`, `audio`, `rerank`, `decision`) for models discovered from this upstream when neither `/v1/models` nor a backend adapter reports a kind. |
| `group` | `default` | Contention group ID for the primary upstream. Non-default groups must be declared under `groups`. |
| `max_concurrent_requests` | `0` | Default per-group cap on concurrent inference requests, `0` for no limit. Active users share it equally, see [How requests share a group](#how-requests-share-a-group). Overridden by `groups.<id>.max_concurrent_requests`. `/v1/embeddings` is exempt. |
| `queue_timeout` | `4m` | How long a request may wait in the queue before the caller gets `503 server_busy`. `0s` turns the queue off. Some clients time out after five minutes without an answer, so stay below that. Overridden by `groups.<id>.queue_timeout`. |
| `inject_stream_usage` | `true` | Adds `"stream_options": {"include_usage": true}` to streaming `/v1/chat/completions` and `/v1/completions` requests that do not set `stream_options`, so token usage can be counted. The rest of the request body is forwarded untouched. |
| `strip_model_prefixes` | `[]` | Prefixes removed from the requested `model` before forwarding, for clients that insist on a provider prefix such as `openai/`. The first matching prefix is removed and metrics use the stripped name. |
| `retry_on_status` | `[507]` | Upstream statuses (400 to 599) that mean memory pressure. A request which gets one goes back into the queue and starts again when no other request is running in the group. When the upstream rejects it again, the caller gets the error. Has no effect while the queue is off. |
| `header_timeout` | `5m` | Longest wait for the upstream's response headers, which covers model loading and prompt processing. |
| `stream_write_timeout` | `15m` | Longest time a single write to the caller may take. A caller that stops reading for longer is disconnected and its upstream request cancelled. |
| `max_body_bytes` | `33554432` (32 MiB) | Largest accepted request body, in bytes. Also caps JSON-buffered upstream responses (non-JSON streams pass through unbuffered). |

## `upstreams`

Optional map of additional upstreams sharing global `max_body_bytes` and global `strip_model_prefixes` (for example dedicated image-generation servers running next to an LLM server, or a second machine running Ollama). Each entry supports `name`, `type`, `url`, `api_key`, `group`, `default_model_kind`, `inject_stream_usage`, `header_timeout`, `stream_write_timeout`, and `retry_on_status`. Only `inject_stream_usage`, `header_timeout`, `stream_write_timeout`, and `retry_on_status` inherit from `upstream` when omitted, while `type`, `api_key`, and `default_model_kind` must be set per upstream. Omitting `group` places the upstream in the implicit `"default"` contention group. Any non-default `group` must be declared under `groups`. `GET /v1/models` serves the merged catalog from the latest healthy discovery snapshot (falling back to a live probe only when no healthy snapshot is cached, and preserving last-known routes internally if one upstream fails a refresh). Duplicate model IDs across upstreams stay in an ordered candidate list (honoring `models.<id>.upstream` first, then `ResolvedUpstreams()` order), and inference routes to the first healthy candidate without contention spillover. Keys follow the same lowercase underscore rule as user and client IDs, and `default` is reserved when `upstream.url` is set. See `examples/multi-host.yaml` for a multi-host example.

## `groups`

Optional map of contention groups that keep the queue, the memory limit and `max_concurrent_requests` separate for each physical host. Every non-default `upstreams.<id>.group` must be declared here, and unused entries fail config validation.

| Key | Default | Meaning |
|---|---|---|
| `name` | group ID | Display name shown in the UI and denial messages. |
| `max_concurrent_requests` | `upstream.max_concurrent_requests` | Maximum concurrent counted inference requests in this group (`0` for unlimited). `/v1/embeddings` is exempt. |
| `queue_timeout` | `upstream.queue_timeout` | How long a request may wait in the queue of this group. `0s` turns the queue off. |
| `turn_duration` | `30s` | How long a user keeps their models in memory while a request of another user waits for that memory. A longer turn loses less time to loading models and makes the others wait longer. |
| `memory` | reported by the upstream | Memory which all models of this group can use together, for example `96GiB`. Without it, only models on the same upstream are added up, against the limit which that upstream reports. |

### How requests share a group

[ADR 0016](adr/0016-fair-turns-instead-of-auto-reserve.md) has the details and the reasons.

- A request starts when its model fits into memory beside the models which are in use. All of them together may take up to 90% of the memory limit. When a size or the limit is unknown, the request starts, and the upstream decides.
- When the model does not fit, the request waits, and users take turns. A running request is never interrupted.
- When `max_concurrent_requests` is reached, requests wait for a free slot. Active users with the same access level share the slots equally, and a user who is alone can use all of them.
- Up to `32` requests can wait per group, and all waiting request bodies together are limited to `64 MiB`. More requests get `503 server_busy`.
- An admin can set the access level of a user (low, normal, high, top or exclusive) in the control UI, with `kapi ctl user access`, or with `PUT /api/v1/users/{user}/access-level`. Requests of a higher level go first. High, top and exclusive end after the chosen duration (two hours by default), or 15 minutes after the user's last request. High and top can also stay until an admin changes them (`indefinite`).
- A user who has waited for half of `queue_timeout` gets the next turn, whatever their level is. With a `queue_timeout` below about two minutes, requests can fail before their turn comes.
- Only `omlx` upstreams report a memory limit. For all others, set `memory` here, otherwise nothing waits for memory.

With `queue_timeout: 0s` nothing waits. Only `max_concurrent_requests` applies then, and models which do not fit into memory together can fail with the error of the upstream.

## `policy`

| Key | Default | Meaning |
|---|---|---|
| `default_member_access` | `deny` | Whether a model is open to `member` users when `kapi` sees it for the first time. `allow` or `deny`. The result is saved in the state file, so a later change here only applies to new models. An admin can change every model in the control UI. Admins can always use every model. |
| `max_user_api_keys` | `0` | Maximum number of self-service API keys each user may create from the member portal. `0` disables creating new keys (existing keys remain usable and revocable). Paused users cannot create new keys. Keys authenticate only on `--proxy-listen`, so offboarding a user from your trusted auth proxy also requires revoking their keys or removing the user from config. |
| `activity_buffer_size` | `1000` | Maximum recent requests kept when `storage.path` is empty (in-memory mode), up to `10000`. `0` means the default. Disk-backed deployments use `storage.retention` instead. |
| `budgets` | `{}` | Optional map of rolling active-time budgets across all models. The usage of every user is counted. Each entry takes `window` (whole minutes, at least `1m`, supports `d` such as `7d`), `max_active_time` (positive duration), and `enforce` (default `true`). When a budget is used up, requests of `member` users are blocked by default. With `enforce: false` they continue by default, and the usage can go above 100%. `admin` users are not blocked by default. An admin can change this for each user and budget in the control UI, with `kapi ctl user enforce-budget`, or with `PUT /api/v1/users/{user}/budgets/{budget}`. Changing the default keeps the settings which were stored for single users. Setting a user back to the current default removes the stored one. Active time sums elapsed request duration per request, approximately matching the Usage tab's `Active Compute` metric. When `storage.path` is on disk and `storage.retention` is positive, retention must be at least the longest budget window. With `:memory:` storage, budgets reset on restart. |

## `mcp`

Controls the optional stateless Streamable HTTP MCP endpoint (`/mcp`) mounted on `--admin-listen`. It is never mounted on `--proxy-listen` or `--trusted-proxy-listen`, and rejects any request carrying an `Origin` header with `403`.

| Key | Default | Meaning |
|---|---|---|
| `mode` | `disabled` | `disabled`, `read_only`, or `read_write`. `read_only` filters `/mcp` to read-only tools as an agent safety guard against accidental mutations, while `read_write` also exposes mutation tools routed through the Control API. It is not a network authorization boundary because direct access to the loginless `/api/v1` endpoints remains available on `--admin-listen`. |

## `users`

A map from user ID to user. IDs are lowercase letters and digits, with single underscores between words (`alice`, `team_bot`). At least one user is required.

| Key | Default | Meaning |
|---|---|---|
| `name` | required | Display name, unique across users. |
| `role` | required | `admin` or `member`. Admins can use every model and are not blocked by budgets by default. In the queue they are treated like everyone else. Members see only the models enabled for them. |

## `clients`

A map from client ID to client. A client is one way a user calls `kapi`, for example a coding agent or a chat UI, and gets its own key so it can be told apart in metrics and revoked alone. IDs follow the same rule as user IDs. At least one client is required.

| Key | Default | Meaning |
|---|---|---|
| `user` | required | The ID of the user this client belongs to. |
| `key` | empty | API key for `proxy_listen`. Unique across clients. Keep it out of the main file, see the [examples](../examples/). |
| `identity` | empty | Value of `trusted_header` that identifies this client on `trusted_proxy_listen`, compared case-insensitively. Unique across clients. |
| `model_kinds` | empty (all) | Optional list of workload kinds (`chat`, `embedding`, `image`, `audio`, `rerank`, `decision`) to include in `GET /v1/models` and `/openai/v1/models` for this client. Inference requests are unaffected. Applies to `admin` static clients too, after the member disabled-model filter. Empty or omitted returns all kinds. Aliases are normalized (for example `llm` or `vlm` to `chat`, `tts` or `stt` to `audio`) and unknown values fail validation. Models whose kind is not yet resolved default to `chat` so they remain visible to `[chat]` clients. Because Ollama and LM Studio detect kind through background polling, pin non-chat models with `models.<id>.kind` if poll outages must not temporarily classify them as `chat`. Portal-created API keys and auto-provisioned trusted-header clients are unfiltered. |

A client needs a `key`, an `identity`, or both. A client with only an `identity` requires `trusted_proxy_listen`.

## `models`

Optional metadata, keyed by model ID exactly as the upstream reports it in `/v1/models`. It does not decide which models exist or who may use them.

| Key | Default | Meaning |
|---|---|---|
| `memory` | reported by the upstream | Memory which the model takes when it is loaded, for example `38GiB`. Set it when the upstream does not report the size, or reports a wrong one. |
| `kind` | auto-detected | Optional workload kind override: `chat`, `embedding`, `image`, `audio`, `rerank`, or `decision`. Precedence: `models.<id>.kind`, then `model_type`/`type` from `/v1/models`, then backend adapter kind (Ollama `/api/show`, LM Studio `/api/v0/models`), then `default_model_kind`, then `chat`. |
| `upstream` | automatic | Optional upstream ID pin. When multiple upstreams advertise this model ID, the pinned upstream moves to index 0 of the candidate list. |
| `url` | empty | Link for the model's name. Without it, an ID shaped like `org/name` links to Hugging Face, and other IDs use `ui.model_url_template`. |
| `tags` | `[]` | Short labels shown next to the model, at most 6 of at most 24 characters each. |
| `scores.overall` | none | Score from 0 to 100. The tooltip also shows the model's rank among the scored models. |
| `scores.coding` | none | Score from 0 to 100. |
| `scores.general` | none | Score from 0 to 100. |
| `scores.source` | empty | Where the scores come from, at most 60 characters, shown in the tooltip. |
| `scores.url` | empty | Optional HTTP or HTTPS link to the model's benchmark page, opened when clicking the score pills. |
| `context_window` | discovered | Optional positive token limit override, used by the client configs in the `Connect` tab and returned by `GET /v1/models` as `context_length`. `kapi` does not enforce it. When omitted, `kapi` uses only served context lengths from `/v1/models` (`context_window`, `max_model_len`, `context_length`, `meta.n_ctx`) and backend adapters (Ollama `/api/ps` `context_length` or Modelfile `num_ctx`, LM Studio `loaded_context_length`), never training or maximum limits. |
| `max_output_tokens` | none | Optional positive output token limit, used by the OpenCode and Claude Code configs in the `Connect` tab and returned by `GET /v1/models` as `top_provider.max_completion_tokens`. `kapi` does not enforce it. Must not exceed `context_window` when both are set. |
| `capabilities.tools` | auto-detected | Optional boolean indicating tool-calling support, used by the generated OpenCode configs and by `supported_parameters` in `GET /v1/models`. Auto-detected from Ollama `/api/show` and LM Studio `/api/v0/models` when omitted. Explicit `true` or `false` overrides detection. |
| `capabilities.reasoning` | auto-detected | Optional boolean indicating reasoning support, used by the generated OpenCode configs and by `supported_parameters` in `GET /v1/models`. Auto-detected from Ollama `/api/show` and LM Studio `/api/v0/models` when omitted. Explicit `true` or `false` overrides detection. |
| `capabilities.vision` | auto-detected | Optional boolean indicating image input support, used by the generated OpenCode configs and by `architecture.input_modalities` in `GET /v1/models`. Auto-detected from `oMLX` `model_type: "vlm"`, `llama.cpp` `architecture.input_modalities`, Ollama `/api/show`, and LM Studio `/api/v0/models` when omitted. Explicit `true` or `false` overrides detection. |

```yaml
models:
  qwen3-coder-30b:
    url: https://example.com/models/qwen3-coder
    tags: [coding, fast]
    context_window: 131072
    max_output_tokens: 32768
    capabilities:
      tools: true
      reasoning: true
    scores:
      overall: 72
      coding: 81
      source: Example leaderboard, May 2026
      url: https://example.com/benchmarks/qwen3-coder
```

## `ui`

| Key | Default | Meaning |
|---|---|---|
| `dashboard_url` | empty | Adds a Grafana button to the control UI header. Query parameters and fragments are preserved, so do not place secrets in this URL. |
| `proxy_url` | empty | Adds a button that copies this proxy base URL, for handing to users. Query parameters and fragments are preserved, so do not place secrets in this URL. |
| `model_url_template` | empty | Link for models without their own `url`. `{id}` (or `{{.ID}}`) is replaced by the URL-escaped model ID, for example `https://ollama.com/library/{id}`. |

## State file

The state file holds what changes at runtime: maintenance mode, user Pauses, per-model member toggles (`model_member_enabled`, `model_member_changed_at`), per-user per-model access overrides (`user_model_access`), access levels with their end time, if they have one (`access_levels`), budgets which are enforced differently for a user (`budget_enforced`), capacity overrides (`group_capacity_overrides`), portal API key metadata/hashes (`runtime_clients`), and auto-provisioned users (`runtime_users`). `kapi` rewrites it atomically on every change and reads it at startup, so these survive a restart. Change it through the control UI or the Control API, not by hand. The queue and the turns are kept in memory only.
