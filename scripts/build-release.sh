#!/usr/bin/env bash
# Build self-contained go-desktop release binaries, including the Web viewer.
set -euo pipefail
cd "$(dirname "$0")/.."

all=false
for arg in "$@"; do
  case "$arg" in
    --all) all=true ;;
    -h|--help) printf 'Usage: %s [--all]\n' "$0"; exit 0 ;;
    *) printf 'Unknown option: %s\n' "$arg" >&2; exit 2 ;;
  esac
done

# 1. Stage a fresh set of embedded Web assets once per invocation.
WEB_ASSETS_DIR=cmd/go-desktop/cli/webassets
out=dist/release
mkdir -p -- "$out"
mkdir -- "$WEB_ASSETS_DIR"
trap 'rm -rf -- "$WEB_ASSETS_DIR"' EXIT
export CGO_ENABLED=0
bash scripts/build-web.sh --embed "$WEB_ASSETS_DIR"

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
else
  build "$(go env GOHOSTOS)" "$(go env GOHOSTARCH)" go-desktop
fi

(
  cd "$out"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${artifacts[@]}"
  else
    shasum -a 256 "${artifacts[@]}"
  fi
) > "$out/SHA256SUMS.txt"
