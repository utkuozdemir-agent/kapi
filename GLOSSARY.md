# kapi

A doorway and access control proxy for sharing a personal or homelab AI server with a small group of people.

## Language

**User**:
A person who accesses the **Upstream**, assigned the role `admin` or `member`.
_Avoid_: owner, guest, customer, person

**Client**:
An authenticated caller entry belonging to a **User**, representing a specific tool or device, authenticated by an API key, a trusted proxy identity header, or both.
_Avoid_: virtual key, token, account

**Upstream**:
The OpenAI-compatible AI inference server sitting behind `kapi`.
_Avoid_: backend, provider, host

**Model**:
A named AI model advertised by the **Upstream** and individually toggleable for `member` **Users**.
_Avoid_: deployment, engine

**Reservation**:
An exclusive claim on the **Upstream** held by one **User** for a bounded time window (`start_at` to `end_at`) or indefinitely, during which all other **Users** are denied inference.
_Avoid_: me time, lock, hold

**Auto-Reserve**:
An automatic, ephemeral **Reservation** claimed on behalf of a **User** whenever one of their eligible **Clients** sends a foreground inference request, held for a cooldown after that **Client**'s last active request ends.
_Avoid_: auto me time, preemption lock

**User Access**:
A **User**'s standing permission (`allowed` or `blocked`) plus an optional timed opposite override that reverts automatically when it expires.
_Avoid_: ban, pause, mute
