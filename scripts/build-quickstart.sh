#!/usr/bin/env bash
# Build only the runnable local examples and matching browser WASM assets.
# No service starts, no permissions are requested, no system files are changed.
set -euo pipefail
cd "$(dirname "$0")/.."
root="$PWD"
out="${1:-$root/dist/quickstart}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
export CGO_ENABLED=0
hostos="$(go env GOHOSTOS)"
hostarch="$(go env GOHOSTARCH)"
ext=""
[[ "$hostos" != windows ]] || ext=.exe
GOOS="$hostos" GOARCH="$hostarch" go build -buildvcs=false -trimpath -o "$out/go-desktop$ext" ./cmd/go-desktop
mkdir -p "$out/web"
GOOS=js GOARCH=wasm go build -buildvcs=false -trimpath -o "$out/web/go-desktop-browser.wasm" ./cmd/go-desktop-browser
goroot=$(go env GOROOT)
wasm_exec="$goroot/lib/wasm/wasm_exec.js"
[[ -f "$wasm_exec" ]] || wasm_exec="$goroot/misc/wasm/wasm_exec.js"
cp "$wasm_exec" "$out/web/"
# Only browser runtime assets, never generated binaries or integration tests.
for f in index.html viewer.js desktop-viewer.js viewer.css go-desktop.d.ts desktop-viewer.d.ts; do
  cp "examples/browser/$f" "$out/web/"
done
printf 'Built %s (web/ includes browser WASM).\n' "go-desktop$ext"
printf 'Output: %s\n' "$out"
printf 'Try: %q serve --synthetic --web-dir %q\n' "$out/go-desktop$ext" "$out/web"
