#!/bin/bash
# One actual client endpoint at a time on a single authenticated TigerVNC X
# server. Unused Vaala/RDP/Session capture pumps are stopped, not merely disconnected.
# Native comparator uses real Tiger, Vaala RFB and pinned Yardparty wire RDP.
set -euo pipefail
umask 077
cd "$(dirname "$0")/..";root="$PWD"
tiger="${GO_DESKTOP_TIGER_BIN:-Xtigervnc}"
geometry="${GO_DESKTOP_TEST_GEOMETRY:-1920x1080}"
fps="${GO_DESKTOP_TEST_FPS:-30}"
out="${GO_DESKTOP_COMPARE_OUT:-$(mktemp -d)}";mkdir -p "$out";out="$(cd "$out"&&pwd)"
work="$(mktemp -d)";auth="$work/server.auth";client="$work/client.auth";touch "$auth" "$client"
n="${GO_DESKTOP_TIGER_DISPLAY_NUMBER:-98}";d=":$n"
tp=0;vp=0;rp=0;sp=0
stop() { local pid="$1";if [[ "$pid" != 0 ]];then kill -TERM "$pid" 2>/dev/null||true;wait "$pid" 2>/dev/null||true;fi;}
cleanup() { stop "$vp";stop "$rp";stop "$sp";stop "$tp";rm -rf "$work";}
trap cleanup EXIT
listen=(-nolisten tcp)
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then d="127.0.0.1:$n";listen=(-nolisten unix -nolisten local -listen tcp);fi
xauth -f "$auth" add "$d" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then xauth -f "$auth" nlist|sed 's/^..../ffff/'|xauth -f "$client" nmerge -;else cp "$auth" "$client";fi
if [[ " ${GO_DESKTOP_ONLY:-vaala tiger rdp} " == *" vaala "* ]];then
  CGO_ENABLED=0 go build -buildvcs=false -o "$work/go-desktop" ./cmd/go-desktop
fi
(cd protocol/rdp;CGO_ENABLED=0 go build -buildvcs=false -o "$work/compare" ./benchmarks/nativecompare)
XAUTHORITY="$auth" "$tiger" ":$n" -geometry "$geometry" -depth 24 "${listen[@]}" -auth "$auth" -noreset -localhost yes -interface 127.0.0.1 -rfbport 15998 -SecurityTypes None -AlwaysShared=1 -FrameRate="$fps" >"$out/tiger.log" 2>&1 &
tp=$!;export DISPLAY="$d" XAUTHORITY="$client" GO_DESKTOP_TEST_X11_OWNED=1
for i in $(seq 1 70);do xdpyinfo >"$out/display.txt" 2>/dev/null&&break;kill -0 "$tp";sleep .1;done
kill -0 "$tp";grep "dimensions:.*$geometry" "$out/display.txt"
opts=();if [[ "${GO_DESKTOP_TRUST_DAMAGE:-0}" == 1 ]];then opts+=(-trust-damage);fi
if [[ "${GO_DESKTOP_COALESCE_DAMAGE:-0}" == 1 ]];then opts+=(-coalesce-damage);fi
waitready() { local pid="$1" file="$2" needle="$3";for i in $(seq 1 150);do grep -q "$needle" "$file"&&break;kill -0 "$pid";sleep .1;done;grep "$needle" "$file";}
encodings=${GO_DESKTOP_ENCODINGS:-tight zrle};read -r firstencoding _ <<< "$encodings"
failed=0
for only in ${GO_DESKTOP_ONLY:-vaala tiger rdp};do
  case "$only" in vaala|tiger|rdp|rdp-gfx|session) ;;*)echo "unsupported isolated endpoint $only";exit 2;;esac
  if [[ "$only" == vaala ]];then
    if [[ "${GO_DESKTOP_PROFILE:-0}" == 1 ]];then echo 'CPU profiling is no longer available in serve.' >&2;fi
    "$work/go-desktop" serve --protocol vnc --http= --vnc-listen 127.0.0.1:15997 --backend x11 --fps "$fps" >"$out/vaala.log" 2>&1 &
    vp=$!;waitready "$vp" "$out/vaala.log" "VNC listening:"
  elif [[ "$only" == rdp || "$only" == rdp-gfx ]];then
    gfxopts=();if [[ "$only" == rdp-gfx ]];then gfxopts+=(-lossless-gfx);fi
    "$work/compare" serve -fps "$fps" -pin "$work/pin" "${opts[@]}" "${gfxopts[@]}" >"$out/$only.log" 2>&1 &
    rp=$!;waitready "$rp" "$out/$only.log" "RDP ready"
  elif [[ "$only" == session ]];then
    "$work/compare" serve-session -fps "$fps" -pin "$work/pin" "${opts[@]}" >"$out/session.log" 2>&1 &
    sp=$!;waitready "$sp" "$out/session.log" "Session ready"
  fi
  for scenario in ${GO_DESKTOP_SCENARIOS:-scroll video full};do
    for encoding in $encodings;do
      if [[ ( "$only" == rdp || "$only" == rdp-gfx || "$only" == session ) && "$encoding" != "$firstencoding" ]];then continue;fi
      wireencoding="$encoding";if [[ "$only" == session ]];then wireencoding=native;fi
      profileopts=();if [[ "$only" == tiger || "$only" == vaala ]];then
        profileopts+=(-rfb-profile "${GO_DESKTOP_RFB_PROFILE:-legacy}");if [[ "${GO_DESKTOP_RFB_LASTRECT:-0}" == 1 ]];then profileopts+=(-rfb-lastrect);fi
      fi
      nframes="${GO_DESKTOP_FRAMES:-12}"
      clockopts=();pngopts=(-png "$out/$only-$scenario-$wireencoding.png")
      if [[ "${GO_DESKTOP_SOURCE_CLOCK:-0}" == 1 ]];then clockopts=(-source-clock -age-budget "${GO_DESKTOP_AGE_BUDGET:-100ms}");pngopts=();fi
      printf 'Isolated %s %s %s %s %s exact frames\n' "$only" "$geometry" "$scenario" "$wireencoding" "$nframes"
      if ! "$work/compare" bench -only "$only" -fps "$fps" -encoding "$wireencoding" "${profileopts[@]}" -scenario "$scenario" -frames "$nframes" -frame-timeout "${GO_DESKTOP_FRAME_TIMEOUT:-30s}" -tiger-pid "$tp" -godesktop-pid "$vp" -rdp-pid "$rp" -session-pid "$sp" -pin "$work/pin" "${clockopts[@]}" "${pngopts[@]}" 2>&1 |tee "$out/$only-$scenario-$wireencoding.jsonl";then
        echo "FAILED $only $scenario $wireencoding: exact fixture or endpoint error" |tee -a "$out/failures.txt";failed=1
      fi
    done
  done
  if [[ "$vp" != 0 ]];then
    stop "$vp";vp=0
  fi
  stop "$rp";rp=0
  stop "$sp";sp=0
done
exit "$failed"
