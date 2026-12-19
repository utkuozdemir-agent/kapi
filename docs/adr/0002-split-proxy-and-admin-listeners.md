# Split Proxy and Admin Listeners

`kapi` binds two separate HTTP listeners by default: `--proxy-listen :8080` for inference routes (`/v1/*`, `/openai/v1/*`, `/healthz`) and `--admin-listen :9090` for the loginless control UI (`/`), the Control API (`/api/v1`, ADR 0008), Prometheus `/metrics`, and `/healthz`. Separating the ports guarantees that exposing the inference proxy to friends over Tailscale Serve or a reverse proxy can never accidentally expose the loginless admin UI or metrics.

## Consequences

- The control UI needs no built-in login in v1 and stays protected by network isolation (LAN-only ingress plus `http.NewCrossOriginProtection()`), matching `gh-pr-lander`.
- Future trusted-header auth (such as `Tailscale-User-Login`) can follow the same port-isolation pattern so LAN callers cannot spoof identity headers.
