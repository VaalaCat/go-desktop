#!/usr/bin/env bash
# Requires an Xorg dummy driver, xauth, xdpyinfo, OpenSSL, Python3/PyGObject GTK3.
# Only the isolated synthetic GTK desktop is captured or controlled.
set -euo pipefail
cd "$(dirname "$0")/.."
out=${GO_DESKTOP_GTK_REPORT_DIR:-$(mktemp -d)}
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)
auth="$work/auth"
client="$work/client"
touch "$auth" "$client"
n=${GO_DESKTOP_GTK_DISPLAY_NUMBER:-96}
[[ "$n" =~ ^[0-9]+$ ]] && (( n >= 90 && n <= 199 )) || { echo "Choose an unused display 90–199" >&2; exit 1; }
[[ ! -e "/tmp/.X$n-lock" && ! -e "/tmp/.X11-unix/X$n" ]] || { echo "Display :$n is already in use" >&2; exit 1; }
target="127.0.0.1:$n"
xauth -f "$auth" add "$target" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
xauth -f "$auth" nlist | sed 's/^..../ffff/' | xauth -f "$client" nmerge -
XAUTHORITY="$auth" Xorg ":$n" -config "$PWD/backend/x11/testdata/xorg-dummy.conf" -nolisten unix -nolisten local -listen tcp -auth "$auth" -noreset -logfile "$out/xorg.log" -sharevts > "$out/xorg-console.log" 2>&1 &
pid=$!
trap 'kill -TERM "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; rm -rf "$work"' EXIT
export DISPLAY="$target" XAUTHORITY="$client"
ready=false
for i in $(seq 1 100); do
    kill -0 "$pid" || { cat "$out/xorg-console.log"; exit 1; }
    if xdpyinfo >"$out/display.txt" 2>/dev/null; then ready=true; break; fi
    sleep .1
done
[[ "$ready" = true ]] || { echo "Owned display failed to start" >&2; exit 1; }
kill -0 "$pid"
grep 'dimensions:' "$out/display.txt"
export GO_DESKTOP_TEST_X11_OWNED=1 GO_DESKTOP_TEST_X11_DISPLAY="$target"
if (($# == 0)); then set -- lan weak loss; fi
for protocol in ${GO_DESKTOP_GTK_PROTOCOLS:-gds1}; do
    case "$protocol" in gds1) target_pkg=./protocol/session ;; vnc) target_pkg=./protocol/rfb ;; rdp) target_pkg=./protocol/rdp/integration ;; *) echo "Unknown protocol: $protocol" >&2; exit 1;; esac
for mode in "$@"; do
    case "$mode" in lan|weak|loss) ;; *) echo "Unknown profile: $mode" >&2; exit 1;; esac
    GO_DESKTOP_GTK_LINK="$mode" GO_DESKTOP_GTK_SCREENSHOT="$out/$protocol-$mode.png" "${GO:-go}" test "$target_pkg" -run '^TestOwnedGTKDesktopInteraction$' -count=1 -v -timeout 60s | tee "$out/$protocol-$mode.log"
done
done
echo "Reports: $out"
