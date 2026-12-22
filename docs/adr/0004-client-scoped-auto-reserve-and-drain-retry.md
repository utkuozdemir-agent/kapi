# Client-Scoped Auto-Reserve and Drain-Retry on Memory Pressure

**Auto-Reserve** is enabled per **Client** (not per **User**) and triggers only on foreground inference POSTs (never `GET /v1/models`), because chat web UIs send silent background title, tag, and search requests to local small models even during cloud-model sessions. When a priority request hits an upstream memory-guard status (configured via `retry_on_status: [507]`) while a conflicting `member` stream is in flight, `kapi` lets the active stream drain and retries the priority request within a bounded wait, paired with a manual "Abort active streams" button in the UI.

## Considered Options

- **Immediate preemption (killing active member streams on arrival)**: rejected as default because abruptly truncating a friend's half-written reply is jarring when a short drain or explicit UI abort button handles it cleanly.
- **Persisting Auto-Reserve to `state.yaml`**: rejected because writing to disk on every chat turn creates unnecessary PVC churn for a short ephemeral cooldown.

## Addendum (#37)

Admins are regular users first, so **Auto-Reserve** is now switched on per **User**: through `users.<id>.auto_reserve`, a **Client** with `auto_reserve: true`, or the per-user control in the UI and Control API, which persists a cooldown override in `state.yaml`. The **Client** scoping above still holds where it matters: when any of a **User**'s **Clients** sets `auto_reserve: true`, only those **Clients** trigger **Auto-Reserve**, so a chat web UI's background requests keep not claiming the server. A **User** with no such **Client** triggers it from every **Client**.

## Addendum (Client opt-in trigger model)

Supersedes Addendum #37. **Auto-Reserve** holds remain owned by the **User**, so all of the holder's **Clients** stay allowed while other **Users** wait, and the cooldown starts when the **User**'s last triggering request ends. Which **Clients** trigger **Auto-Reserve** is now strictly opt-in via `clients.<id>.auto_reserve: true` (default `false`), removing the hidden sibling subset rule so a forgotten flag on a new chat UI cannot lock other **Users** out. The per-user runtime control (`PUT /api/v1/users/{user}/auto-reserve`) only switches **Auto-Reserve** off (`"off"`) or overrides its cooldown (sending `{enabled: true}` without `cooldown` deletes the override to follow `policy.auto_reserve_cooldown`). Enabling **Auto-Reserve** returns `409` if no **Client** of that **User** sets `auto_reserve: true`. The deprecated `users.<id>.auto_reserve` key has been removed. Admin preemption remains independent of client trigger eligibility.

## Addendum (2026-12-21, ADR 0013)

Auto-Reserve is now tracked per contention Group, can be disabled per group via `groups.<id>.auto_reserve: false`, and is suppressed for concurrency-exempt routes and utility model kinds (`embedding`, `rerank`, `decision`). Acquiring Auto-Reserve on one group releases any idle Auto-Reserve held by the same user on other groups, and memory-pressure drain retries wait only for other users active in the same group.

## Addendum (2026-12-21, ADR 0014)

[ADR 0014](0014-auto-reserve-is-the-only-exclusive-hold.md) makes **Auto-Reserve** the only exclusive hold and adds an admin endpoint that releases it.

## Addendum (2026-12-21, ADR 0015)

[ADR 0015](0015-per-client-auto-reserve-switch.md) replaces the per-user on/off control. Each **Client** can now be switched at runtime, and the per-user setting is only the cooldown.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) supersedes this ADR. **Auto-Reserve** and the drain retry are removed. After a `507` the request of any **User** goes back into the queue.
