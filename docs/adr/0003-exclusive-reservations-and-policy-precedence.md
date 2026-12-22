# Exclusive Reservations and Policy Precedence

A **Reservation** is strictly exclusive to its holder (even when an `admin` reserves the **Upstream** for a `member`), uses a `(user_id, start_at, end_at)` model so future scheduled self-reservations fit without schema changes, and is evaluated in strict 4-step precedence: (1) active manual **Reservation** (overrides both **Auto-Reserve** and the holder's own **Pause**), (2) active **Auto-Reserve**, (3) **Pause** (timed or indefinite), and (4) **Model** member access (`admin` exempt from model toggles).

## Considered Options

- **Hardcoded "Me Time" for admins only**: rejected because a generic exclusive **Reservation** with the `admin` pinned at the top of the UI covers "Me Time" in one click while also letting an admin reserve the server for any `member`.
- **Pause-only user state**: rejected because baseline plus timed opposite override costs almost no extra code and supports both temporary pauses and temporary guest passes for normally-blocked users.

## Addendum (v0.1.3)

Live usability testing showed that the two-layer baseline plus opposite-timed-override model (`Allow | Block` plus `Pause for` / `Allow for` / `Resume` / `End allow`) added visual clutter for a workflow that in practice only pauses or blocks members. User access is simplified to one flat `UserPause` state (`Off`, `2h`, `4h`, `8h`, `24h`, or `∞`), and `New models default` is removed from the main UI so `policy.default_member_access` stays strictly in declarative configuration.

## Addendum (Step 4, per-user model overrides)

Step 4 supports optional per-user per-model exceptions stored as `user_model_access` rule objects (`{user, model, access}`) with values `allow` or `deny` (omitting a rule means `inherit`). One shared evaluator (`isModelAllowedForUserLocked`) is used across inference admission, `GET /v1/models`, `GET /v1/kapi/status`, and the Control API in strict order: `admin` users are always allowed, then an explicit `(user, model)` override, then the global `model_member_enabled` entry for that model, and finally `policy.default_member_access`. Existing `state.yaml` files without `user_model_access` keep working unchanged.

## Addendum (Bounded self-reservations)

Portal callers can claim an immediate bounded self-reservation via `SetSelfReservation` when both the global cap (`policy.member_reservation_max_duration` in config or runtime `member_reservation_max_duration` override in `state.yaml`) is greater than `0` and the user has self-reservation enabled (`users.<id>.self_reserve` in config, default `false`, or runtime `user_self_reserve_enabled` override in `state.yaml`). Self-reservations are marked `self_reserved: true` in `state.yaml`, capped by the effective global maximum duration, rejected during maintenance, while the caller is paused, while any manual reservation is active, or while another user holds Auto-Reserve (upgrading the caller's own Auto-Reserve is allowed). Callers may cancel only their own self-reserved manual reservation via `CancelSelfReservation` (admin-placed manual reservations and Auto-Reserve cannot be canceled from the portal). An admin **Pause** cancels a user's active self-reservation while leaving admin-placed manual reservations intact, and extending a reservation clears `self_reserved`. Turning global or per-user self-reservation off blocks new self-reservations while leaving an already-active reservation running until it expires or is canceled.

## Addendum (Rolling active-time budgets)

Optional rolling active-time **Budgets** ([ADR 0011](0011-rolling-active-time-budgets.md)) are evaluated after **Model** access and before the upstream concurrency cap and **Auto-Reserve** acquisition. Unlike **Pause**, budgets apply to `member` **Users** even while holding a manual **Reservation**, and `SetSelfReservation` is rejected while any budget is exhausted. `admin` **Users** are always exempt by role. If the current **Auto-Reserve** holder is denied on budget with no active requests running, the **Auto-Reserve** hold is released immediately.

## Addendum (2026-12-21, ADR 0013)

Manual Reservations, Auto-Reserve holds, and `max_concurrent_requests` are now scoped to each upstream's contention Group (defaulting to `"default"`). Maintenance remains global, a manual Reservation's Pause exemption applies only to the reserved group, and a member may hold at most one active self-reservation across all groups.

## Addendum (2026-12-21, ADR 0014)

[ADR 0014](0014-auto-reserve-is-the-only-exclusive-hold.md) removes manual Reservations and bounded self-reservations. **Pause**, per-user model overrides, and **Budgets** stay as described here, without any Reservation holder exemption. The current admission order is listed in ADR 0014.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) removes **Auto-Reserve**. The order of the policy checks is now maintenance, Exclusive of another **User**, **Pause**, **Model** member access, and **Budgets**. A request which passes them waits in the queue until its **Model** fits into memory and a slot is free.

## Addendum (2026-12-22, Budget enforcement per User)

`admin` **Users** are no longer exempt from **Budgets** by role. Whether a **Budget** blocks a **User** is a setting, see [ADR 0011](0011-rolling-active-time-budgets.md).
