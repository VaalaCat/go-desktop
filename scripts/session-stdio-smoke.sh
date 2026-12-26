#!/usr/bin/env bash
# Capture the root window of a disposable X11 server over Session stdio.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in go Xvfb xvfb-run xauth xsetroot; do
  if ! command -v "$tool" >/dev/null; then
    printf 'session stdio smoke: missing required command: %s\n' "$tool" >&2
    exit 1
  fi
done

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

go build -o "$scratch/gd" ./cmd/go-desktop
# xvfb-run owns the display and its Xauthority file. No host display is used.
xvfb-run -a -s '-screen 0 1280x720x24 -noreset -nolisten tcp' sh -ec '
  xsetroot -solid "#284060"
  "$1" capture-stdio -protocol session -out "$2" -- \
    "$1" native-stdio -backend x11 -protocol session -allow-input -allow-clipboard \
      -allow-resize -independent-cursor -video auto -x11-temporary-text-keymap
' smoke "$scratch/gd" "$scratch/frame.png"
go run ./scripts/testdata/check-desktop-png "$scratch/frame.png"
