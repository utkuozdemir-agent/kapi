# Rolling Active-Time Budgets

`kapi` supports optional rolling active-time **Budgets** configured under `policy.budgets.<id>` (`window` and `max_active_time`), empty by default so existing deployments are unaffected on upgrade. Every budget covers all **Models**. The usage of every **User** is counted, and by default only `member` **Users** are blocked (see the addendum about enforcement).

## Rationale

Summed active request time (matching the Usage tab's `Active Compute` metric, which also uses `lease_duration_ns` and so leaves out the time in the queue) covers every inference route uniformly, including workloads where five of eleven routes do not require token usage (image generation, speech-to-text, text-to-speech, reranking, and decision models), and avoids token-weighting double-counting bugs where cached prompt reads are already included in `input_tokens`. Rolling windows recover cleanly from retained request timestamps without storing per-window start anchors in `state.yaml` or introducing calendar boundary cliffs.

## Design Invariants

- **In-memory minute buckets:** `policy.Engine` keeps per-user UTC minute buckets guarded by its mutex and seeds them once at startup from retained SQLite events before listeners open. `Admit` never queries SQLite. Budget `window` values must be whole minutes (at least `1m`) so expiry aligns with minute-bucket boundaries.
- **Atomic charge on release:** Completed elapsed request time is transferred from active lease to budget ledger inside `Engine.release()`. In-flight elapsed time is not pre-charged during `Admit`, and admitted requests are allowed to finish cleanly.
- **No reservation bypass:** Budgets apply even to manual **Reservation** holders, `SetSelfReservation` fails while a member's budget is exhausted, and idle **Auto-Reserve** holds or **Self-Reservations** release when the holder exhausts their budget on final request release so other users are not locked out. Admin-placed reservations stay active.
- **Reset watermarks in `state.yaml`:** `POST /api/v1/users/{user}/budgets/reset` stores a per-user `budget_reset_at` timestamp watermark in `state.yaml` and clears that user's in-memory buckets without mutating SQLite history. In-flight requests crossing a reset charge only the elapsed duration after the watermark. On restart, `LoadActiveTimeBuckets` filters events at or before the reset timestamp before minute bucketing using `lease_duration_ns` (falling back to `duration_ns` for pre-v4 rows). Watermarks older than the longest budget window are pruned automatically.
- **Best-effort persistence:** With disk `storage.path`, `storage.retention` (when positive) must be at least the longest configured budget window. When the active store is in-memory (including after a disk open failure fallback), budgets reset on restart and `kapi` logs a startup warning based on `actStore.IsDisk()`.
- **Denial semantics:** Exhausted budgets return `429` (`type: "rate_limit_error"`, `code: "budget_exceeded"`, `x-should-retry: false`) with `Retry-After` only when the wait is at most 60 seconds, and a message stating the recovery time.

## Considered Options

- **First-use anchored session windows:** rejected because rebuilding window anchors across restarts from retained history is fragile and writing anchors into `state.yaml` on every window start adds unnecessary disk churn.
- **Weighted token budgets:** rejected for v1 because five of eleven inference routes do not require token usage and dual-unit accounting adds unnecessary complexity.
- **Contention-aware charging:** deferred until predictable rolling limits are proven in live use.

## Addendum (2026-12-21, ADR 0014)

[ADR 0014](0014-auto-reserve-is-the-only-exclusive-hold.md) removes manual Reservations, so the "no reservation bypass" rule now concerns only idle **Auto-Reserve** holds, which are still released when a member exhausts a budget.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) removes **Auto-Reserve**, so there is no hold to release when a **Budget** is exhausted. No **Access Level** exempts a **User** from **Budgets**.

## Addendum (2026-12-22, enforcement per User)

An `admin` was exempt from **Budgets**, which meant both "never blocked" and "not counted". There was also no way to watch the usage without blocking anyone. Counting and blocking are now separate:

- The usage of every **User** is counted and shown, also for an `admin`.
- Each **Budget** is enforced or not enforced for each **User**. When it is not enforced, the usage can go above 100% and requests continue. `exhausted` always means that the **Budget** blocks new requests now, so it stays `false` in this case.
- The default for `member` **Users** is `policy.budgets.<id>.enforce` (`true` when omitted), so it also applies to **Users** who are auto-provisioned later. The default for an `admin` is not enforced.
- An admin can change it for one **User** and one **Budget** with `PUT /api/v1/users/{user}/budgets/{budget}`. `state.yaml` stores it under `budget_enforced`, and only when it differs from the default. A stored value stays when the default changes later, and setting the current default again removes it.

A **Budget** has no effect on the place of a **User** in the queue, also above 100%.

Only a setting in the config file was considered, but it cannot make an exception for one **User**.
