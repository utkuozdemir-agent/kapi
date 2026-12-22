<p align="center"><img src="internal/admin/static/logo.png" width="112" alt="kapi logo"></p>

# kapi

`kapi` (*kapı*, Turkish for door) is a lightweight, single-binary Go reverse proxy, access control panel, and Prometheus telemetry exporter for sharing a personal or homelab OpenAI-compatible AI server (`oMLX`, `Ollama`, `vLLM`, `llama.cpp`, `LM Studio`, `SGLang`) with friends or a small team.

![kapi control UI](docs/screenshots/admin-ui.png)

## Features

- **Reliable zero-buffering proxy:** Proxies `/v1/models`, `/v1/models/{id}`, `/v1/kapi/status` (self-serve caller availability), `/v1/chat/completions`, `/v1/responses`, `/v1/completions`, `/v1/embeddings`, `/v1/messages`, `/v1/messages/count_tokens`, `/v1/audio/transcriptions`, `/v1/audio/speech`, `/v1/rerank`, `/v1/systemone`, `/v1/images/generations`, and `/v1/images/edits` (with optional `/openai` prefix strip), supports multiple shared-hardware upstreams routed by model ID, preserves request JSON verbatim, cancels upstream work immediately on client disconnect, streams non-token responses without buffering, and detects mid-stream SSE errors.
- **Queue instead of errors:** Requests wait when their model does not fit into memory beside the models in use, or when the optional `max_concurrent_requests` is reached. Users take turns, so nobody can block the server for everyone else, and a user who is alone can use all of it. Users see their waiting requests and the reason in the portal.
- **Access levels:** An admin decides whose requests go first (Low, Normal, High, Top), or gives one user exclusive access for a limited time. Requests that wait too long go first, regardless of access level.
- **Per-User & Per-Model Controls:** Timed or indefinite **Pause** per **User**, plus dynamic `/v1/models` discovery with per-model `member` toggles.
- **Control UI & Built-in Analytics:** Embedded Preact + Vite + TypeScript tabbed console (Overview, Users, Models with per-user access matrix, live Activity explorer, Usage analytics with tree-shaken Apache ECharts, and read-only Settings) served on `--admin-listen` (`:9090`), isolated from `--proxy-listen` (`:8080`). Try it with `kapi --demo`.
- **Embedded Event Storage:** Pure-Go SQLite (`modernc.org/sqlite`, WAL mode on disk) stores normalized request events (`:memory:` by default, optional `storage.path` and `storage.retention`), kept separate from `state.yaml` with async batched writes off the inference path.
- **Control API:** Every UI action is a JSON endpoint under `/api/v1` on the same port, described by an OpenAPI document, so scripts, Home Assistant and AI agents can drive `kapi` too.
- **Prometheus Telemetry & Grafana Dashboards:** Normalized token, prompt-cache, TTFT, streaming decode speed, active-seconds, and fixed-label access-state metrics, plus generic Admin and Shared Grafana dashboards and VictoriaMetrics recording-rule templates in `monitoring/`.

## Quickstart

```yaml
# config.yaml
upstream:
  url: http://127.0.0.1:8000
  inject_stream_usage: true
  retry_on_status: [507]
  max_concurrent_requests: 8

policy:
  default_member_access: deny

users:
  alice:
    name: Alice
    role: admin
  bob:
    name: Bob
    role: member

clients:
  alice_cli:
    user: alice
  bob_default:
    user: bob
```

Supply secrets via environment variables or a second `--config` file:

```sh
export KAPI_UPSTREAM__API_KEY="upstream-secret"
export KAPI_CLIENTS__ALICE_CLI__KEY="client-secret-alice"
export KAPI_CLIENTS__BOB_DEFAULT__KEY="client-secret-bob"
kapi --config config.yaml --state-file state.yaml
```

Every key, its default and its environment variable are listed in the [configuration reference](docs/configuration.md), and [examples/](examples/) has ready-to-use configs for a single host, Tailscale Serve and the Helm chart.

### Optional Trusted-Header Authentication

Behind an authenticating reverse proxy (Tailscale Serve, Authelia, Authentik, oauth2-proxy, or Cloudflare Access), enable a separate trusted-header listener so callers need no API key and also get the member self-service portal (Overview, My Activity, and Usage & Team). Bind it to loopback on a single host, or isolate it with a Kubernetes `NetworkPolicy` so only the trusted proxy can reach it:

```yaml
trusted_proxy_listen: "127.0.0.1:8081"
trusted_header: "Tailscale-User-Login"

clients:
  bob_default:
    user: bob
    identity: bob@example.com
```

### Control API

Everything the control UI does goes through a JSON API under `/api/v1` on `--admin-listen`. The OpenAPI document is served at `/api/v1/openapi.yaml` (source: [api/openapi.yaml](api/openapi.yaml)). Like the UI, the API has no login, so keep the admin port on a trusted network. Requests with a body need `Content-Type: application/json`:

```sh
curl -s localhost:9090/api/v1/status
curl -X PUT localhost:9090/api/v1/users/bob/pause -H 'Content-Type: application/json' -d '{"duration":"4h"}'
curl -X DELETE localhost:9090/api/v1/users/bob/pause
curl -X PUT localhost:9090/api/v1/users/alice/access-level -H 'Content-Type: application/json' -d '{"level":"high"}'
curl -X PUT localhost:9090/api/v1/users/alice/access-level -H 'Content-Type: application/json' -d '{"level":"normal"}'
```

Durations are Go duration strings (`30m`, `2h`). Leaving out the `duration` of a pause means indefinite, and leaving out the `duration` of a high, top or exclusive access level means two hours. `indefinite` keeps high or top until an admin changes it. Errors use the OpenAI error shape, `{"error": {"code", "message", "type"}}`.

## Documentation

- [docs/configuration.md](docs/configuration.md): Configuration reference.
- [GLOSSARY.md](GLOSSARY.md): Canonical domain vocabulary.
- [docs/architecture.md](docs/architecture.md): Full v1 design specification.
- [docs/adr/](docs/adr/): Architecture decision records.

## License

MIT License. Copyright (c) 2026 Utku Özdemir.
