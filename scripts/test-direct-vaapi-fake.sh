#!/usr/bin/env bash
# Test-only fixture; no installation. Set LIBVA_HEADERS to directory containing
# va/va.h and generated va/va_version.h matching the system libva API.
set -euo pipefail
cd "$(dirname "$0")/../codec/h264/hwcodec"
: "${LIBVA_HEADERS:?provide headers matching host libva}"
root="$PWD"
upstream="$(go list -m -f '{{.Dir}}' github.com/shibukawa/hwmediacodec)/internal/vaapi/testdata/fakedriver"
tmp="$(mktemp -d)";trap 'rm -rf "$tmp"' EXIT
python3 - "$upstream/fake_drv_video.c" "$tmp/fake_native.c" <<'PY'
import pathlib,sys
s=pathlib.Path(sys.argv[1]).read_text()
needle="static void paint(struct surface *s, int poc)\n{"
assert s.count(needle)==1
s=s.replace(needle,needle+"\n    /* go-desktop test: decoder wrote an encoder-readable native surface. */\n    s->uploaded = 1;")
pathlib.Path(sys.argv[2]).write_text(s)
PY
gcc -O1 -Wall -Wno-unused-parameter -shared -fPIC -I "$LIBVA_HEADERS" -o "$tmp/fake_drv_video.so" "$tmp/fake_native.c"
gcc -O1 -Wall -shared -fPIC -o "$tmp/libfakedrm.so" "$upstream/fake_drm.c"
cd internal/vaengine/vaapi
CGO_ENABLED=0 go test -c -o "$tmp/native.test" .
GO_DESKTOP_OWNED_FAKE_VA=1 LIBVA_DRIVERS_PATH="$tmp" LIBVA_DRIVER_NAME=fake LD_PRELOAD="$tmp/libfakedrm.so" FAKE_VA_LOG="$tmp/driver.log" FAKE_VA_PACKED=5 "$tmp/native.test" -test.run '^TestDirectBridgeFakeDriver$' -test.v
cat "$tmp/driver.log"
