#!/usr/bin/env bash
# Build self-contained go-desktop release binaries, including the Web viewer.
set -euo pipefail
cd "$(dirname "$0")/.."

all=false
keep_assets=false
for arg in "$@"; do
  case "$arg" in
    --all) all=true ;;
    --keep-assets) keep_assets=true ;;
    -h|--help) printf 'Usage: %s [--all] [--keep-assets]\n' "$0"; exit 0 ;;
    *) printf 'Unknown option: %s\n' "$arg" >&2; exit 2 ;;
  esac
done

# 1. Build and stage the six embedded Web assets once per invocation.
assets=cmd/go-desktop/cli/webassets
out=dist/release
mkdir -p "$out" "$assets"
if ! "$keep_assets"; then
  trap 'rm -rf -- "$assets"' EXIT
fi
export CGO_ENABLED=0
GOOS=js GOARCH=wasm go build -trimpath -ldflags='-s -w' -o "$assets/go-desktop-browser.wasm" ./cmd/go-desktop-browser
gzip -9 -f "$assets/go-desktop-browser.wasm"
cp examples/browser/{index.html,viewer.js,desktop-viewer.js,viewer.css} "$assets/"
goroot=$(go env GOROOT)
wasm_exec="$goroot/lib/wasm/wasm_exec.js"
[[ -f "$wasm_exec" ]] || wasm_exec="$goroot/misc/wasm/wasm_exec.js"
cp "$wasm_exec" "$assets/"

# 2. Build one host binary or the release matrix.
build() {
  local os=$1 arch=$2 name=$3
  [[ "$os" != windows ]] || name+=.exe
  GOOS="$os" GOARCH="$arch" go build -tags embedweb -trimpath -ldflags='-s -w' -o "$out/$name" ./cmd/go-desktop
  printf 'Built %s\n' "$out/$name" >&2
  artifacts+=("$name")
}
artifacts=()
if "$all"; then
  for os in linux darwin windows; do
    for arch in amd64 arm64; do
      build "$os" "$arch" "go-desktop-$os-$arch"
    done
  done
  (
    cd "$out"
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum "${artifacts[@]}"
    else
      shasum -a 256 "${artifacts[@]}"
    fi
  ) > "$out/SHA256SUMS.txt"
else
  build "$(go env GOHOSTOS)" "$(go env GOHOSTARCH)" go-desktop
fi
