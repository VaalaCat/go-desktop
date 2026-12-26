#!/usr/bin/env bash
# Isolated actual X11 + terminal + RFB client/server acceptance. The screen
# contains only generated fixture pixels. No existing user's display is used.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
root="$PWD"
number="${GO_DESKTOP_X11_TEST_NUMBER:-97}"
out="${GO_DESKTOP_AUTO_SMOKE_OUT:-$(mktemp -d)}"
mkdir -p "$out";out="$(cd "$out" && pwd)"
mkdir -p "$out/bin"
if [[ -n "${GO_DESKTOP_CHECK_BIN:-}" ]]; then cp "$GO_DESKTOP_CHECK_BIN" "$out/bin/go-desktop-check";else CGO_ENABLED=0 go build -o "$out/bin/go-desktop-check" ./cmd/go-desktop-check;fi
if [[ -n "${GO_DESKTOP_GPU_CHECK_BIN:-}" ]];then cp "$GO_DESKTOP_GPU_CHECK_BIN" "$out/bin/go-desktop-gpu-check";fi
serverauth="$out/serverauth";clientauth="$out/clientauth";touch "$serverauth" "$clientauth"
target=":$number";listen=(-nolisten tcp)
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then target="127.0.0.1:$number";listen=(-nolisten unix -nolisten local -listen tcp);fi
xauth -f "$serverauth" add "$target" MIT-MAGIC-COOKIE-1 "$(openssl rand -hex 16)"
if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then xauth -f "$serverauth" nlist|sed 's/^..../ffff/'|xauth -f "$clientauth" nmerge -;else cp "$serverauth" "$clientauth";fi
xp="";tp=""
cleanup(){ if [[ -n "$tp" ]];then kill "$tp" 2>/dev/null||true;fi;if [[ -n "$xp" ]];then kill "$xp" 2>/dev/null||true;fi;rm -f "$serverauth" "$clientauth"; }
trap cleanup EXIT
"${GO_DESKTOP_XVFB_BIN:-Xvfb}" ":$number" -screen 0 1280x720x24 "${listen[@]}" -noreset -auth "$serverauth" >"$out/xvfb.log" 2>&1 & xp=$!
export DISPLAY="$target" XAUTHORITY="$clientauth" XDG_SESSION_TYPE=x11
unset WAYLAND_DISPLAY
for i in $(seq 1 50);do if xset q >/dev/null 2>&1;then break;fi;kill -0 "$xp";sleep .2;done
xset q >/dev/null
cat >"$out/run.sh" <<'SH'
#!/bin/bash
cd "$(dirname "$0")"
printf '1\n'|./bin/go-desktop-check --auto --save-screen
printf '%s\n' "$?" > status
SH
chmod 700 "$out/run.sh"
xfce4-terminal --disable-server --geometry=85x28+100+80 --hold --execute "$out/run.sh" >"$out/terminal.log" 2>&1 & tp=$!
for i in $(seq 1 200);do if [[ -f "$out/status" ]];then break;fi;sleep .5;done
[[ $(cat "$out/status") == 0 ]]
python3 - "$out" <<'PY'
import pathlib,json,sys,zipfile
root=pathlib.Path(sys.argv[1]);reports=list(root.glob('go-desktop-report-*/report.json'));assert len(reports)==1
p=reports[0];r=json.loads(p.read_text());a=r['automatic'];assert a['Capture']=='PASS' and r['changed'] and a['TransitionPixels']>=256 and a['ResumePixels']>=256 and a['ResumeAfterIdle']
assert len(r['captures'])==3 and all((p.parent/c['file']).is_file() for c in r['captures'])
with zipfile.ZipFile(str(p.parent)+'.zip') as z: assert 'report.json' in z.namelist() and all(n.endswith('/report.json') or n=='report.json' for n in z.namelist())
print('PASS actual terminal -> native X11 -> RFB -> exact color transition:', a['TransitionPixels'],a['ResumePixels'],'pixels A→B and B→C;  archive contains JSON only')
print(p.parent)
PY
