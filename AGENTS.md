# kapi agent guide

This is the timeless knowledge base for humans and agents working in `kapi`. Keep it current: prefer pointers over copies and invariants over inventories. Domain vocabulary lives in `GLOSSARY.md`, and architectural rationale lives in `docs/adr/`.

## What this repo is

`kapi` (*kapı*, Turkish for door) is a single-binary Go reverse proxy, access control panel, and Prometheus telemetry exporter for sharing a personal or homelab OpenAI-compatible AI server (`oMLX`, `Ollama`, `vLLM`, `llama.cpp`, `LM Studio`, `SGLang`) with a small group of trusted people.

## Core invariants

- **Direct proxy, single source of truth (ADR 0001):** `kapi` proxies directly to one OpenAI-compatible **Upstream** and parses SSE/JSON usage, cached prompt tokens, TTFT, and decode seconds itself. It never logs prompts, responses, or API keys.
- **Split listeners (ADR 0002, ADR 0007):** `--proxy-listen :8080` serves API-key inference routes (`/v1/*`, `/openai/v1/*`, `/healthz`) only and ignores identity headers. Optional `--trusted-proxy-listen` + `--trusted-header` serves strictly header-authenticated inference routes wrapped in `http.NewCrossOriginProtection()`, isolated by `NetworkPolicy` or loopback. `--admin-listen :9090` serves the loginless control UI (`/`), Prometheus `/metrics`, and `/healthz`. Never mount admin routes on a proxy listener.
- **Atomic policy admission (ADR 0003, ADR 0004):** Evaluate manual **Reservation**, **Auto-Reserve**, **User Access** (manual **Reservation** holder exempt), **Model** member access (`admin` exempt), and optional `upstream.max_concurrent_requests` (`/v1/embeddings` exempt) under one lock. Acquire or extend **Auto-Reserve** only *after* admission passes when the **User** has Auto-Reserve enabled (via `users.<id>.auto_reserve`, `clients.<id>.auto_reserve`, or runtime UI override) and no manual **Reservation** is active.
- **Proxy reliability:** Strict route allowlist (`GET /v1/models`, `GET /v1/kapi/status`, `POST /v1/chat/completions`, `/v1/responses`, `/v1/completions`, `/v1/embeddings`, `/v1/messages`, plus optional `/openai` prefix strip), `32 MiB` default body cap, non-mutating `stream_options` splicing (never re-marshal request JSON), zero-buffering SSE `http.Flusher`, `http.Client.Timeout: 0`, per-chunk write deadlines, and immediate upstream context cancellation on client disconnect.
- **Denial semantics:** Return `403` for disabled models, `503` with `x-should-retry: false` (no multi-hour `Retry-After`) for policy denials (reservations, maintenance, user pauses), and `503` (`server_busy`, `type: "server_error"`, jittered `Retry-After` 3-15s, no `x-should-retry: false`) for upstream concurrency cap overflow. Keep `GET /v1/models` open during reservations/blocks while filtering disabled models for `member` users.
- **Normalized token accounting:** `kapi_input_tokens_total` always records total prompt tokens (cached + uncached). For Anthropic `/v1/messages`, merge `message_start` and `message_delta` and sum `input_tokens + cache_creation_input_tokens + cache_read_input_tokens`.
- **Layered config & atomic state (ADR 0006):** Pure `koanf/v2` layering (`defaults -> repeatable --config -> KAPI_* env -> CLI flags`) with lowercase underscore-safe IDs (`^[a-z0-9]+(_[a-z0-9]+)*$`). Runtime UI switches persist atomically to `state.yaml`, while **Auto-Reserve** stays ephemeral in memory.
- **Monitoring templates outside binary (ADR 0005):** Reference pricing and smart-plug power attribution live in `monitoring/` as generic Prometheus/VictoriaMetrics rules and Grafana dashboards. `monitoring/generate-shared.sh` strips `adminOnly` panels/rows recursively and fails closed on leaked variables or cost fields.

## Tooling and conventions

- Use `Taskfile.yml` (`task fmt`, `task lint`, `task test`, `task test-race`, `task test:fuzz`, `task build`, `task shared-dashboard`, `task screenshots`).
- **Fuzz wherever it makes sense:** Whenever adding or changing HTTP handlers, SSE/JSON parsers, request rewriters, config loaders, or policy state transitions, add or extend Go fuzz targets (`func Fuzz...`) and run `task test:fuzz` to catch panics and malformed-input edge cases.
- Personal repo conventions: MIT license, unsigned DCO commits (`git commit -s`), linear history on `main`, zero AI attribution.
- Keep `kapi` completely generic: no personal names, private IPs, or homelab-specific details in git.
