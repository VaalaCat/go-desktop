# Embedding the SDK

The root package is `godesktop`, with import path
`github.com/VaalaCat/go-desktop`. Use `Screenshot(ctx)` for a single owned
Go image or `Open(ctx, options...)` for a persistent session.
Always close the session. The capture engine can be used directly if the
application needs lower-level provider composition. See the tested
[persistent embedding example](persistent-embedding.md) for direct integration
without routing local desktop frames through a network protocol.

## Capability and input policy

The default is capture-only. Query `Session.Capabilities(ctx)` and propagate
errors when a requested native feature is unavailable. Explicit options include:

| Option | Purpose |
|---|---|
| `WithBackend(name)` | Choose the native backend (`auto`, `x11`, `wayland`, `portal`, `darwin`, or `windows`, where applicable) |
| `WithDisplay(id)` | Select an existing display by ID; omit for Portal |
| `WithFPS(fps)` | Set the FPS ceiling for backends that accept it (greater than 0, at most 120) |
| `WithInput()` | Permit supported native input |
| `WithClipboard()` | Permit supported clipboard access |
| `WithSeparateCursor()` | Request independent cursor metadata; Windows prefers DXGI damage/cursor capture with cursor-free GDI fallback |
| `WithResize()` | Permit supported native display mode changes |
| `WithOptionalCapabilities()` | Open without unavailable clipboard, separate cursor, or resize capabilities; requested input remains required |
| `WithX11TemporaryTextKeymap()` | Allow temporary unused-keycode leases for unmapped text; requires `WithInput()` and the built-in X11 backend |
| `WithNativeSurfaces()` | Request strict native GPU capture; no implicit CPU fallback |
| `WithCPUCapture()` | Disable automatic native surface preference; retain native CPU damage and cursor capture |
| `WithRenderNode(path)` | Select the DRM render node and request native GPU capture on Wayland Direct |
| `WithVirtualDisplay(w, h)` | Request an actual virtual display with explicit dimensions where supported |
| `WithManagedVirtualDisplay()` | Request a compositor-sized virtual display through a supporting provider, such as Portal |
| `WithPortalRestoreTokenPath(path)` | Enable Portal consent restoration via a private token file when supported; an empty path disables it |
| `WithVirtualOutputManagement()` | Permit managing existing driver-backed outputs |
| `WithProvider(p)` | Supply an independently authorized provider |

macOS callers selecting the explicit platform provider may combine
`darwin.Options{NativeSurfaces: true, TrustNativeDirtyRects: true}`. The
ScreenCaptureKit native callback attaches validated conservative damage to
the retained IOSurface without mapping it. An explicit CPU consumer can
repair just the dirty regions from a complete raw sequence trail; lost,
scaled, malformed, dense or expired metadata uses a full CPU readback.
The CPU path periodically reads the full frame to reconcile the result.
GPU-only consumers do not map CPU pixels.

These options do not grant OS permissions. Physical key injection and Unicode
text are separate; the SDK does not silently paste via clipboard to enter
text. Use `Click`, `Tap`, `TypeText`, `Scroll` and `Drag` on a session
opened with input enabled. Coordinates are selected display native pixels.

## Lifetime and fan-out

Open one long-lived desktop, attach one view per independent consumer and
close each after use. `Attach(false)` supplies a read-only view.
`Attach(true)` permits a control lease when the session allows input.
Only one writable view can own input at a time; release control or close the
view to hand off. Closing a view does not close the capture engine.
For a read-only view example, see [Persistent embedding](persistent-embedding.md).
The same view can be passed to `session.NewServer` or `rfb.NewServer`.

## Pixels, surfaces and sequences

- `Screenshot` and `CaptureRegion` return owned Go images.
- `Capture` returns an immutable CPU frame. `WaitFrame` can wait for a
  later sequence within the caller's context.
- `Snapshot` returns a snapshot with explicit lifetime; close it. Select
  `godesktop.SnapshotNative` only when the provider supports native surfaces
  and they were explicitly requested. `SnapshotPaired` can expose coherent
  CPU pixels and a native lease where supported.
- `Surface` returns a retained platform-native resource; close it and obey
  the resource's native device/format constraints. A native lease is not a
  cross-process texture or a CPU image.
