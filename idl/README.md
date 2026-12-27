# Optional metadata schemas

`schema/godesktop/v1/session.proto`: versioned session configuration, state,
frame metadata, independent cursor metadata, opt-in clipboard and input event types. These describe the foreign-host API
without adding an RPC layer. **No protobuf is required in the native RFB
client/server, browser or WASI reactor, or in the frame/transport hot path.**
RFB data is passed through bounded queues, pixel frames as BGRA8 memory, and cursor shape bytes as RGBA8 memory. Standard RFB Extended Clipboard and Session clipboard are explicit capabilities.

`pb/` is a separate optional Go module for consumers that want generated
protobuf types. Use `protoc -I idl/schema --go_out=idl/pb
--go_opt=module=github.com/VaalaCat/go-desktop/idl/pb
idl/schema/godesktop/v1/session.proto` (with `protoc-gen-go` on PATH).
Other consumers can generate native types from the same proto (e.g. Rust prost,
TypeScript protobuf-es). Browser's exact JS API has a ready `.d.ts` in
[`web/go-desktop.d.ts`](../web/go-desktop.d.ts); it does not require protobuf-es.

`schema/godesktop/v1/extensions.proto` independently provides generated
NativeVideoInfo, FileOffer/Chunk metadata, semantic geometry/action types and
virtual-output metadata. The descriptor set includes both schema files.
Regenerate with the same protoc command for extensions.proto and both files
for the descriptor. This is metadata only: compressed video and file bytes
remain raw bounded buffers, and neither core nor WASM links protobuf.

The public schema namespace is godesktop.v1; the generated Go package is godesktopv1.
Rebuild both Go files and the descriptor together with scripts/generate-proto.sh.
