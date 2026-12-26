#!/bin/bash
# Provisions a dedicated, authenticated Xvfb. Never takes screenshots of
# existing user displays. No system install or upload. Output: actual RFB PNG.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
root="$PWD"
xvfb="${GO_DESKTOP_XVFB_BIN:-Xvfb}"
number="${GO_DESKTOP_X11_TEST_NUMBER:-97}"
out="${GO_DESKTOP_X11_SMOKE_OUT:-$(mktemp -d)}"
mkdir -p "$out"; out="$(cd "$out" && pwd)"
auth="$(mktemp)"
clientauth="$(mktemp)"
pid=""
cleanup(){ if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi; rm -f "$auth" "$clientauth"; }
trap cleanup EXIT
cookie="$(openssl rand -hex 16)"
target=":$number"
listen=(-nolisten tcp)
# Only for a dedicated isolated test environment that cannot create Unix
# sockets. Keep authentication enabled. Do not use this on shared networks.
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]]; then
 target="127.0.0.1:$number";listen=(-nolisten unix -nolisten local -listen tcp)
fi
xauth -f "$auth" add "$target" MIT-MAGIC-COOKIE-1 "$cookie"
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]]; then
 # XGB's Xauthority parser matches FamilyLocal/FamilyWild only. The
 # client-side entry is wildcard for this one ephemeral random cookie;
 # Xvfb still enforces the matching MIT-MAGIC-COOKIE-1 on every connection.
 xauth -f "$auth" nlist | sed 's/^..../ffff/' | xauth -f "$clientauth" nmerge -
else cp "$auth" "$clientauth"; fi
unset cookie
XAUTHORITY="$auth" "$xvfb" ":$number" -screen 0 800x600x24 "${listen[@]}" -noreset -auth "$auth" >"$out/xvfb.log" 2>&1 &
pid=$!
ready=0
for i in $(seq 1 50); do
 if DISPLAY="$target" XAUTHORITY="$clientauth" xdpyinfo >"$out/display.txt" 2>/dev/null; then ready=1;break;fi
 kill -0 "$pid" || { cat "$out/xvfb.log";exit 1; };sleep .1
done
((ready)) || { echo "X server did not become ready"; exit 1; }
kill -0 "$pid" || { echo "Test-owned server exited; refusing to use display"; exit 1; }
if ! grep -q 'dimensions:.*800x600' "$out/display.txt"; then echo "Wrong fixture dimensions";exit 1;fi
pattern="${GO_DESKTOP_X11_TEST_PATTERN:-^TestOwnedX11NativeRoundTrip$}"
GO_DESKTOP_TEST_X11_DISPLAY="$target" GO_DESKTOP_TEST_X11_OWNED=1 GO_DESKTOP_X11_SCREENSHOT="$out/x11-live.png" GO_DESKTOP_X11_CLIPBOARD_SCREENSHOT="$out/clipboard-live.png" XAUTHORITY="$clientauth" CGO_ENABLED=0 go test "$root/backend/x11" -run "$pattern" -count=1 -v -timeout 35s | tee "$out/x11-live-test.txt"
if [[ -f "$out/x11-live.png" ]]; then echo "Actual native X11 window screenshot captured via RFB: $out/x11-live.png"; fi
if [[ -f "$out/clipboard-live.png" ]]; then echo "Actual native X11 clipboard screenshot: $out/clipboard-live.png"; fi
