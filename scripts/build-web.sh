#!/usr/bin/env bash
# Build the browser SDK and reference viewer with the current Go toolchain.
set -euo pipefail
cd "$(dirname "$0")/.."

usage() {
  printf 'Usage: %s [output-dir]\n       %s --embed output-dir\n' "$0" "$0"
}

embed=false
case "${1-}" in
  --embed) embed=true; shift ;;
  -h|--help) usage; exit 0 ;;
esac
if (( $# > 1 )) || { "$embed" && [[ -z "${1-}" ]]; } || [[ "${1-}" == -* ]]; then
  usage >&2
  exit 2
fi
out="${1:-dist/web}"

# 1. Select the exact files for the requested distribution.
assets=(desktop-viewer.js desktop-worker.js go-desktop-element.js input.js index.html viewer.js viewer.css)
declarations=(go-desktop.d.ts desktop-viewer.d.ts go-desktop-element.d.ts input.d.ts)
if ! "$embed"; then
  assets+=("${declarations[@]}")
fi
for i in "${!assets[@]}"; do
  assets[i]="web/${assets[i]}"
  if [[ ! -f "${assets[i]}" ]]; then
    printf 'Missing Web asset: %s\n' "${assets[i]}" >&2
    exit 1
  fi
done

# 2. Build WASM and copy its matching Go runtime and the Web files.
mkdir -p -- "$out"
wasm="$out/go-desktop-browser.wasm"
GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags='-s -w' -o "$wasm" ./cmd/go-desktop-browser
goroot=$(go env GOROOT)
wasm_exec="$goroot/lib/wasm/wasm_exec.js"
[[ -f "$wasm_exec" ]] || wasm_exec="$goroot/misc/wasm/wasm_exec.js"
cp -- "$wasm_exec" "${assets[@]}" "$out/"
if "$embed"; then
  gzip -n -9 -f -- "$wasm"
  for file in "${declarations[@]}"; do
    rm -f -- "$out/$file"
  done
else
  rm -f -- "$wasm.gz"
fi
printf 'Built Web viewer in %s\n' "$out"
