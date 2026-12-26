#!/usr/bin/env bash
# An isolated authenticated fixture; never use inherited DISPLAY/XAUTHORITY.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
root="$PWD"
num="${GO_DESKTOP_WEAKNET_XORG_DISPLAY:-176}"
if [[ ! "$num" =~ ^[0-9]+$ || -e "/tmp/.X$num-lock" || -e "/tmp/.X11-unix/X$num" ]];then
 echo "refusing occupied display";exit 1
fi
out="${1:?output directory required}";mkdir -p "$out";out="$(cd "$out"&&pwd)"
auth=$(mktemp);clientauth=$(mktemp);pid=""
dims="${GO_DESKTOP_WEAKNET_SIZE:-800x600}"
config="$root/backend/x11/testdata/xorg-dummy.conf"
customconfig=""
if [[ "$dims" == "1920x1080" ]];then
 customconfig=$(mktemp)
 sed '/Modeline "800x600"/i\  Modeline "1920x1080" 148.50 1920 2008 2052 2200 1080 1084 1089 1125 +HSync +VSync' "$config" |   sed 's/Modes "800x600" "640x480"/Modes "1920x1080" "800x600" "640x480"/;s/Virtual 1024 768/Virtual 1920 1080/' >"$customconfig"
 config="$customconfig"
elif [[ "$dims" != "800x600" ]];then
 echo "unsupported test geometry $dims (800x600 or 1920x1080)";rm -f "$auth" "$clientauth";exit 1
fi
cleanup(){ if [[ -n "$pid" ]];then kill "$pid" 2>/dev/null||true;wait "$pid" 2>/dev/null||true;fi;rm -f "$auth" "$clientauth"; [[ -z "$customconfig" ]] || rm -f "$customconfig"; }
trap cleanup EXIT
target=":$num";listen=(-nolisten tcp)
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then
 target="127.0.0.1:$num";listen=(-nolisten unix -nolisten local -listen tcp)
fi
cookie="$(openssl rand -hex 16)"
xauth -f "$auth" add "$target" MIT-MAGIC-COOKIE-1 "$cookie";unset cookie
if [[ "$target" == 127.0.0.1:* ]];then
 xauth -f "$auth" nlist|sed 's/^..../ffff/'|xauth -f "$clientauth" nmerge -
else cp "$auth" "$clientauth";fi
XAUTHORITY="$auth" /usr/lib/xorg/Xorg ":$num" -config "$config" -logfile "$out/xorg.log" -noreset "${listen[@]}" -novtswitch -sharevts -auth "$auth" >"$out/xorg-stderr.txt" 2>&1 &pid=$!
for i in $(seq 1 50);do
 if DISPLAY="$target" XAUTHORITY="$clientauth" xdpyinfo >"$out/display.txt" 2>/dev/null;then break;fi
 kill -0 "$pid"||{ cat "$out/xorg-stderr.txt";exit 1; };sleep .1
done
kill -0 "$pid";grep "dimensions:.*$dims" "$out/display.txt"
for scene in scroll editor drag;do
 DISPLAY="$target" XAUTHORITY="$clientauth" GO_DESKTOP_TEST_X11_OWNED=1 /usr/bin/python3 benchmarks/weaknet/gtk_trace.py "$scene" "$out/$scene.rgb" --width "${dims%x*}" --height "${dims#*x}"
done
