# Demo

The demo shows `kapi` with a month of history and live requests, without an AI server.

- **In the browser:** <https://utkuozdemir.github.io/kapi/>
- **On your machine:** `kapi --demo`, then open <http://localhost:9090>

You can change everything. The demo keeps its data in memory. To get the initial state back, reload the page of the browser demo, or restart `kapi --demo`.

## What it simulates

The simulated server has 104 GiB of memory and 11 models. A second server creates images. The models and their scores are real, and the sizes and speeds are close to the real ones. The answers, the users and the history are made up.

| User | What happens |
|---|---|
| Alice | Admin. A coding agent works with a large model. |
| Bob | Chats with another large model. The two models do not fit into memory together, so Alice or Bob often waits. |
| Carol | Reached her 5-hour limit, so her requests are refused. |
| David | Has high access for 2 hours. |
| Elena | Talks to a voice assistant, which uses three small models. |
| Frank | Processes documents with low access. |
| Grace | On vacation and paused. |

Everything except the AI server is the real `kapi`. The live requests go through the same proxy, queue and limits as in a normal setup.

With the local demo, you can also send requests. The key of a client is `sk-demo-` followed by its ID:

```sh
curl http://localhost:8080/v1/chat/completions \
  -H 'Authorization: Bearer sk-demo-bob_open_webui' \
  -H 'Content-Type: application/json' \
  -d '{"model": "Inkling-2-Mini-oQ4e-mtp", "messages": [{"role": "user", "content": "Hi"}]}'
```

The simulated server always answers in the format of `/v1/chat/completions`, so tools which use `/v1/messages` or `/v1/responses` do not work with it.

## How the browser demo works

`kapi` is compiled to WebAssembly and runs inside the page. No server is involved, and the demo sends nothing over the network. The page downloads about 11 MB at the start.

`task demo:site` builds it into `web/dist-demo`. [ADR 0017](adr/0017-browser-demo-as-webassembly.md) has the details.

## PR previews

A pull request can get a live preview of its demo on its own origin, separate from the production demo. The build uses `DEMO_BASE=/` because the preview is served from the root of its origin, and `scripts/pr-demo-build.sh` runs the build and checks the output (`index.html`, `404.html`, `kapi.wasm.gz`, `wasm_exec.js`, `static/`).

Host previews on Cloudflare Pages and upload with `wrangler pages deploy` from CI. Preview deployments are not deleted when a PR closes, so a cleanup job must delete `pr-<number>` deployments through the Pages API on `pull_request: closed`, with a scheduled sweep as a backstop. Never serve a PR preview from the production demo origin: untrusted PR JavaScript must not share `utkuozdemir.org/kapi` with the merged demo.

Screenshots in PR descriptions do not depend on previews. Keep them on a dedicated `review-assets` branch in the fork, never merged and never opened as a PR, and embed them with an absolute `raw.githubusercontent.com/<fork-owner>/kapi/<commit-sha>/docs/screenshots/<name>.png` URL. Never commit a screenshot to the PR branch, and never use a relative path. A relative path resolves against the base repository default branch, where a new file does not exist until merge, so the image 404s. Pin the commit SHA, not the branch, so the image stays stable.
