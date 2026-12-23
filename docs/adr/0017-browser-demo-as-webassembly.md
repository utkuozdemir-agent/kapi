# ADR 0017: Browser demo as WebAssembly

- Status: Accepted
- Date: 2026-12-23
- Amends: [0009](0009-embedded-preact-ui.md), [0010](0010-embedded-sqlite-event-store.md)

## Context

People want to try the UI before they install anything. A static page is easy to host, but the UI needs the Control API behind it.

## Decision

`kapi` is compiled with `GOOS=js GOARCH=wasm` and runs in demo mode inside the page.

- The `net` package has an in-memory network on `js/wasm`. The listeners, the simulated AI servers and the proxy work there without changes.
- `cmd/kapi/demo_js.go` offers one JavaScript function, `kapiFetch`, which calls the admin listener. `web/src/demo.ts` replaces `fetch` for the paths of `kapi` with it. This code is only in the build with `--mode demo`.
- `modernc.org/sqlite` does not support `js/wasm`, so this build uses `github.com/ncruces/go-sqlite3`. All other builds keep `modernc.org/sqlite`. Both open the same schema with the same queries.
- GitHub Pages serves the demo from a subdirectory. `web/src/base.ts` adds the base path to links and routes. The path is empty in the binary.

The demo data in `internal/demo` is shared by `kapi --demo`, the browser demo, the screenshots and the recording. The simulated users send their requests through the real proxy, so all screens show the same requests.

## Considered Options

- **A demo server:** needs maintenance and protection against misuse, and all visitors share one state.
- **Recorded API answers:** buttons would do nothing.
- **A second implementation of the API in TypeScript:** it would differ from the real one after a while.
- **One SQLite driver for all builds:** simpler, but it changes the storage of existing setups because of a demo.

## Consequences

- The download is about 11 MB.
- Code which `kapi` needs at startup must compile for `js/wasm`. CI builds the demo and opens it in Chrome.
