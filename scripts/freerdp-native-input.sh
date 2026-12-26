#!/usr/bin/env bash
# Actual RDP input on two isolated Xvfb displays. Never touches a user display.
# Test-only dependencies: Xvfb/Xauth/X11 tools, GTK3 PyGObject, Pillow, FreeRDP3, libX11 and libXtst.
set -euo pipefail; umask 077
bin="${GO_DESKTOP_BIN:?path to unified CLI}"
client="${GO_DESKTOP_FREERDP_BIN:-xfreerdp3}"
xvfb="${GO_DESKTOP_XVFB_BIN:-Xvfb}"
n="${GO_DESKTOP_RDP_NATIVE_TEST_NUMBER:-133}"
out="${GO_DESKTOP_RDP_NATIVE_OUT:-$(mktemp -d)}";mkdir -p "$out";out="$(cd "$out"&&pwd)"
tmp="$(mktemp -d)"; pids=()
mkdir -p "$tmp/home" "$tmp/config" "$tmp/data" "$tmp/cache"
export HOME="$tmp/home" XDG_CONFIG_HOME="$tmp/config" XDG_DATA_HOME="$tmp/data" XDG_CACHE_HOME="$tmp/cache"
cleanup(){ local p;for p in "${pids[@]}";do kill "$p" 2>/dev/null||true;done;for p in "${pids[@]}";do wait "$p" 2>/dev/null||true;done;rm -rf "$tmp"; }
trap cleanup EXIT
start_x(){
 local number="$1" geom="$2" label="$3" cookie d=":$1" a="$tmp/$3.auth" c="$tmp/$3.clientauth" p
 local listen=(-nolisten tcp)
 if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then d="127.0.0.1:$number";listen=(-nolisten unix -nolisten local -listen tcp);fi
 touch "$a" "$c";cookie="$(openssl rand -hex 16)";xauth -f "$a" add "$d" MIT-MAGIC-COOKIE-1 "$cookie"
 if [[ "${GO_DESKTOP_X11_TCP_FIXTURE:-0}" == 1 ]];then xauth -f "$a" nlist|sed 's/^..../ffff/'|xauth -f "$c" nmerge -;else cp "$a" "$c";fi
 XAUTHORITY="$a" "$xvfb" ":$number" -screen 0 "$geom" "${listen[@]}" -noreset -auth "$a" >"$tmp/$label.x.log" 2>&1 &p=$!;pids+=("$p")
 for i in $(seq 1 50);do
   kill -0 "$p"||{ cat "$tmp/$label.x.log";exit 1;}
   if DISPLAY="$d" XAUTHORITY="$c" xdpyinfo >"$tmp/$label.info" 2>/dev/null;then
     grep -q "dimensions:.*${geom%x24}" "$tmp/$label.info"||exit 1
     printf '%s' "$d" >"$tmp/$label.display";return
   fi
   sleep .1
 done
 echo "X server failed: $label";exit 1
}
start_x "$n" 640x360x24 remote
start_x "$((n+1))" 800x600x24 viewer
remote="$(cat "$tmp/remote.display")"; viewer="$(cat "$tmp/viewer.display")"
cat >"$tmp/entry.py" <<'PY'
import sys, gi
gi.require_version("Gtk","3.0")
from gi.repository import Gtk
w=Gtk.Window(title="go-desktop RDP input target"); w.set_default_size(640,360); w.move(0,0)
box=Gtk.Box(orientation=Gtk.Orientation.VERTICAL,spacing=16);box.set_border_width(32)
box.pack_start(Gtk.Label(label="Native RDP input fixture"),False,False,0)
e=Gtk.Entry();box.pack_start(e,False,False,0);w.add(box)
e.connect("changed",lambda x: open(sys.argv[1],"w",encoding="utf-8").write(x.get_text()))
w.connect("destroy", Gtk.main_quit);w.show_all();e.grab_focus();Gtk.main()
PY
cat >"$tmp/focus.py" <<'PY'
import ctypes as c, sys, time
x=c.CDLL("libX11.so.6"); xt=c.CDLL("libXtst.so.6")
D=c.c_void_p;W=c.c_ulong
x.XOpenDisplay.restype=D;x.XOpenDisplay.argtypes=[c.c_char_p]
x.XDefaultRootWindow.restype=W;x.XDefaultRootWindow.argtypes=[D]
x.XQueryTree.argtypes=[D,W,c.POINTER(W),c.POINTER(W),c.POINTER(c.POINTER(W)),c.POINTER(c.c_uint)]
x.XFetchName.argtypes=[D,W,c.POINTER(c.c_char_p)];x.XFree.argtypes=[D]
x.XSetInputFocus.argtypes=[D,W,c.c_int,W];x.XFlush.argtypes=[D]
x.XKeysymToKeycode.argtypes=[D,W];x.XKeysymToKeycode.restype=c.c_ubyte
xt.XTestFakeKeyEvent.argtypes=[D,c.c_uint,c.c_int,W];x.XCloseDisplay.argtypes=[D]
d=x.XOpenDisplay(None)
if not d: raise SystemExit("owned X display unavailable")
def find(win):
 name=c.c_char_p()
 if x.XFetchName(d,win,c.byref(name)) and name.value:
  s=name.value.decode(errors="replace");x.XFree(c.cast(name,D))
  if sys.argv[1].lower() in s.lower(): return win
 root,parent=W(),W(); children=c.POINTER(W)(); count=c.c_uint()
 if x.XQueryTree(d,win,c.byref(root),c.byref(parent),c.byref(children),c.byref(count)):
  ids=list(children[:count.value]) if count.value else []
  if children: x.XFree(c.cast(children,D))
  for child in ids:
   w=find(child)
   if w: return w
 return None
