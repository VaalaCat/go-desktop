#!/usr/bin/env bash
# Reproducible metadata-only bindings; do not change the v1 protobuf wire namespace.
set -euo pipefail
cd "$(dirname "$0")/.."
command -v protoc >/dev/null || { echo "Install protoc 3.21.12"; exit 1; }
command -v protoc-gen-go >/dev/null || { echo "Install protoc-gen-go v1.36.11"; exit 1; }
protoc -I idl/schema --go_out=idl/pb \
  --go_opt=module=github.com/VaalaCat/go-desktop/idl/pb \
  --descriptor_set_out=idl/schema/godesktop-v1.descriptor.pb \
  --include_imports --include_source_info \
  idl/schema/godesktop/v1/session.proto idl/schema/godesktop/v1/extensions.proto
