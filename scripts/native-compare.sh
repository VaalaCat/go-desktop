#!/bin/bash
# Real protocol comparison on one authenticated isolated TigerVNC X display.
# RDP is the pinned yardparty server and independent gen2brain client, not Windows mstsc.
set -euo pipefail
umask 077
cd "$(dirname "$0")/..";root="$PWD"
tiger="${GO_DESKTOP_TIGER_BIN:-Xtigervnc}"
geometry="${GO_DESKTOP_TEST_GEOMETRY:-1920x1080}"
 fps="${GO_DESKTOP_TEST_FPS:-30}"
out="${GO_DESKTOP_COMPARE_OUT:-$(mktemp -d)}";mkdir -p "$out";out="$(cd "$out"&&pwd)"
work="$(mktemp -d)";auth="$work/server.auth";client="$work/client.auth";touch "$auth" "$client"
n="${GO_DESKTOP_TIGER_DISPLAY_NUMBER:-98}";d=":$n"
pids=();cleanup(){ for pid in "${pids[@]}";do kill -TERM "$pid" 2>/dev/null||true;done;for pid in "${pids[@]}";do wait "$pid" 2>/dev/null||true;done;rm -rf "$work";};trap cleanup EXIT
listen=(-nolisten tcp)
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then d="127.0.0.1:$n";listen=(-nolisten unix -nolisten local -listen tcp);fi
xauth -f "$auth" add "$d" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then xauth -f "$auth" nlist|sed 's/^..../ffff/'|xauth -f "$client" nmerge -;else cp "$auth" "$client";fi
CGO_ENABLED=0 go build -buildvcs=false -o "$work/go-desktop" ./cmd/go-desktop
(cd protocol/rdp;CGO_ENABLED=0 go build -buildvcs=false -o "$work/compare" ./benchmarks/nativecompare)
XAUTHORITY="$auth" "$tiger" ":$n" -geometry "$geometry" -depth 24 "${listen[@]}" -auth "$auth" -noreset -localhost yes -interface 127.0.0.1 -rfbport 15998 -SecurityTypes None -AlwaysShared=1 -FrameRate="$fps" >"$out/tiger.log" 2>&1 &
pid=$!;pids+=("$pid");export DISPLAY="$d" XAUTHORITY="$client" GO_DESKTOP_TEST_X11_OWNED=1
for i in $(seq 1 70);do xdpyinfo >"$out/display.txt" 2>/dev/null&&break;kill -0 "$pid";sleep .1;done
kill -0 "$pid";grep "dimensions:.*$geometry" "$out/display.txt"
opts=();if [[ "${GO_DESKTOP_TRUST_DAMAGE:-0}" == 1 ]];then opts+=(-trust-damage);fi
if [[ "${GO_DESKTOP_COALESCE_DAMAGE:-0}" == 1 ]];then opts+=(-coalesce-damage);fi
if [[ "${GO_DESKTOP_PROFILE:-0}" == 1 ]];then echo 'CPU profiling is no longer available in serve.' >&2;fi
"$work/go-desktop" serve --protocol vnc --http= --vnc-listen 127.0.0.1:15997 --backend x11 --fps "$fps" >"$out/vaala.log" 2>&1 &
vp=$!;pids+=("$vp")
"$work/compare" serve -fps "$fps" -pin "$work/pin" "${opts[@]}" >"$out/rdp.log" 2>&1 &
rp=$!;pids+=("$rp")
for i in $(seq 1 100);do grep -q 'VNC listening:' "$out/vaala.log"&&grep -q 'RDP ready' "$out/rdp.log"&&break;kill -0 "$vp";kill -0 "$rp";sleep .1;done
grep 'VNC listening:' "$out/vaala.log";grep 'RDP ready' "$out/rdp.log"
encodings=${GO_DESKTOP_ENCODINGS:-tight zrle};read -r firstencoding _ <<< "$encodings"
failed=0
for only in ${GO_DESKTOP_ONLY:-all};do
for scenario in ${GO_DESKTOP_SCENARIOS:-patch scroll video};do
 for encoding in $encodings;do
  if [[ "$only" == rdp && "$encoding" != "$firstencoding" ]];then continue;fi
  nframes="${GO_DESKTOP_FRAMES:-30}"
  printf 'Running %s %s %s %s frames\n' "$geometry" "$scenario" "$encoding" "$nframes"
  if ! "$work/compare" bench -only "$only" -fps "$fps" -encoding "$encoding" -scenario "$scenario" -frames "$nframes" -frame-timeout "${GO_DESKTOP_FRAME_TIMEOUT:-30s}" -tiger-pid "$pid" -godesktop-pid "$vp" -rdp-pid "$rp" -pin "$work/pin" -png "$out/$only-$scenario-$encoding.png" 2>&1 |tee "$out/$only-$scenario-$encoding.jsonl"; then
    echo "FAILED $only $scenario $encoding: exact fixture or endpoint error" |tee -a "$out/failures.txt"; failed=1
  fi
 done
done
done
exit "$failed"
