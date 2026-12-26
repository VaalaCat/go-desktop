#!/bin/bash
# Actual TigerVNC 1.15 benchmark. Requires Xtigervnc, xauth, xdpyinfo,
# xsetroot and Go. Never uses an existing DISPLAY. No system install/upload.
# Set GO_DESKTOP_X11_TCP_FIXTURE=1 only in a trusted isolated environment
# where AF_UNIX is unavailable. Xauth remains enabled.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
root="$PWD"; tiger="${GO_DESKTOP_TIGER_BIN:-Xtigervnc}"
n="${GO_DESKTOP_TIGER_DISPLAY_NUMBER:-98}"; d=":$n"
out="${GO_DESKTOP_TIGER_OUT:-$(mktemp -d)}";mkdir -p "$out";out="$(cd "$out" && pwd)"
work="$(mktemp -d)";auth="$work/server.auth";client="$work/client.auth";touch "$auth" "$client"
pid="";vaala="";cleanup(){ [[ -z "$vaala" ]]||{ kill -TERM "$vaala" 2>/dev/null||true;wait "$vaala"||true; };[[ -z "$pid" ]]||{ kill -TERM "$pid" 2>/dev/null||true;wait "$pid"||true; };rm -rf "$work";};trap cleanup EXIT
listen=(-nolisten tcp); if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then d="127.0.0.1:$n";listen=(-nolisten unix -nolisten local -listen tcp);fi
xauth -f "$auth" add "$d" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then xauth -f "$auth" nlist | sed 's/^..../ffff/' | xauth -f "$client" nmerge -;else cp "$auth" "$client";fi
CGO_ENABLED=0 go build -buildvcs=false -o "$work/go-desktop" ./cmd/go-desktop
CGO_ENABLED=0 go build -buildvcs=false -o "$work/bench" ./benchmarks/p2/nativebench
XAUTHORITY="$auth" "$tiger" ":$n" -geometry 1920x1080 -depth 24 "${listen[@]}" -auth "$auth" -noreset -localhost yes -interface 127.0.0.1 -rfbport 15998 -SecurityTypes None -AlwaysShared=1 -FrameRate=30 >"$out/tiger-encoding.log" 2>&1 &
pid=$!;export DISPLAY="$d" XAUTHORITY="$client"
for i in $(seq 1 70);do xdpyinfo >"$out/tiger-display.txt" 2>/dev/null && break;kill -0 "$pid"||{ cat "$out/tiger-encoding.log";exit 1; };sleep .1;done
kill -0 "$pid";grep 'dimensions:.*1920x1080' "$out/tiger-display.txt"
xsetroot -solid '#20466b';"$work/go-desktop" capture --addr 127.0.0.1:15998 --encoding zrle --out "$out/tiger-zrle.png"
xsetroot -solid '#136f63';"$work/go-desktop" capture --addr 127.0.0.1:15998 --encoding tight --out "$out/tiger-tight.png"
if [[ "${GO_DESKTOP_PROFILE:-0}" == 1 ]];then echo 'CPU profiling is no longer available in serve.' >&2;fi
"$work/go-desktop" serve --protocol vnc --http= --vnc-listen 127.0.0.1:15997 --backend x11 --fps 30 >"$out/go-desktop.log" 2>&1 &
vaala=$!;for i in $(seq 1 100);do grep -q 'VNC listening:' "$out/go-desktop.log"&&break;kill -0 "$vaala"||{ cat "$out/go-desktop.log";exit 1; };sleep .1;done
grep 'VNC listening:' "$out/go-desktop.log"
GO_DESKTOP_TEST_X11_OWNED=1 "$work/bench" "$pid" "$vaala" | tee "$out/tiger-native-comparison.txt"
kill -TERM "$vaala";wait "$vaala";vaala=""
echo "Local results: $out"
