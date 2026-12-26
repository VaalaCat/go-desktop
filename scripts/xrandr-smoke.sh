#!/bin/bash
# Isolated Xorg dummy display, requires a locally installed Xorg dummy driver.
# No installation, no mutation of the user's active X server. Authenticated.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
root="$PWD"
xorg="${GO_DESKTOP_XORG_BIN:-/usr/lib/xorg/Xorg}"
num="${GO_DESKTOP_XRANDR_TEST_NUMBER:-92}"
out="${GO_DESKTOP_XRANDR_TEST_OUT:-$(mktemp -d)}"
mkdir -p "$out";out="$(cd "$out" && pwd)"
auth="$(mktemp)";clientauth="$(mktemp)";pid=""
cleanup(){ if [[ -n "$pid" ]];then kill "$pid" 2>/dev/null||true;wait "$pid" 2>/dev/null||true;fi;rm -f "$auth" "$clientauth"; }
trap cleanup EXIT
target=":$num";listen=(-nolisten tcp)
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then
  # Only for an isolated fixture host where Unix sockets cannot listen.
  target="127.0.0.1:$num";listen=(-nolisten unix -nolisten local -listen tcp)
fi
cookie="$(openssl rand -hex 16)"
xauth -f "$auth" add "$target" MIT-MAGIC-COOKIE-1 "$cookie"
unset cookie
if [[ "$target" == 127.0.0.1:* ]];then
  xauth -f "$auth" nlist|sed 's/^..../ffff/'|xauth -f "$clientauth" nmerge -
else cp "$auth" "$clientauth";fi
XAUTHORITY="$auth" "$xorg" ":$num" -config "$root/backend/x11/testdata/xorg-dummy.conf" -logfile "$out/xorg.log" -noreset "${listen[@]}" -novtswitch -sharevts -auth "$auth" >"$out/xorg-stderr.txt" 2>&1 &pid=$!
ready=0
for i in $(seq 1 50);do
  if DISPLAY="$target" XAUTHORITY="$clientauth" xrandr >"$out/xrandr-before.txt" 2>/dev/null;then ready=1;break;fi
  kill -0 "$pid"||{ cat "$out/xorg-stderr.txt";exit 1; };sleep .1
done
((ready))||{ echo "Xorg fixture not ready";exit 1; }
kill -0 "$pid"||{ echo "Test-owned server exited; refusing to use display";exit 1; }
grep -q 'DUMMY0 connected primary 800x600' "$out/xrandr-before.txt"||{ echo "Wrong isolated fixture geometry";exit 1; }
XAUTHORITY="$clientauth" GO_DESKTOP_TEST_XRANDR_DISPLAY="$target" GO_DESKTOP_TEST_X11_OWNED=1 GO_DESKTOP_TEST_XRANDR_PNG="$out/native-resized.png" GO_DESKTOP_TEST_MONITOR_PNG="$out/native-monitor.png" GO_DESKTOP_TEST_RFB_RESIZE_PNG="$out/native-rfb-resized.png" GO_DESKTOP_TEST_DIRECT_RESIZE_PNG="$out/native-session-resized.png" CGO_ENABLED=0 go test ./backend/x11 -run '^TestOwnedXRandR(ModeSwitch|MonitorCapture|RFBSetDesktopSize|DirectSessionMode)$' -v -count=1 -timeout 45s|tee "$out/xrandr-test.txt"
echo "Actual native resized RFB framebuffer: $out/native-resized.png"
echo "Actual selected RandR monitor framebuffer: $out/native-monitor.png"
echo "Actual standard RFB resized framebuffer: $out/native-rfb-resized.png"
echo "Actual direct Session resized framebuffer: $out/native-session-resized.png"
