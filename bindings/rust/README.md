# go-desktop WASI host for Rust

`go-desktop-wasi` wraps the Go WASI Preview 1 reactor in a typed Wasmtime
host. Use it for RFB clients and servers or for Native Session peers. It
accepts bytes from your transport and returns owned frames, encoded packets,
and negotiated metadata. It does not open a network connection, capture a
local desktop, inject input, access the OS clipboard, or render a window.

## Build the reactor and add the crate

Building from the repository root uses the workspace in `go.work` and
requires Go 1.27.4 or later. Build the reactor with:

```sh
CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared \
  -o go-desktop-wasi.wasm ./cmd/go-desktop-wasi
```

The crate is not published to crates.io. Add it as a path dependency and
adjust the path to your checkout. Use a Rust toolchain compatible with the
Wasmtime dependency in [Cargo.toml](Cargo.toml).

```toml
[dependencies]
go-desktop-wasi = { path = "../go-desktop/bindings/rust" }
```

## Open a peer and drive it

```rust
use go_desktop_wasi::{Features, Frame, Options, Reactor, Role};

let module = Reactor::compile(&std::fs::read("go-desktop-wasi.wasm")?)?;
let mut client = Reactor::open(&module, Role::Client, Options {
    allow_trusted_none: true, // the host has already authenticated the stream
    features: Features { cursor: true, ..Features::default() },
    ..Options::default()
})?;
let mut frame = Frame::default();
// Pump the transport, then consume any completed frame.
if client.read_frame(&mut frame)? {
    // frame.bgra owns the pixels; frame.info includes dimensions and stride.
}
```

Compile only a trusted reactor. Reuse one `Module` across independent peers;
each `Reactor` owns one guest instance and is called serially. The host
provides authentication and authorization. `allow_trusted_none` does not
perform either. This binding exposes RFB over explicitly trusted streams,
not VNC password configuration.

- In each I/O cycle, feed received bytes with `feed`, drain outgoing bytes
  with `drain`, and let the reactor progress with `step`. Preserve any suffix
  that `feed` did not accept and any drained bytes not yet written to the
  transport. `queue` reports reactor status and queue space; call `end_input`
  on transport EOF.
- `Reactor::open` selects RFB. `Reactor::open_native` selects exact Native
  Session; pass `NativeFeatures` to opt into input, cursor, and clipboard.
  Hosts can publish frames with `publish_frame` and consume server input with
  `next_input` (RFB) or `next_native_input` (Native Session). The embedding
  host decides what to do with those events.
- For Native Session controls, `send_physical_key` sends a USB HID usage,
  `type_text` sends UTF-8 text, and `send_clipboard_content` sends explicit
  text and/or PNG. Use `native_clipboard` to read negotiated peer updates.

## Native Session video and optional features

- For H.264-only video, use `open_native_video` and `next_native_video`. For
  a mix of exact BGRA and H.264, use `open_native_hybrid` or
  `open_native_region` with `next_native_visual`. Use the `*_with_codecs`
  constructors with `next_native_video_v2` or `next_native_visual_v2` to
  offer codecs explicitly. Decode complete packets in order, respect reset
  flags, and composite region video over the exact background without
  overwriting the exact reference.
- Use `open_native_extended` to request file clipboard, scoped semantic
  operations, or virtual output management. After negotiation, check
  `native_extension_features`, then use `begin_native_extension` and
  `next_native_extension`. Only one request/result can be outstanding; the
  host owns file I/O and must authorize destinations independently of any
  received filenames. Virtual output operations require a supporting peer;
  the Rust wrapper does not expose general monitor-mode or resize methods.
- `open_native_lanes` can add a reliable picture stream and a best-effort JPEG
  preview lane. Zero extra capacity disables a lane. Preview requires
  `allow_jpeg` and a capacity of 256 bytes to 256 KiB. The host pairs the
  lanes and uses the `*_native_lane` methods for I/O; preview messages are
  atomic and declined messages must be dropped. Read them with
  `next_native_preview` and render them separately from the reliable picture.
  See [Separate control and picture streams](../../docs/guides/session-lanes.md).

The binding copies pixels or encoded packets out of guest memory. It does
not expose native surfaces, zero-copy textures, or a video decoder. Use the
matching reactor build for optional exports; see the [WASI ABI](../../examples/wasi/abi.h)
and [Native Session reference](../../docs/reference/session.md).
