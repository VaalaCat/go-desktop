#!/usr/bin/env bash
# Isolated integration test. This compiles a test-only upstream simulated
# VA driver and then runs pure-Go test binaries against system libva.
# It neither installs drivers nor accesses physical DRM/Android hardware.
set -euo pipefail
cd "$(dirname "$0")"
: "${LIBVA_HEADERS:?provide directory with va/va.h and generated va/va_version.h matching host libva}"
upstream="$(go list -m -f '{{.Dir}}' github.com/shibukawa/hwmediacodec)/internal/vaapi/testdata/fakedriver"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
gcc -O1 -Wall -Wno-unused-parameter -shared -fPIC -I "$LIBVA_HEADERS" -o "$tmp/fake_drv_video.so" "$upstream/fake_drv_video.c"
gcc -O1 -Wall -shared -fPIC -o "$tmp/libfakedrm.so" "$upstream/fake_drm.c"
CGO_ENABLED=0 go test -c -o "$tmp/wire.test" .
GO_DESKTOP_OWNED_FAKE_VA=1 HWMEDIACODEC_VAAPI_DEVICE=/dev/null LIBVA_DRIVERS_PATH="$tmp" LIBVA_DRIVER_NAME=fake LD_PRELOAD="$tmp/libfakedrm.so" FAKE_VA_LOG="$tmp/wire-driver.log" FAKE_VA_PACKED=5 "$tmp/wire.test" -test.v
cd ../../codec/h264/hwcodec/internal/vaengine/vaapi
CGO_ENABLED=0 go test -c -o "$tmp/av1.test" .
GO_DESKTOP_OWNED_FAKE_VA=1 HWMEDIACODEC_VAAPI_DEVICE=/dev/null LIBVA_DRIVERS_PATH="$tmp" LIBVA_DRIVER_NAME=fake LD_PRELOAD="$tmp/libfakedrm.so" FAKE_VA_LOG="$tmp/av1-driver.log" FAKE_VA_PACKED=5 "$tmp/av1.test" -test.run '^TestAV1(Preflight|MultiOutput)' -test.v
