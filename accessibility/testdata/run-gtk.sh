#!/bin/bash
# Linux-only: new private D-Bus session and authenticated X display.
# Does not attach to the caller's existing desktop or D-Bus session.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'kill ${xp:-} ${dp:-} ${app:-} 2>/dev/null || true; rm -rf "$tmp"' EXIT
mkdir -p "$tmp/runtime"
chmod 700 "$tmp/runtime"
export XDG_RUNTIME_DIR="$tmp/runtime"
dbus-daemon --session --address=unix:path="$tmp/session" --fork --print-pid=1 >"$tmp/pid"
dp=$(cat "$tmp/pid")
export DBUS_SESSION_BUS_ADDRESS=unix:path="$tmp/session"
# Supply an unused display. Xvfb refuses an already-in-use display.
export DISPLAY="${GO_DESKTOP_AX_DISPLAY:-:116}"
export XAUTHORITY="$tmp/auth"
touch "$XAUTHORITY"
xauth add "$DISPLAY" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
"${GO_DESKTOP_AX_XVFB:-Xvfb}" "$DISPLAY" -screen 0 800x600x24 -auth "$XAUTHORITY" -nolisten tcp >"$tmp/x" 2>&1 & xp=$!
sleep 1
kill -0 "$xp" || { cat "$tmp/x"; exit 1; }
export GTK_MODULES=gail:atk-bridge
export NO_AT_BRIDGE=0
export GO_DESKTOP_AX_OUTPUT="$tmp/clicked"
python3 testdata/gtk-fixture.py & app=$!
export GO_DESKTOP_AX_PID="$app"
export GO_DESKTOP_AX_SESSION="$DBUS_SESSION_BUS_ADDRESS"
CGO_ENABLED=0 go test -count=1 -v -run '^TestLiveGTK$' .
