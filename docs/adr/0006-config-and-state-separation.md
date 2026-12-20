# Config and State Separation with Layered koanf

Declarative configuration (upstream URL, **Users**, **Clients**, roles, `auto_reserve`, timeouts, `budgets`, and `default_member_access`) is loaded via standard `koanf/v2` provider layering: built-in defaults, repeatable `--config` YAML files (allowing a non-secret ConfigMap plus an optional mounted secrets YAML), `KAPI_*` environment variables with `__` nesting (using map-keyed `users` and `clients` with underscore-safe IDs), and CLI flags. Runtime UI controls (active manual **Reservation**, **Pauses**, per-**Model** toggles, **Auto-Reserve** overrides, self-reservation cap and per-user self-reserve overrides, and per-user budget reset watermarks) persist atomically to `--state-file` (`state.yaml`).

## Considered Options

- **Custom `env:` / `file:` secret parser inside YAML lists**: rejected to avoid inventing a custom secret DSL when map-keyed `users` and `clients` let standard `koanf/v2` handle env and overlay-file secrets natively.
- **Whole-file `os.ExpandEnv` before YAML parsing**: rejected because secrets containing `:`, `#`, quotes, or newlines corrupt YAML syntax.
