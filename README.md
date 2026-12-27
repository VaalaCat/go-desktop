<div align="center">
  <img src="assets/brand/logo.png" width="210" alt="go-desktop Gopher mascot">
  <h1>go-desktop</h1>
  <p>
    <a href="LICENSE"><img alt="MIT License" src="https://img.shields.io/badge/license-MIT-blue"></a>
    <img alt="CGO_ENABLED=0" src="https://img.shields.io/badge/CGO__ENABLED-0-00ADD8">
    <img alt="Go 1.27.1 or later" src="https://img.shields.io/badge/Go-1.27.1%2B-00ADD8">
  </p>
  <p><strong>Pure-Go, high-performance, embeddable remote desktop &amp; computer-use engine.</strong></p>
  <p>Capture and control native screens—or individual windows on supported backends—with <code>CGO_ENABLED=0</code>. Drive local Go apps, VNC, RDP, Native Session, browser WASM, and WASI/Rust hosts from one shared capture engine.</p>
  <p><a href="README.zh-CN.md">简体中文</a></p>
</div>

```text
Native Desktop / Window (CGO_ENABLED=0)        Optional Acceleration & Semantics
macOS ScreenCaptureKit · Windows DXGI/GDI      GPU Surfaces (IOSurface / DMA-BUF)
Linux X11 · Wayland (Direct & Portal)          HW Codecs (VideoToolbox / MF / VA-API)
                                               Accessibility (AX / AT-SPI / UIA)
                       │
                       ▼
     Shared Capture & Control Engine (godesktop)
     Capture once · per-viewer scaling · opt-in control · window routing
                       │
      ┌────────────────┼────────────────┬────────────────────┐
      ▼                ▼                ▼                    ▼
   Go SDK          VNC / RFB &     Native Session      Cross-Language
 Local app &      Optional RDP     Hybrid video +      Browser JS/WASM
 automation     (incl. RemoteApp)  exact recovery +    WASI / Rust host
                                    JPEG preview
```

## Why go-desktop

- **Pure Go (`CGO_ENABLED=0`), native backends:** Build for macOS (ScreenCaptureKit), Windows (DXGI / GDI), Linux X11, and Linux Wayland (automatic Direct / Portal selection) with a standard Go toolchain—no C compiler, Objective-C toolchain, or platform build tags.
- **High-performance capture & weak-network adaptation:** Capture once and fan out to multiple viewers with independent output scaling (`AttachViewport` / `AttachScaledViewport`) without changing the physical monitor resolution. Native Session can negotiate separate control and picture lanes, pair lossy video or independent JPEG previews during motion with lossless exact-pixel recovery at rest, adapt in-flight frame credits, and add optional hardware codecs (VideoToolbox, Media Foundation, VA-API) and native GPU surfaces.
- **Easy to use, easy to embed:** Start with a capture-only-by-default Go API (`godesktop.Open`), then attach the exact same live session directly to your own WebSocket, SSH, stdio, or `io.ReadWriteCloser` stream. No hardcoded listener—your application owns authentication, authorization, and routing.
- **One engine, multiple protocols:** Serve the same capture to VNC/RFB and RDP clients (including optional Classic RemoteApp). The zero-dependency [`<go-desktop-viewer>`](web/README.md) uses Native Session by default in the CLI, with a locally bundled decoding Worker.
- **Window-level sharing & AI Computer Use ready:** On supported backends, capture individual windows natively and authorize by application group instead of cropping the whole monitor; optional accessibility modules (macOS AX, Linux AT-SPI, Windows UIA) pair pixels and input with semantic UI inspection and actions.
- **Cross-language protocol reuse:** Compile the Go protocol engine to JS/WASM for browsers or WASI (`cmd/go-desktop-wasi`) with a ready-made Rust/Wasmtime host (`bindings/rust`), so non-Go applications can speak RFB and Native Session without rewriting them.

## Quick start

```sh
go get github.com/VaalaCat/go-desktop
```

### 1. Open one shared session, fan out scaled views, opt in to input

