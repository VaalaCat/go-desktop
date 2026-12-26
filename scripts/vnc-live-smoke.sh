#!/usr/bin/env bash
# Exercise two stock RFB servers over loopback in a disposable container.
set -euo pipefail
cd "$(dirname "$0")/.."
if ! command -v docker >/dev/null || ! docker info >/dev/null 2>&1; then
    echo 'vnc-live-smoke: Docker and a reachable Docker daemon are required' >&2
    exit 1
fi
work=$(mktemp -d)
container=''
trap 'if [[ -n $container ]]; then docker stop "$container" >/dev/null; fi; rm -rf "$work"' EXIT
CGO_ENABLED=0 go test -c -o "$work/rfb.test" ./protocol/rfb
container=$(docker run -d --rm --init debian:12 sleep infinity)
echo 'Installing Debian VNC fixtures; a cold apt run can take several minutes.'
docker exec "$container" sh -ec 'apt-get -qq update; DEBIAN_FRONTEND=noninteractive apt-get -qq install -y --no-install-recommends tigervnc-standalone-server tigervnc-tools x11vnc xvfb xterm openbox xclip xdotool x11-xserver-utils x11-utils xauth xfonts-base >/tmp/install.log 2>&1 || { cat /tmp/install.log; exit 1; }'
docker cp "$work/rfb.test" "$container:/tmp/rfb.test"
docker exec -i "$container" sh -s <<'CONTAINER'
set -eu
work=$(mktemp -d)
export GO_DESKTOP_VNC_LIVE_DIR=$work
export HOME=$work XAUTHORITY=$work/xauth LC_ALL=C.UTF-8
password=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
printf '%s' "$password" > "$work/password"
chmod 600 "$work/password"
printf '%s\n' "$password" | vncpasswd -f > "$work/vncpass"
chmod 600 "$work/vncpass"
for display in :91 :92; do
    xauth add "$display" MIT-MAGIC-COOKIE-1 "$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
done
Xtigervnc :91 -geometry 640x480 -depth 24 -nolisten tcp -noreset -localhost -rfbport 5997 -SecurityTypes VncAuth -PasswordFile "$work/vncpass" -auth "$XAUTHORITY" >"$work/tiger.log" 2>&1 &
echo "$!" > "$work/tiger.pid"
Xvfb :92 -screen 0 640x480x24 -nolisten tcp -auth "$XAUTHORITY" -noreset >"$work/xvfb.log" 2>&1 &
for display in :91 :92; do
    for i in $(seq 1 60); do DISPLAY=$display xdpyinfo >/dev/null 2>&1 && break; sleep .1; done
    DISPLAY=$display xdpyinfo >/dev/null
    DISPLAY=$display openbox >"$work/openbox-$display.log" 2>&1 &
    for i in $(seq 1 60); do
        DISPLAY=$display xprop -root _NET_SUPPORTING_WM_CHECK | grep -q 'window id' && break
        sleep .1
    done
    DISPLAY=$display xprop -root _NET_SUPPORTING_WM_CHECK | grep -q 'window id'
done
DISPLAY=:91 vncconfig -nowin >"$work/vncconfig.log" 2>&1 &
x11vnc -display :92 -localhost -rfbport 5998 -rfbauth "$work/vncpass" -forever -shared -xrandr >"$work/x11vnc.log" 2>&1 &
echo "$!" > "$work/x11vnc.pid"
dpkg-query -W tigervnc-standalone-server x11vnc xvfb
/tmp/rfb.test -test.v -test.count=1 -test.timeout=90s -test.run '^TestStockVNCSource$' || {
    tail -n 20 "$work/tiger.log" "$work/x11vnc.log" >&2
    exit 1
}
CONTAINER
