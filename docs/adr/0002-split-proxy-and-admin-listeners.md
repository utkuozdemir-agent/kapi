# Split Proxy and Admin Listeners

`kapi` binds two separate HTTP listeners by default: `--proxy-listen :8080` for inference routes (`/v1/*`, `/openai/v1/*`, `/healthz`) and `--admin-listen :9090` for the loginless control UI (`/`), the Control API (`/api/v1`, ADR 0008), Prometheus `/metrics`, and `/healthz`. Separating the ports guarantees that exposing the inference proxy to friends over Tailscale Serve or a reverse proxy can never accidentally expose the loginless admin UI or metrics.

## Consequences

- The control UI needs no built-in login in v1 and stays protected by network isolation (LAN-only ingress plus `http.NewCrossOriginProtection()`), matching `gh-pr-lander`.
- Future trusted-header auth (such as `Tailscale-User-Login`) can follow the same port-isolation pattern so LAN callers cannot spoof identity headers.

## Addendum (Member self-service portal)

The member self-service portal and its API (`api/portal/openapi.yaml`, mounted under `/api/v1/me/*` and `/api/v1/shared/usage`) are served exclusively on `--trusted-proxy-listen`. Admin endpoints, `/metrics`, and admin SPA routes remain strictly unreachable from proxy listeners, even when the authenticated caller has role `admin`, and `/api/v1/me/*` routes are never mounted on `--admin-listen` or `--proxy-listen`. The admin UI's read-only "View as user" portal preview renders from existing admin endpoints on `--admin-listen` without mounting `/api/v1/me/*`.