```go
ctx := context.Background()

// Capture-only by default; pass WithInput() to authorize pointer and keyboard control.
sess, err := godesktop.Open(ctx, godesktop.WithInput())
if err != nil {
	log.Fatal(err)
}
defer sess.Close()

// Attach an independent read-only viewer scaled to 1280x720 without resizing the monitor.
preview, err := sess.AttachViewport(false, image.Pt(1280, 720))
if err != nil {
	log.Fatal(err)
}
defer preview.Close()

// Read an independently scaled frame from the preview viewer.
scaled, _, err := preview.Snapshot(ctx)
if err != nil {
	log.Fatal(err)
}
_ = scaled

// Drive input when authorized.
if err := sess.Click(ctx, 420, 300); err != nil {
	log.Fatal(err)
}
if err := sess.TypeText(ctx, "hello from go-desktop"); err != nil {
	log.Fatal(err)
}
```

Need a one-shot image instead? Call `godesktop.Screenshot(ctx)` (runnable example in [examples/screenshot](examples/screenshot/)).

### 2. Embed remote desktop over your own connection

```go
// Share the same open capture over any authenticated io.ReadWriteCloser (WebSocket, SSH, stdio, ...).
view, err := sess.Attach(false) // read-only attachment; remote input also requires protocol opt-in
if err != nil {
	return err
}
defer view.Close()

// Serve a read-only Native Session over your authenticated stream (exact frames by default;
// configure Hybrid + an encoder to enable adaptive video):
srv := session.NewServer(view, session.ServerConfig{TrustedStream: true})
return srv.ServeConn(ctx, conn)

// Or swap in standard VNC (RFB) with the exact same view:
// rfb.NewServer(view, rfb.ServerConfig{VNCPassword: pass, ReadOnly: true}).ServeConn(ctx, conn)
```

### 3. Share a desktop with one binary

Download the binary for your platform from [GitHub Releases](https://github.com/VaalaCat/go-desktop/releases), or run `bash scripts/build-release.sh` from the checkout (Go 1.27.4+; output in `dist/release/`).

```sh
go-desktop serve             # Share the local desktop
go-desktop serve --synthetic # Or try an interactive demo without desktop permissions
```

By default, either command starts Native Session Web on `:6080`, VNC on `:5900`, and RDP on `:3389`. Open <http://127.0.0.1:6080> on the host. The listeners bind to all IPv4 interfaces without a password; use `--password` for authentication and `--view-only` to disable remote input and clipboard. See the [CLI quickstart](docs/guides/quickstart.md) for loopback binding and safe remote access.

## Platform support & permissions

| Platform | Native stack | Required permissions / setup |
|---|---|---|
| macOS | ScreenCaptureKit, VideoToolbox, AX | Screen Recording (capture); Accessibility (input) |
| Windows | DXGI Desktop Duplication / GDI, Media Foundation, UIA | Interactive Windows session; no secure desktop bypass |
| Linux X11 | XGB / MIT-SHM / XComposite, VA-API, AT-SPI | Authorized X session (`DISPLAY`); XTEST (input) |
| Linux Wayland | Direct (screencopy / DMA-BUF) & Portal (PipeWire), VA-API, AT-SPI | Compositor Direct permission or system Portal picker |

See the [capability matrix](docs/capabilities.md) and [platform setup](docs/guides/getting-started.md#platform-setup) for backend-specific details. `CGO_ENABLED=0` removes the C build toolchain, not OS permissions, runtime libraries, or drivers.

## Documentation

- **Start:** [Documentation index](docs/README.md) · [Go SDK guide](docs/guides/getting-started.md) · [CLI quickstart](docs/guides/quickstart.md)
- **Embed & route:** [Embedding guide](docs/guides/embedding.md) · [Persistent multi-viewer sessions](docs/guides/persistent-embedding.md) · [Window & app targeting](docs/guides/target-sessions.md)
- **Protocols & cross-language:** [Protocol selection](docs/guides/protocols.md) · [Native Session wire reference](docs/reference/session.md) · [RDP module](protocol/rdp/README.md) · [Browser WASM](web/README.md) · [Rust / WASI host](bindings/rust/README.md)
- **Project:** [Security & vulnerability reporting](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Code of conduct](CODE_OF_CONDUCT.md) · [Changelog](CHANGELOG.md)

## License

Original code is [MIT licensed](LICENSE). See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [assets/brand/README.md](assets/brand/README.md).