win=None
for _ in range(25):
 win=find(x.XDefaultRootWindow(d))
 if win:break
 time.sleep(.2)
if not win:raise SystemExit("owned test window not found")
x.XSetInputFocus(d,win,2,0);x.XFlush(d);time.sleep(.2)
if len(sys.argv)>2:
 a=x.XKeysymToKeycode(d,ord('a')); shift=x.XKeysymToKeycode(d,0xffe1); one=x.XKeysymToKeycode(d,ord('1'))
 for code,down in [(a,1),(a,0),(shift,1),(a,1),(a,0),(one,1),(one,0),(shift,0)]:
  if not xt.XTestFakeKeyEvent(d,code,down,0):raise SystemExit("XTEST injection failed")
  x.XFlush(d);time.sleep(.02)
x.XCloseDisplay(d)
PY
DISPLAY="$remote" XAUTHORITY="$tmp/remote.clientauth" /usr/bin/python3 "$tmp/entry.py" "$tmp/received.txt" >"$tmp/gtk.log" 2>&1 & pids+=("$!")
DISPLAY="$remote" XAUTHORITY="$tmp/remote.clientauth" python3 "$tmp/focus.py" "go-desktop RDP input target"
secret="$(openssl rand -hex 12)"
security="${GO_DESKTOP_RDP_SECURITY:-tls}"
[[ "$security" == tls || "$security" == nla ]] || exit 1
DISPLAY="$remote" XAUTHORITY="$tmp/remote.clientauth" "$bin" serve --protocol rdp --rdp-security "$security" --rdp-listen 127.0.0.1:0 --http= --backend x11 --username demo --password "$secret" >"$tmp/server.log" 2>&1 &sp=$!;pids+=("$sp")
for i in $(seq 1 50);do grep -q '^RDP certificate:' "$tmp/server.log"&&break;kill -0 "$sp"||{ cat "$tmp/server.log";exit 1; };sleep .1;done
addr="$(sed -n 's|^RDP listening: rdp://||p' "$tmp/server.log"|head -1)"
pin="$(sed -n 's/^RDP certificate: SHA256://p' "$tmp/server.log"|head -1)"
[[ "$addr" =~ ^127\.0\.0\.1:[0-9]+$ ]]&&[[ "$pin" =~ ^[0-9a-fA-F]{64}$ ]]||{ cat "$tmp/server.log";exit 1;}
DISPLAY="$viewer" XAUTHORITY="$tmp/viewer.clientauth" "$client" "/v:$addr" /u:demo "/p:$secret" "/cert:fingerprint:sha256:$pin" "/sec:$security" /size:640x360 /log-level:WARN -decorations >"$tmp/client.log" 2>&1 &vp=$!;pids+=("$vp")
unset secret
sleep 2
kill -0 "$vp"||{ cat "$tmp/client.log";exit 1;}
DISPLAY="$viewer" XAUTHORITY="$tmp/viewer.clientauth" python3 "$tmp/focus.py" "FreeRDP" send
ok=0
for i in $(seq 1 30);do
 if [[ -f "$tmp/received.txt" && "$(cat "$tmp/received.txt")" == "aA!" ]];then ok=1;break;fi; sleep .1
done
((ok))||{ echo "Input echo not verified";cat "$tmp/received.txt" 2>/dev/null||true;cat "$tmp/client.log";exit 1;}
DISPLAY="$viewer" XAUTHORITY="$tmp/viewer.clientauth" import -window root "$out/input-echo.png"
printf 'PASS Stock FreeRDP keyboard → RDP SDK server → native X11 XTEST → GTK Entry exact aA!\n' |tee "$out/input-echo.txt"