- `WaitSnapshot` uses engine-scoped snapshot sequences; do not mix its
  sequence domain with the Capture/WaitFrame API.
- Borrowed client frame buffers are opt-in. Copy anything retained beyond
  the next update. Default immutable mode is safer for asynchronous renderers.

## Display and clipboard management

To change the shared capture to another existing display, call
`(*Session).Switch(ctx context.Context, spec desktop.Spec) error` with
`desktop.Spec{DisplayID: id}`. The engine opens the replacement before
closing the previous source and keeps attached views open.
`SwitchDisplay(ctx, displayID)` is the remote `protocol/session.Client`
method, not a root SDK method. Changing a resolution, rotating
an output or selecting a new source invalidates stale geometry. A virtual
extension display is not a private OS session; support depends on actual OS
interfaces, compositor or signed driver. No synthetic framebuffer is passed
off as a virtual system display.

Clipboard text/image access is explicit. File clipboard and semantic
accessibility extensions require separate host-provided policy; they do not
enumerate user files or automate agents. See [display modes](../reference/DISPLAY-MODES.md),
[clipboard](../reference/CLIPBOARD.md), [input](../reference/INPUT.md) and
[Session extensions](../reference/session.md).

## Independent output sizes

A controller, browser, or thumbnail can share one capture without modifying
the host's monitor mode. Use the original view for native GPU surfaces and
full-resolution interaction, or attach a fixed-size pixel viewport:

```go
thumb, err := s.AttachViewport(false, image.Pt(320, 240))
if err != nil { return err }
defer thumb.Close()
// thumb implements desktop.Desktop and desktop.PixelSource.
// Pass it to any protocol server or read it directly.
```

For a writable view, pass true (subject to the existing session permissions
and control lease). The aspect-fit content is centered in opaque black bars;
mouse, separate cursor, touch and pen coordinates map back to source pixels.
A new press in a bar is rejected; an existing drag can end at the edge.
Clipboard and physical keyboard semantics are unchanged. Touch/pen geometry
is generation-bound. A viewport is fixed-size and does not expose display
mode changes or the unscaled native surface. Use a zero size for the
original unmodified path. The current scaling path is CPU bilinear; it
reads source rows directly, only materializes the output, and shares the
immutable scaled buffer among matching views with a bounded cache.

For a fixed transmitted size over `native-stdio`, pass `--output-width 320
--output-height 240`. Fixed output scaling requires a CPU-capable path and
cannot be combined with `--allow-resize`, which permits physical mode changes.
For dynamic scaling, the built-in Native Session Web viewer can set its
transmitted size without changing the remote display. See the
[browser SDK guide](../../web/README.md#what-the-browser-client-can-negotiate).
With `native-stdio --protocol session --video auto` and no fixed dimensions,
the peer can also call `SetOutputSize(ctx, percent, maxSize)`. For embedding, use `s.AttachScaledViewport(allowInput)`. The
view starts unscaled, follows display changes and fills its output without
bars. Use 100 percent and zero bounds for the original size. The CPU pixel
path still supports adaptive video when an encoder is available.

## Multi-view exact keyframe sharing

When constructing multiple Native Session servers for the same authorized
capture, the host can share a bounded `session.ExactFrameCache`:

```go
cache := session.NewExactFrameCache(16 << 20)
cfg := session.ServerConfig{TrustedStream: true, ExactCache: cache}
// Each authorized peer has its own Server and host-owned connection/lanes.
server := session.NewServer(view, cfg)
```

The cache shares only independently decodable full exact packets whose
immutable source identity, source generation/sequence, dimensions, encoder
features and limits match. Flat and persistent banded frame readers expose
non-owning identity, so the cache cannot extend a capture buffer's lifetime.
A hit copies bytes to the peer's own scratch, and the peer still installs its
own baseline and anchor. Prediction/delta states, authentication, pacing,
input and delivery remain per-peer. Unsuitable or oversized frames, custom
readers without identity, and instrumented encoders bypass the cache. Eight
entries at most, default 16 MiB, maximum 64 MiB. `Stats()` and `Clear()` let
the host inspect and retire cache state. This is not multicast or sharing a
predictive video stream; a slow receiver does not hold an encoding-cache lock
while writing its reply.
