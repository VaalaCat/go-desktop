#!/usr/bin/env bash
# Exercise every module in the coordinated checkout; fail instead of silently skipping.
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=0
if [[ "${1:-}" == --core ]]; then
  shift
  GOWORK=off go test ./... "$@"
  exit
fi
modules="$(go list -m -f '{{if .Main}}{{.Dir}}{{end}}')"
while IFS= read -r module; do
  [[ -n "$module" ]] || continue
  printf '\n==> %s\n' "$module"
  (cd "$module" && go test ./... "$@")
done <<<"$modules"
