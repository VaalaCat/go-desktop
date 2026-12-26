#!/usr/bin/env bash
# Build a local proxy from the candidate tree; test an unrelated consumer.
# No GitHub credentials, tags, uploads, or public network publication.
set -euo pipefail
cd "$(dirname "$0")/.."; root="$PWD"; version="$(tr -d '\r\n' < VERSION)"
tmp="$(mktemp -d)"
cleanup(){ chmod -R u+w "$tmp" 2>/dev/null || true; rm -rf "$tmp"; }
trap cleanup EXIT
mkdir -p "$tmp/helper" "$tmp/proxy" "$tmp/consumer"
export GOWORK=off CGO_ENABLED=0
basecache="$(go env GOMODCACHE)"
# Resolve the actual installed toolchain before switching to a clean module cache.
export PATH="$(go env GOROOT)/bin:$PATH" GOTOOLCHAIN=local
export GOFLAGS="${GOFLAGS:-} -modcacherw"
(
 cd "$tmp/helper"
 go mod init example.com/go-desktop-release-tool
 go get golang.org/x/mod@v0.43.0
 go run "$root/scripts/release-proxy.go" "$root" "$tmp/proxy" "$version"
)
(
 cd "$tmp/consumer"
 go mod init example.com/unrelated-desktop-consumer
 cat > consumer_test.go <<'GO'
package consumer
import (
 "context"
 "image"
 "testing"

 "github.com/VaalaCat/go-desktop"
 _ "github.com/VaalaCat/go-desktop/accessibility"
 _ "github.com/VaalaCat/go-desktop/accessibility/sessionbridge"
 _ "github.com/VaalaCat/go-desktop/backend/wayland/portal"
 _ "github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
 _ "github.com/VaalaCat/go-desktop/codec/video/hwcodec"
 _ "github.com/VaalaCat/go-desktop/idl/pb/v1"
 _ "github.com/VaalaCat/go-desktop/media/mpegts"
 _ "github.com/VaalaCat/go-desktop/protocol/onvif"
 _ "github.com/VaalaCat/go-desktop/protocol/rdp/client"
 _ "github.com/VaalaCat/go-desktop/protocol/rdp/server"
 _ "github.com/VaalaCat/go-desktop/protocol/rtsp"
 _ "github.com/VaalaCat/go-desktop/protocol/scrcpy"
)
func TestFacadeCompiles(t *testing.T) {
 var capture func(context.Context,...godesktop.Option)(*image.NRGBA,error)=godesktop.Screenshot
 if capture==nil {t.Fatal("missing SDK API")}
}
GO
 export GOMODCACHE="$tmp/consumer-modcache"
 # Staged first-party modules take precedence. The prior cache may serve third-party downloads only; no extracted module tree is reused.
 export GOPROXY="file://$tmp/proxy,file://$basecache/cache/download,https://proxy.golang.org" GONOSUMDB="github.com/VaalaCat/go-desktop*"
 # Isolated GOWORK=off: all first-party module versions come from the staged proxy.
 paths=(github.com/VaalaCat/go-desktop github.com/VaalaCat/go-desktop/accessibility github.com/VaalaCat/go-desktop/accessibility/sessionbridge github.com/VaalaCat/go-desktop/codec/h264/hwcodec github.com/VaalaCat/go-desktop/codec/video/hwcodec github.com/VaalaCat/go-desktop/idl/pb github.com/VaalaCat/go-desktop/media/mpegts github.com/VaalaCat/go-desktop/protocol/onvif github.com/VaalaCat/go-desktop/protocol/rdp github.com/VaalaCat/go-desktop/protocol/rtsp github.com/VaalaCat/go-desktop/protocol/scrcpy)
 args=(); for m in "${paths[@]}"; do args+=("$m@$version"); done
 go get "${args[@]}"
 go mod tidy
 if grep -q '^replace' go.mod; then echo 'unexpected consumer replacement'; exit 1; fi
 go test ./...
 go list -m all | grep '^github.com/VaalaCat/go-desktop'
 # The command module must install from the isolated proxy without any replace.
 GOBIN="$tmp/bin" go install "github.com/VaalaCat/go-desktop/cmd/go-desktop@$version"
 "$tmp/bin/go-desktop" --help
 echo 'Unpublished release rehearsal passed; no public tags were created.'
)
