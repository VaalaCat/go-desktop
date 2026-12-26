#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
# Disposable isolated fixture; explicit caller-specified Tiger binary or PATH.
tiger="${GO_DESKTOP_TIGER_BIN:-Xtigervnc}"
n="${GO_DESKTOP_TIGER_DISPLAY_NUMBER:-112}"
port="${GO_DESKTOP_TIGER_CLIPBOARD_PORT:-16112}"
work=$(mktemp -d)
pid=""
cleanup(){ if [ -n "$pid" ];then kill "$pid" 2>/dev/null||true;wait "$pid"||true;fi;rm -rf "$work"; };trap cleanup EXIT
target="127.0.0.1:$n"
touch "$work/server.auth" "$work/client.auth"
xauth -f "$work/server.auth" add "$target" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
xauth -f "$work/server.auth" nlist|sed 's/^..../ffff/'|xauth -f "$work/client.auth" nmerge -
mkdir -p benchmarks/clipboard-p11
XAUTHORITY="$work/server.auth" "$tiger" ":$n" -geometry 800x600 -depth 24 -nolisten unix -nolisten local -listen tcp -auth "$work/server.auth" -noreset -localhost yes -interface 127.0.0.1 -rfbport "$port" -SecurityTypes None -AlwaysShared=1 >benchmarks/clipboard-p11/tiger.log 2>&1 &
pid=$!
export DISPLAY="$target" XAUTHORITY="$work/client.auth"
for i in $(seq 1 70);do xdpyinfo >/dev/null 2>&1&&break;kill -0 "$pid"||{ cat benchmarks/clipboard-p11/tiger.log;exit 1; };sleep .1;done
kill -0 "$pid"
GO_DESKTOP_TIGER_CLIPBOARD_SCREENSHOT="$PWD/benchmarks/clipboard-p11/tiger-clipboard-live.png" GO_DESKTOP_TEST_X11_DISPLAY="$target" GO_DESKTOP_TEST_TIGER_RFB="127.0.0.1:$port" GO_DESKTOP_TEST_X11_OWNED=1 go test ./protocol/rfb -run '^TestActualTigerVNCClipboardWire$' -v -count=1 | tee benchmarks/clipboard-p11/tiger-wire.log
