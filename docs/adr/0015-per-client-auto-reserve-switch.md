# ADR 0015: Auto-Reserve is switched per client at runtime

- Status: Superseded by [0016](0016-fair-turns-instead-of-auto-reserve.md)
- Date: 2026-12-21
- Amends: [0004](0004-client-scoped-auto-reserve-and-drain-retry.md), [0006](0006-config-and-state-separation.md)

## Context

Whether a request claims the server was decided in two places. `clients.<id>.auto_reserve` in the config file said which **Clients** trigger **Auto-Reserve**, and a per-**User** runtime setting switched it off or changed its cooldown. An admin saw a disabled control for every **User** without an opted-in **Client**, and could not enable it from the UI. Auto-provisioned **Users** and portal API keys have no config entry, so they could never use **Auto-Reserve**.

## Decision

1. **The Client has the only on/off switch.** `PUT /api/v1/clients/{id}/auto-reserve` works for configured **Clients**, auto-provisioned ones, and portal API keys. The scope stays per **Client**, because one **User** can run both an interactive tool that should claim the server and a background job that should not.
2. **The User has only a cooldown.** `PUT` and `DELETE /api/v1/users/{user}/auto-reserve-cooldown` set and reset it, independent of any **Client**.
3. **Config is the default.** `clients.<id>.auto_reserve` still defaults to `false`. `state.yaml` stores an override under `client_auto_reserve` only while it differs from the config, so switching back removes it. Overrides are removed with their **Client**, and overrides of unknown **Clients** are dropped with a startup warning.
4. **Switching off the last claiming Client of a User releases their hold.** While another of their **Clients** still claims, the hold stays.

## Consequences

- Per-user `off` values in an older `state.yaml` are dropped on load. Such a **User** claims the server again if one of their **Clients** sets `auto_reserve: true` in config, until that **Client** is switched off.
- `PUT /api/v1/users/{user}/auto-reserve`, `kapi ctl user auto-reserve` and the `set_user_auto_reserve` MCP tool are removed.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) supersedes this ADR. **Auto-Reserve** and its switches are removed.
