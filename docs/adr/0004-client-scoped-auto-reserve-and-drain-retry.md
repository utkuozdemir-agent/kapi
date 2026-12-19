# Client-Scoped Auto-Reserve and Drain-Retry on Memory Pressure

**Auto-Reserve** is enabled per **Client** (not per **User**) and triggers only on foreground inference POSTs (never `GET /v1/models`), because chat web UIs send silent background title, tag, and search requests to local small models even during cloud-model sessions. When a priority request hits an upstream memory-guard status (configured via `retry_on_status: [507]`) while a conflicting `member` stream is in flight, `kapi` lets the active stream drain and retries the priority request within a bounded wait, paired with a manual "Abort active streams" button in the UI.

## Considered Options

- **Immediate preemption (killing active member streams on arrival)**: rejected as default because abruptly truncating a friend's half-written reply is jarring when a short drain or explicit UI abort button handles it cleanly.
- **Persisting Auto-Reserve to `state.yaml`**: rejected because writing to disk on every chat turn creates unnecessary PVC churn for a short ephemeral cooldown.

## Addendum (#37)

Admins are regular users first, so **Auto-Reserve** is now switched on per **User**: through `users.<id>.auto_reserve`, a **Client** with `auto_reserve: true`, or the per-user control in the UI and Control API, which persists a cooldown override in `state.yaml`. The **Client** scoping above still holds where it matters: when any of a **User**'s **Clients** sets `auto_reserve: true`, only those **Clients** trigger **Auto-Reserve**, so a chat web UI's background requests keep not claiming the server. A **User** with no such **Client** triggers it from every **Client**.
