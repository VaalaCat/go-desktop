#!/usr/bin/env bash
# Two isolated, authenticated Xvfb displays; no user display or external listener.
set -euo pipefail; umask 077
cd "$(dirname "$0")/../../.."
xvfb="${GO_DESKTOP_XVFB_BIN:-Xvfb}"
viewer="${GO_DESKTOP_TIGER_VIEWER_BIN:-xtigervncviewer}"
out="${GO_DESKTOP_TIGER_VIEWER_OUT:-$(mktemp -d)}"; mkdir -p "$out";out="$(cd "$out"&&pwd)"
work=$(mktemp -d); a=0;b=0;wm=0
cleanup(){ for pid in "$wm" "$a" "$b";do if [ "$pid" != 0 ];then kill "$pid" 2>/dev/null || :;wait "$pid" 2>/dev/null||:;fi;done;rm -rf "$work"; };trap cleanup EXIT
n="${GO_DESKTOP_TEST_SOURCE_NUMBER:-94}";m="${GO_DESKTOP_TEST_VIEWER_NUMBER:-95}"; test "$n" != "$m"
start(){
 local num="$1" role="$2" geometry="$3" target="127.0.0.1:$1"
 touch "$work/$role.server" "$work/$role.client"
 xauth -f "$work/$role.server" add "$target" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
 xauth -f "$work/$role.server" nlist|sed 's/^..../ffff/'|xauth -f "$work/$role.client" nmerge -
 XAUTHORITY="$work/$role.server" "$xvfb" ":$num" -screen 0 "$geometry"x24 -nolisten unix -nolisten local -listen tcp -noreset -auth "$work/$role.server" >"$out/$role-xvfb.log" 2>&1 &
 last=$!
}
start "$n" source 800x600;a=$last;start "$m" viewer 1024x768;b=$last
ready(){
 local num="$1" role="$2" pid="$3" geometry="$4"
 for i in $(seq 1 50);do
  if DISPLAY="127.0.0.1:$num" XAUTHORITY="$work/$role.client" xdpyinfo >"$out/$role-display.txt" 2>/dev/null;then kill -0 "$pid";grep -q "dimensions:.*$geometry" "$out/$role-display.txt";return;fi
  kill -0 "$pid"; sleep .1
 done
 return 1
}
ready "$n" source "$a" 800x600;ready "$m" viewer "$b" 1024x768
touch "$work/both.client"
for role in source viewer;do xauth -f "$work/$role.client" nlist | xauth -f "$work/both.client" nmerge -;done
GO_DESKTOP_TEST_X11_OWNED=1 GO_DESKTOP_TEST_X11_DISPLAY="127.0.0.1:$n" XAUTHORITY="$work/both.client" GO_DESKTOP_TEST_VIEWER_DISPLAY="127.0.0.1:$m" GO_DESKTOP_TEST_VIEWER_AUTH="$work/viewer.client" GO_DESKTOP_TEST_TIGER_VIEWER="$viewer" GO_DESKTOP_TEST_TIGER_VIEWER_PNG="$out/tiger-viewer.png" CGO_ENABLED=0 go test ./backend/x11 -run '^TestOwnedStockTigerViewer$' -count=1 -v -timeout 25s|tee "$out/tiger-viewer.txt"
