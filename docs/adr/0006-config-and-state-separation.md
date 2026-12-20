# Config and State Separation with Layered koanf

Declarative configuration (upstream URL, **Users**, **Clients**, roles, `auto_reserve`, timeouts, `budgets`, and `default_member_access`) is loaded via standard `koanf/v2` provider layering: built-in defaults, repeatable `--config` YAML files (allowing a non-secret ConfigMap plus an optional mounted secrets YAML), `KAPI_*` environment variables with `__` nesting (using map-keyed `users` and `clients` with underscore-safe IDs), and CLI flags. Runtime UI controls (active manual **Reservation**, **Pauses**, per-**Model** toggles, **Auto-Reserve** overrides, self-reservation cap and per-user self-reserve overrides, and per-user budget reset watermarks) persist atomically to `--state-file` (`state.yaml`).

## Considered Options

- **Custom `env:` / `file:` secret parser inside YAML lists**: rejected to avoid inventing a custom secret DSL when map-keyed `users` and `clients` let standard `koanf/v2` handle env and overlay-file secrets natively.
- **Whole-file `os.ExpandEnv` before YAML parsing**: rejected because secrets containing `:`, `#`, quotes, or newlines corrupt YAML syntax.

## Addendum (Runtime-created API key Clients)

When `policy.max_user_api_keys` is greater than `0`, authenticated portal **Users** can mint runtime-created **Clients** (`runtime_clients` in `state.yaml`, never in SQLite so clearing disposable request history never locks out keys). Each entry stores its owner User ID, label, display prefix, SHA-256 hex digest, and creation timestamp. The plaintext secret is returned once and never stored, and `state.yaml` is written atomically via `os.CreateTemp` (`0o600`). At startup, `policy.Engine` skips (and warns about) any runtime Client whose owner no longer exists in config, whose ID collides with a static Client, or whose digest is malformed, without deleting persisted entries from `state.yaml` so a temporary config mistake cannot wipe member keys.
