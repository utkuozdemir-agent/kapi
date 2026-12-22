# kapi

A doorway and access control proxy for sharing a personal or homelab AI server with a small group of people.

## Language

**User**:
A person who accesses the **Upstream**, assigned the role `admin` or `member`. Static **Users** live in `config.yaml`, and optional auto-provisioned `member` **Users** created from `trusted_header` persist in `state.yaml` under `runtime_users`.
_Avoid_: owner, guest, customer, person

**Client**:
An authenticated caller entry belonging to a **User**, representing a specific tool or device, authenticated by an API key, a trusted proxy identity header, or both. Static **Clients** live in `config.yaml` and may specify `model_kinds` to filter `GET /v1/models` without affecting inference routes. Optional self-service API key **Clients** created from the **Member Portal** persist in `state.yaml` under `runtime_clients`, and auto-provisioned **Users** get a derived `<id>_trusted` **Client** in memory.
_Avoid_: virtual key, token, account

**Upstream**:
An OpenAI-compatible AI inference server sitting behind `kapi`. Each **Upstream** belongs to one contention **Group** (defaulting to `"default"`). Duplicate **Model** IDs across **Upstreams** stay as ordered failover candidates. Supported local types (`omlx`, `ollama`, `lmstudio`, `llamacpp`) also report optional read-only model residency and memory telemetry.
_Avoid_: backend, provider, host

**Group**:
A contention boundary grouping one or more **Upstreams** that share the same physical hardware. The queue, the memory limit, `max_concurrent_requests`, **Turns**, **Access Levels**, and runtime capacity overrides are scoped per **Group**.
_Avoid_: pool, cluster, partition

**Model**:
A named AI model advertised by the **Upstream** and individually toggleable for `member` **Users**.
_Avoid_: deployment, engine

**Turn**:
The time in which a **User**'s **Models** stay in memory while a request of another **User** waits for that memory (`groups.<id>.turn_duration`). A **Turn** never interrupts a running request, and it has no effect while no request waits for memory.
_Avoid_: slot, time slice, quantum

**Access Level**:
Whose requests go first in a **Group**: Low, Normal, High, Top, or Exclusive (requests of others do not start). Several **Users** can have the same level, except Exclusive. High, Top, and Exclusive end on their own, unless an admin sets High or Top indefinitely.
_Avoid_: priority, reservation, Auto-Reserve, lock, role

**Pause**:
A stop on one **User**'s inference, either until a set end time or indefinitely, after which the **User** is allowed again.
_Avoid_: block, ban, mute, user access

**Budget**:
An optional rolling active-time allowance configured under `policy.budgets.<id>` (`window` and `max_active_time`) across all **Models**. The usage of every **User** is counted. A **Budget** which is enforced for a **User** blocks new requests when it is used up, otherwise the usage can go above 100%. By default it is enforced for `member` **Users**, unless its `enforce` is `false`, and not for `admin` **Users**.
_Avoid_: quota, credit, token cap

**Member Portal**:
The self-service UI and API served on `--trusted-proxy-listen` where an authenticated **User** sees only their own active requests, activity, usage, permitted **Models**, and redacted team totals, may cancel their own in-flight request (`DELETE /api/v1/me/requests/{id}`), may create personal API keys for `--proxy-listen` when `policy.max_user_api_keys` is greater than `0` and the **User** is not paused, and may revoke existing ones at any time.
