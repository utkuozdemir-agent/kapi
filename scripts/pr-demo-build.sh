#!/usr/bin/env bash
# Build the browser demo for a PR preview, served from the root of its own
# origin (for example pr-84.<project>.pages.dev), then check the output.
#
# Usage: PR_NUMBER=84 scripts/pr-demo-build.sh [output-dir]
set -euo pipefail

cd "$(dirname "$0")/.."

if [[ -z "${PR_NUMBER:-}" ]]; then
  echo "PR_NUMBER is required" >&2
  exit 1
fi

out="${1:-web/dist-demo}"
DEMO_BASE=/ ./scripts/demo-site.sh "$out"

test -f "$out/index.html" || { echo "missing $out/index.html" >&2; exit 1; }
test -f "$out/404.html" || { echo "missing $out/404.html" >&2; exit 1; }
test -f "$out/kapi.wasm.gz" || { echo "missing $out/kapi.wasm.gz" >&2; exit 1; }
test -f "$out/wasm_exec.js" || { echo "missing $out/wasm_exec.js" >&2; exit 1; }
test -d "$out/static" || { echo "missing $out/static" >&2; exit 1; }

echo "PR $PR_NUMBER demo built in $out (DEMO_BASE=/)"
