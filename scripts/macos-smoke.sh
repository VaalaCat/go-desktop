#!/bin/bash
# Opt-in, local macOS native validation. Captures ONLY a display you deliberately
# select, after you have prepared a non-sensitive test window. No network upload.
set -euo pipefail
if [[ "$(uname -s)" != Darwin ]]; then echo "Requires a logged-in macOS GUI session"; exit 1; fi
if [[ $# -lt 2 ]]; then echo "Usage: $0 physical DISPLAY_ID | $0 virtual WIDTH HEIGHT"; exit 2; fi
cd "$(dirname "$0")/.."
out="${GO_DESKTOP_SMOKE_OUT:-$(mktemp -d)}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
bin="${GO_DESKTOP_SMOKE_BIN:-$out/go-desktop}"
if [[ -z "${GO_DESKTOP_SMOKE_BIN:-}" ]]; then
 CGO_ENABLED=0 go build -buildvcs=false -o "$bin" ./cmd/go-desktop
fi
"$bin" displays >"$out/before.json"
echo "Available displays before test: $out/before.json"
mode="$1"; shift
args=(--view-only)
if [[ "${GO_DESKTOP_ALLOW_INPUT:-0}" == 1 ]]; then args=(); fi
case "$mode" in
  physical) args+=(--display "$1");;
  virtual) [[ $# -eq 2 ]] || { echo "Supply WIDTH HEIGHT"; exit 2; }
    command -v python3 >/dev/null || { echo "Virtual display validation requires python3"; exit 1; };;
  *) echo "Choose physical or virtual"; exit 2;;
esac
echo "Use only a non-sensitive test window; this test writes image files locally."
echo "Virtual mode can write a stable monitor ICC profile and must not change display mode during test."
read -r -p "Start selected local capture? Type yes: " confirm
[[ "$confirm" == yes ]] || exit 0
pid="" virtual_pid="" virtual_link=""
cleanup() {
  if [[ -n "$pid" ]]; then kill -TERM "$pid" 2>/dev/null || true; wait "$pid" || true; fi
  if [[ -n "$virtual_pid" ]]; then kill -TERM "$virtual_pid" 2>/dev/null || true; wait "$virtual_pid" || true; fi
  if [[ -n "$virtual_link" ]]; then rm -rf "$virtual_link"; fi
}
trap cleanup EXIT

if [[ "$mode" == virtual ]]; then
  # Keep the real virtual display open in native-stdio while serve captures it.
  virtual_link="$(mktemp -d)"
  mkfifo "$virtual_link/input"
  "$bin" native-stdio --virtual --view-only --width "$1" --height "$2" --virtual-name "go-desktop Virtual" \
    <"$virtual_link/input" >"$virtual_link/output" 2>"$out/virtual.log" &
  virtual_pid=$!
  exec 3>"$virtual_link/input"
  # RFB 3.8 client hello, None security selection, and shared ClientInit.
  printf 'RFB 003.008\n\001\001' >&3
  display_id=""
  for ((i=0;i<150;i++)); do
    kill -0 "$virtual_pid" 2>/dev/null || { cat "$out/virtual.log"; exit 1; }
    if grep -q 'native capture ready' "$out/virtual.log" && "$bin" displays >"$out/virtual-displays.json"; then
      display_id="$(python3 - "$out/before.json" "$out/virtual-displays.json" <<'PY3'
import json, sys
from pathlib import Path

def display_ids(filename):
    return {d["ID"] for d in json.loads(Path(filename).read_text())["displays"]}

added = display_ids(sys.argv[2]) - display_ids(sys.argv[1])
if len(added) == 1:
    print(added.pop())
PY3
)"
      [[ -z "$display_id" ]] || break
    fi
    sleep .1
  done
  [[ -n "$display_id" ]] || { echo "Could not identify the new virtual display"; exit 1; }
  args+=(--display "$display_id")
fi

"$bin" serve --protocol vnc --http= --vnc-listen 127.0.0.1:15939 "${args[@]}" >"$out/server.log" 2>&1 &
pid=$!
for ((i=0;i<150;i++)); do
 if grep -q 'VNC listening:' "$out/server.log"; then break; fi
 kill -0 "$pid" 2>/dev/null || { cat "$out/server.log"; exit 1; }
 sleep .1
done
grep -q 'VNC listening:' "$out/server.log" || { cat "$out/server.log"; exit 1; }
"$bin" displays >"$out/active.json"
echo "Active displays while serving: $out/active.json"
echo "Move a plain test window into the selected display."
read -r -p "When screen contains no sensitive data, press Enter to save PNG 1: "
"$bin" capture --addr 127.0.0.1:15939 --out "$out/frame-1.png"
echo "Change the test window's visible contents."
read -r -p "Press Enter to save PNG 2: "
"$bin" capture --addr 127.0.0.1:15939 --out "$out/frame-2.png"
if cmp -s "$out/frame-1.png" "$out/frame-2.png"; then echo "FAIL: test images unchanged"; exit 1; fi
kill -TERM "$pid"
wait "$pid"
pid=""
if [[ -n "$virtual_pid" ]]; then
  exec 3>&-
  wait "$virtual_pid"
  virtual_pid=""
fi
"$bin" displays >"$out/after.json"
echo "Saved real display screenshots and listings in $out"
echo "Verify before/active/after: the new virtual display appeared and disappeared."
if command -v python3 >/dev/null; then
 python3 - "$mode" "$out" <<'PY2'
import sys, json
from pathlib import Path
mode,out=sys.argv[1],Path(sys.argv[2])
def ids(name):
 return {x["ID"] for x in json.loads((out/name).read_text())["displays"]}
before,active,after=map(ids,["before.json","active.json","after.json"])
if mode=="virtual":
 new=active-before
 if len(new)!=1 or new & after: raise SystemExit(f"FAIL virtual lifecycle: new={new}, after={after}")
 print(f"PASS virtual display lifecycle: {new} appeared then disappeared")
else:
 print("PASS physical test produced two distinct captured PNGs; inspect chosen-display contents.")
PY2
fi
echo "Only share screenshots after inspecting them for private content."
