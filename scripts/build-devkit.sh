#!/usr/bin/env bash
# Build platform SDK tools without CGO. Does not install, launch, or publish.
set -euo pipefail
cd "$(dirname "$0")/.."
root="$PWD"
out="${1:-$root/dist}"
mkdir -p "$out";out="$(cd "$out"&&pwd)"
export CGO_ENABLED=0
for os in darwin windows linux; do
 for arch in amd64 arm64; do
  d="$out/$os/$arch";mkdir -p "$d"
  ext="";[[ "$os" != windows ]] || ext=.exe
  GOOS="$os" GOARCH="$arch" go build -buildvcs=false -trimpath -ldflags='-s -w' -o "$d/go-desktop$ext" ./cmd/go-desktop
  GOOS="$os" GOARCH="$arch" go build -buildvcs=false -trimpath -ldflags='-s -w' -o "$d/go-desktop-check$ext" ./cmd/go-desktop-check
  (cd codec/h264/hwcodec;GOOS="$os" GOARCH="$arch" go build -buildvcs=false -trimpath -ldflags='-s -w' -o "$d/go-desktop-gpu-check$ext" ./cmd/go-desktop-gpu-check)
 done
done
mkdir -p "$out/wasm"
GOOS=wasip1 GOARCH=wasm go build -buildvcs=false -trimpath -ldflags='-s -w' -buildmode=c-shared -o "$out/wasm/go-desktop-wasi.wasm" ./cmd/go-desktop-wasi
GOOS=js GOARCH=wasm go build -buildvcs=false -trimpath -ldflags='-s -w' -o "$out/wasm/go-desktop-browser.wasm" ./cmd/go-desktop-browser
(cd codec/h264/hwcodec;GOOS=js GOARCH=wasm go build -buildvcs=false -trimpath -ldflags='-s -w' -o "$out/wasm/native-surface-browser.wasm" ./cmd/go-desktop-browser-surface-check)
cp -f "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/wasm/"
