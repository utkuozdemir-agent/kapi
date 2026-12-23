# Security model

This page explains which parts of `kapi` you can expose, and what `kapi` stores. To report a problem, see [SECURITY.md](../.github/SECURITY.md).

## The three addresses

| Address | Default | Login | Who should reach it |
|---|---|---|---|
| `proxy_listen` | `:8080` | API key | Your users |
| `trusted_proxy_listen` | off | Header from your proxy | Only that proxy |
| `admin_listen` | `:9090` | None | Only you |

- **The admin address has no login.** Whoever can open it can change everything and see the activity of all users. Listen on `127.0.0.1`, or put a proxy with a login in front of it. It is never served on the other two addresses.
- **The trusted address believes the header.** Whoever can open it directly can claim to be any user. Allow only your proxy.
- **`kapi` does not do TLS.** Use a reverse proxy, a VPN such as Tailscale, or an Ingress when the traffic leaves your network.

The AI server itself should not be reachable for your users, because users could then go around `kapi`.

## What kapi stores

- **Never:** prompts, answers and API keys in plain text. They also do not appear in the log.
- **Request history:** time, user, client, model, status, duration and token counts. By default, it is only in memory. With `storage.path`, it is in a SQLite file, for 30 days by default.
- **State file:** what admins changed, users who were added automatically, and hashes of the keys which users created in the portal.

API keys in your own config are in plain text. Put them into a separate file or into environment variables, see [CONFIGURE.md](CONFIGURE.md#secrets).

## Connections to the outside

`kapi` connects only to the AI servers in your config. It sends no telemetry and does not look for updates.

## What users see about each other

In the portal, the names of other users are hidden. Users see that somebody has a higher access level, and how much everyone uses together, but not who.

## Limits of this model

- Users are trusted to a degree. `kapi` divides a server fairly between people who know each other. It is not made for a public service.
- An admin of the AI server can see the prompts there. `kapi` cannot change that.
- Limits are checked when a request starts. A running request can go over a limit.
