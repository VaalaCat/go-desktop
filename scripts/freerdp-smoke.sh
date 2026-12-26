#!/usr/bin/env bash
# Real FreeRDP viewer against an isolated synthetic server, never the user's desktop.
# Dependencies (test only): Xvfb, xauth, xdpyinfo, ImageMagick import, Pillow, FreeRDP 3.x.
set -euo pipefail
umask 077
root="$(cd "$(dirname "$0")/.." && pwd)"
bin="${GO_DESKTOP_BIN:?path to built unified go-desktop}"
client="${GO_DESKTOP_FREERDP_BIN:-xfreerdp3}"
xvfb="${GO_DESKTOP_XVFB_BIN:-Xvfb}"
number="${GO_DESKTOP_RDP_TEST_NUMBER:-129}"
out="${GO_DESKTOP_RDP_SMOKE_OUT:-$(mktemp -d)}"
mkdir -p "$out";out="$(cd "$out" && pwd)"
tmp="$(mktemp -d)";auth="$tmp/auth"; touch "$auth"
# Isolate FreeRDP certificate cache and config, never modify an operator trust store.
mkdir -p "$tmp/home" "$tmp/config" "$tmp/data" "$tmp/cache"
export HOME="$tmp/home" XDG_CONFIG_HOME="$tmp/config" XDG_DATA_HOME="$tmp/data" XDG_CACHE_HOME="$tmp/cache"
serverpid="" xvfbpid="" viewerpid=""
cleanup(){
 for pid in "$viewerpid" "$serverpid" "$xvfbpid"; do
   if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
 done
 [[ ! -f "$tmp/server.log" ]] || cp "$tmp/server.log" "$out/server.log"
 rm -rf "$tmp"
}
trap cleanup EXIT
target=":$number"; listen=(-nolisten tcp)
# Dedicated test runner only; use ephemeral Xauth on socket-restricted CI.
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]]; then
 target="127.0.0.1:$number";listen=(-nolisten unix -nolisten local -listen tcp)
fi
cookie="$(openssl rand -hex 16)"
xauth -f "$auth" add "$target" MIT-MAGIC-COOKIE-1 "$cookie"
unset cookie
XAUTHORITY="$auth" "$xvfb" ":$number" -screen 0 800x600x24 "${listen[@]}" -noreset -auth "$auth" >"$tmp/xvfb.log" 2>&1 & xvfbpid=$!
export DISPLAY="$target" XAUTHORITY="$auth"
ready=0
for i in $(seq 1 80); do
 kill -0 "$xvfbpid" 2>/dev/null || { cat "$tmp/xvfb.log"; exit 1; }
 if xdpyinfo >"$tmp/display.txt" 2>/dev/null; then ready=1;break;fi;sleep .1
