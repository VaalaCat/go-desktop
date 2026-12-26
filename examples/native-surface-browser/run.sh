#!/bin/sh
# Run this example locally; the server is loopback-only. Requires Go and Python 3.
set -eu
root="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT INT TERM
cp "$root/examples/native-surface-browser/index.html" "$out/"
cp "$root/codec/h264/hwcodec/testdata/synthetic-2frames.h264" "$out/fixture.h264"
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/"
(cd "$root/codec/h264/hwcodec"; CGO_ENABLED=0 GOOS=js GOARCH=wasm go build -o "$out/check.wasm" ./cmd/go-desktop-browser-surface-check)
printf 'Open http://127.0.0.1:8769 in a WebCodecs-capable browser.\n'
cd "$out"
python3 -m http.server 8769 --bind 127.0.0.1
