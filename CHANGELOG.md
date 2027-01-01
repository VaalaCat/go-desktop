# Changelog

## [Unreleased]

## [v0.3.0] - 2027-01-01

- Improved remote desktop responsiveness on slow links with optional previews, visual pause and resume, and video-to-raster transitions for compatible clients.
- Added precise scrolling, browser clipboard writes and presentation feedback, and improved local X11 capture fallback.
- Improved Android H.264 decoding latency and added protocol diagnostics that identify failed checks without logging payloads.

## [v0.2.2] - 2026-12-27

- Added Native Session color depth presets (32, 16, 8, and 4 bits), configurable before the first frame and exposed by the browser SDK.

## [v0.2.1] - 2026-12-27

- Fixed Native Session `watchCursor` exiting permanently when a viewport cursor is transiently unavailable before the first frame establishes geometry.
- Fixed fixed-size viewport (`AttachViewport`) cursor readiness wakeups on the first frame, and prevented X11 `cursorTracker.snapshot` from returning an already-closed channel on permanent failure.

## [v0.2.0] - 2026-12-27

- Switched `go-desktop serve` Web to Native Session (`/session` and `/session/preview`) by default with `/api/auth` same-origin cookie sign-in, 8 KiB preview datagrams, capability-gated display management, and real RFB decoding encoding reporting.
- Moved the browser SDK from `examples/browser/` to `web/` with a single `scripts/build-web.sh` build entry outputting JS, TypeScript declarations, reference page, and WASM (plus `--embed` mode for the 9-asset single binary).
- Added event-driven `host.Session.OnChange` and WASM `onChange(handle, fn)` / `__goDesktopReady()`, eliminating idle polling while preserving main-thread fallback.
- Unified Go, WASM, HTTP `/api/auth`, and browser SDK errors as structured `{ code, message }` (`DesktopError`, including `cursor-unavailable`, `auth-failed`, `digitizer-stale`, and `video-decode-timeout`).
- Added the three-layer browser SDK (`DesktopTransport`, OffscreenCanvas `desktop-worker.js` with Worker/WASM reuse and `.wasm.gz` support, independent `web/input.js`, and customizable `<go-desktop-viewer>` Web Component covering all 54 client WASM exports).
- Deduplicated high-level browser APIs to `typeText()`, `getStats()`, and `sendPointer()`, added configurable `videoDecodeTimeoutMs`, and coalesced backpressure mouse, multi-touch, and pen moves.

## [v0.1.0] - 2026-12-26

- Initial public release of `go-desktop`: pure-Go (`CGO_ENABLED=0`) native desktop capture, input, cursor, clipboard, and display management across macOS, Windows, Linux X11, and Linux Wayland (Direct and Portal).
- Shared multi-viewer capture engine with RFB/VNC, Native Session, optional RDP (including Classic RemoteApp), optional hardware video codecs, optional accessibility bridge, and WASI / Rust host bindings.
- Self-contained Cobra CLI (`go-desktop serve`) with concurrent Web, VNC, and RDP serving and an interactive synthetic desktop.

The Native Session protocol and foreign-host ABI start at version 1. See the
[capability matrix](docs/capabilities.md) for platform and integration support.