done
((ready)) && grep -q 'dimensions:.*800x600' "$tmp/display.txt" || { echo "Test Xvfb did not start";exit 1; }
# Do not interact with an unrelated display if our fixture failed.
kill -0 "$xvfbpid"
secret="$(openssl rand -hex 12)"
security="${GO_DESKTOP_RDP_SECURITY:-tls}"
[[ "$security" == tls || "$security" == nla ]] || { echo "Invalid fixture security mode";exit 1; }
"$bin" serve --synthetic --width 640 --height 360 --view-only --protocol rdp --rdp-security "$security" --rdp-listen 127.0.0.1:0 --http= --username demo --password "$secret" >"$tmp/server.log" 2>&1 & serverpid=$!
for i in $(seq 1 80);do grep -q '^RDP certificate:' "$tmp/server.log"&&break;kill -0 "$serverpid";sleep .1;done
addr="$(sed -n 's|^RDP listening: rdp://||p' "$tmp/server.log"|head -1)"
pin="$(sed -n 's/^RDP certificate: SHA256://p' "$tmp/server.log"|head -1)"
[[ "$addr" =~ ^127\.0\.0\.1:[0-9]+$ ]] && [[ "$pin" =~ ^[0-9a-fA-F]{64}$ ]] || { echo "Missing server address/pin";cat "$tmp/server.log";exit 1; }
"$client" /version >"$out/freerdp-version.txt" 2>&1
args=( "/v:$addr" /u:demo /size:640x360 /bpp:32 /log-level:WARN /timeout:5000 "-decorations" )
if [[ -n "${GO_DESKTOP_FREERDP_AUTH_PKG:-}" ]];then args+=("/auth-pkg-list:$GO_DESKTOP_FREERDP_AUTH_PKG");fi
# Pin from the owned server log (do not disable certificate validation).
# TLS-only verifies actual server support, while default negotiation is separate.
verify_frame(){
 python3 - "$1" <<'PY'
from PIL import Image
from collections import Counter
import sys
im=Image.open(sys.argv[1]).convert("RGB");c=Counter(im.getdata())
assert c[(29,43,60)] >= 80000, f"missing decoded synthetic canvas ({c[(29,43,60)]} pixels)"
assert c[(35,51,72)] >= 30000, f"missing decoded status and input bars ({c[(35,51,72)]} pixels)"
print("Verified exact visible synthetic colors from FreeRDP renderer")
PY
}
lane(){
 local mode="$1";shift
 xsetroot -solid '#222222'
 "$client" "${args[@]}" "/p:$secret" "/cert:fingerprint:sha256:$pin" "$@" >"$out/$mode-client.log" 2>&1 & viewerpid=$!
 local ok=0
 for i in $(seq 1 30);do
   kill -0 "$xvfbpid" || return 1
   kill -0 "$viewerpid" 2>/dev/null || break
   if import -window root "$tmp/frame.png" 2>/dev/null && verify_frame "$tmp/frame.png" >/dev/null 2>&1; then
     cp "$tmp/frame.png" "$out/$mode.png"; ok=1;break
   fi
   sleep .3
 done
 kill "$viewerpid" 2>/dev/null || true; wait "$viewerpid" 2>/dev/null || true; viewerpid=""
 if ((ok)); then echo "PASS $mode: real rendered RDP image"; else echo "FAIL $mode";cat "$out/$mode-client.log";return 1;fi
 sleep .2
}
if [[ "$security" == nla ]]; then lane nla-required /sec:nla; else lane tls-only /sec:tls; fi
# Default FreeRDP negotiation lane: detects whether the stock client negotiates
# supported TLS without a manual security override.
lane default
# Negative checks: a timeout or a mere nonzero invocation error is not proof.
badpin="$(printf '0%.0s' {1..64})"
reject(){
 local log="$1" marker="$2";shift 2
 local status=0
 timeout 10 "$client" "${args[@]}" "$@" "/sec:$security" </dev/null >"$out/$log.log" 2>&1 || status=$?
 if ((status == 0 || status == 124 || status == 137)) ||
    ! grep -Eqi "$marker" "$out/$log.log"; then
   echo "FAIL $log (exit $status)";cat "$out/$log.log";return 1
 fi
 echo "PASS $log refused (exit $status)"
}
reject wrong-pin 'certificate not trusted|TLS_CONNECT_FAILED' "/p:$secret" "/cert:fingerprint:sha256:$badpin"
reject wrong-password 'DISCONNECT_PROVIDER|CONNECTION_STATE_LICENSING|LOGON_FAILURE|AUTHENTICATION_FAILED|STATUS_LOGON_FAILURE' "/p:bad-secret-not-correct" "/cert:fingerprint:sha256:$pin"
if [[ "$security" == nla ]]; then
 status=0
 timeout 10 "$client" "${args[@]}" "/p:$secret" "/cert:fingerprint:sha256:$pin" /sec:tls </dev/null >"$out/tls-downgrade.log" 2>&1 || status=$?
 if ((status==0 || status==124 || status==137)) || ! grep -Eqi 'NEGOTIATION|NLA|HYBRID|security' "$out/tls-downgrade.log"; then
  echo "FAIL TLS downgrade (exit $status)";cat "$out/tls-downgrade.log";exit 1
 fi
 echo "PASS TLS downgrade refused (exit $status)"
fi
unset secret
