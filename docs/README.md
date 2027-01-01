# Documentation

## Make your first capture or connection

- [Get started with the Go SDK](guides/getting-started.md): capture a screenshot,
  keep a session open, or enable input.
- [Runnable screenshot example](../examples/screenshot/): save a PNG using the
  root Go package.
- [CLI quickstart](guides/quickstart.md): try the synthetic browser demo, then
  share a real desktop, connect a VNC or RDP viewer, or capture over stdio.
- [Platform and feature support](capabilities.md): check backend requirements,
  available controls, and integration options.

## Run or embed a desktop service

- [CLI command reference](../cmd/go-desktop/README.md) and
  [CLI configuration](guides/cli-configuration.md): commands, flags,
  environment variables, and JSON files.
- [VNC](guides/vnc.md) and the [RDP module](../protocol/rdp/README.md): set up
  compatible viewers, listeners, and authentication.
- [Embed the SDK](guides/embedding.md) and
  [reuse a persistent capture](guides/persistent-embedding.md): share capture
  and grant control to the intended client.
- [Target sessions](guides/target-sessions.md): publish a selected display,
  window, or application where supported.
- [Precise scrolling](guides/precise-scroll.md): native pixel/wheel units and browser input.
- [Digitizer input](guides/digitizer.md) and
  [RDP touch and pen](guides/rdp-digitizer.md): negotiate and send touch or pen input.
- [Adaptive pacing](guides/adaptive-pacing.md) and
  [Session lanes](guides/session-lanes.md): tune delivery and carry picture
  traffic on separate application-owned streams.

## Choose a protocol or integrate from another host

- [Protocols and hosts](guides/protocols.md): choose Native Session, RFB/VNC,
  RDP, or a foreign-host interface.
- [Browser viewer](../web/README.md): embed the JavaScript/WASM client.
- [WASI ABI](../examples/wasi/abi.h) and [Rust host](../bindings/rust/README.md):
  drive the reactor from a non-browser application.
- [scrcpy decode example](../examples/scrcpy-decode/README.md): work with Android video.
- [Protocol Buffers metadata](../idl/README.md): use the optional generated types.

## Look up platform and wire details

- [Native Session wire reference](reference/session.md)
- [Keyboard and text input](reference/INPUT.md), including [X11](reference/INPUT.md#x11)
- [Native cursor](reference/NATIVE-CURSOR.md) and [clipboard](reference/CLIPBOARD.md)
- [Display modes](reference/DISPLAY-MODES.md), including
  [mode changes without disconnecting](reference/DISPLAY-MODES.md#mode-changes-without-disconnecting)
- [RFB desktop size](reference/RFB-DESKTOP-SIZE.md) and [Wayland backends](reference/WAYLAND.md)

## Develop, benchmark, or contribute

- [Architecture and package map](architecture/README.md)
- [Development workflow](development/README.md) and
  [release checklist](development/release-checklist.md)
- [Predictive encoding](development/predictive-codec.md) and [benchmarks](../benchmarks/README.md)
- [Contributing](../CONTRIBUTING.md) · [Code of conduct](../CODE_OF_CONDUCT.md) ·
  [Security and vulnerability reporting](../SECURITY.md)

[English project README](../README.md) · [简体中文](../README.zh-CN.md)
