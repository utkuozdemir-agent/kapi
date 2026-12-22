# ADR 0014: Auto-Reserve is the only exclusive hold

- Status: Superseded by [0016](0016-fair-turns-instead-of-auto-reserve.md)
- Date: 2026-12-21
- Supersedes: the **Reservation** and self-reservation parts of [0003](0003-exclusive-reservations-and-policy-precedence.md)
- Amends: [0004](0004-client-scoped-auto-reserve-and-drain-retry.md), [0006](0006-config-and-state-separation.md), [0011](0011-rolling-active-time-budgets.md), [0013](0013-group-scoped-contention-and-multi-host-routing.md)

## Context

`kapi` had two ways to give one **User** exclusive access to a contention **Group**. **Auto-Reserve** claims it when an eligible **Client** sends a request and releases it a cooldown after the last one. A manual **Reservation** did the same by hand, placed by an admin or, within a cap, by a member from the portal. It needed its own config keys, runtime overrides, persisted state, API endpoints, UI controls and precedence rules, including a **Pause** exemption. A user who wants the server only has to start using it, so the manual path added nothing in practice.

## Decision

1. **Manual Reservations are removed.** The admin and portal endpoints, `kapi ctl reservation` and `kapi ctl policy`, the MCP tools, the UI controls, `policy.member_reservation_max_duration` and `users.<id>.self_reserve` are gone with no deprecated aliases.
2. **An admin can release a hold.** `DELETE /api/v1/auto-reserve` (also `kapi ctl auto-reserve release` and the `release_auto_reserve` MCP tool) ends the current hold. The optional `user` parameter limits it to that holder, and `group` is required when several groups exist (`400` when omitted).
3. **Admission order.** (0) maintenance, (1) **Auto-Reserve**, (2) **Pause**, (3) **Model** member access, (4) **Budgets**, (5) group concurrency cap, (6) **Auto-Reserve** acquisition or extension. **Pause** has no exemption anymore.
4. **Metric names stay.** `kapi_reservation_*` and `kapi_group_reservation_*` keep their names so existing dashboards and alerts keep working. The state gauges no longer emit `2`, and the access state gauges no longer emit `1` or `3`. The remaining values keep their meaning.

## Consequences

- A config file that still sets one of the removed keys fails to load, like any unknown key.
- `state.yaml` keys from manual Reservations are ignored on load and dropped at the next save, so an active manual Reservation ends on upgrade.
- To keep other users out without sending requests, an admin pauses them or turns on maintenance.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) supersedes this ADR. **Auto-Reserve** is removed, and an admin can give one **User** Exclusive access for a limited time instead.
