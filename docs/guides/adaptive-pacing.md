# Adaptive session pacing

Native Session allows two reliable pictures in flight by default. For
high-latency links, set `ClientConfig.PictureWindow` to request up to eight
with `FeatureExtendedPictureCredit` (bit 38). Set `PictureBytesTarget` to
adjust how many requests are refilled based on recent picture sizes; it is
not a hard byte limit. A host can also lower the active limit with
`Client.SetPictureCredit(n)` without discarding pictures already requested.
Extended credit does not require a separate picture lane. Hybrid clients
also negotiate receiver feedback automatically. If reliable pictures
repeatedly become stale while waiting in the client receive queue, the SDK
temporarily limits the refill window to one and restores the host ceiling
after sustained timely consumption. The SDK drains already-issued replies
in order: predictive and exact reference state is never dropped.

The server's `PacingPolicy` bounds frame cadence and adjusts lossy
picture budgets from actual delivery and blocked writes. It does not change the
transport, authentication rules, pixel format, or lossless wire encoding.

```go
cfg := session.ServerConfig{
    TrustedStream: true, // only when the host already authorized this connection
    VideoFPS:      60,
    VideoBitrate:  8_000_000,
    Pacing: &session.PacingPolicy{
        MinFPS: 10,
        MinBitrate: 500_000,
    },
}
```

Supply your existing video provider and/or hybrid policy as appropriate. These
settings are ceilings, not requirements to allocate memory, continuously
capture, or create an encoder. For interactive sessions that authorize JPEG, a nil `Pacing` selects the
automatic policy, and a nil hybrid policy selects mixed visuals. Exact-only
sessions remain pull-driven unless explicitly paced. Set `DisablePacing` to
disable pacing or `PacingPolicy.DisablePictureLatency` to use normal hybrid
selection without a latency objective. The Session stdio CLI defaults to
automatic video and quality; explicit `--video off` retains exact-only mode.
RFB and fixed-video modes retain their own behavior.

- Acquisition is paced **before** borrowing a surface or reading pixels. Time
  already spent acquiring, encoding, or writing an update counts toward the
  next interval. The policy does not alter a shared OS capture producer's FPS;
  it reduces this peer's acquisition/encoding/upload work, not necessarily
  the backend's capture cost. Slow consumers skip intermediate source snapshots where
  appropriate, not ordered encoded packets or baseline transitions.
- Three consecutive pressure samples reduce the budget; recovery requires
  sustained lighter writes. Sustained video encoder delays can lower cadence
  without attributing CPU/driver stalls to network bitrate. Repeated absence of
  picture credits can also lower cadence without lowering image quality.
  Bounds, cooldowns and sparse-sample handling avoid
  frequent oscillation. Independent control and clipboard work can still
  proceed while an acquisition waits. A single ordered byte stream cannot
  bypass a picture payload whose write is already in progress.
- Interactive JPEG-capable sessions use an automatic 120ms local picture
  budget. Large initial exact updates can be divided into a bounded probe
  and the remaining transaction. A fast delivery completes it exactly;
  a slow delivery permits a newer mixed raster update without corrupting
  the reference. Small feedback samples establish a delay baseline so
  high RTT alone does not justify discarding precision. A positive
  `PacingPolicy.TargetPictureLatency` explicitly permits earlier proactive
  lossy selection before congestion has been observed.
  Structured desktop regions are separated from photographic content;
  they retain exact PNG pixels when the encoded cost is reasonable. Under explicit latency pressure the JPEG quality can decrease more quickly, respecting the minimum quality (default 40 with a latency target; otherwise 55).
  Sustained fast writes restore the normal rule; idle repair restores exact
  pixels. This is a local delivery budget, not a display deadline.
  It does not authorize JPEG on an exact-only connection. The CLI supports
  `native-stdio -protocol session -video auto -picture-latency 120ms`,
  `GO_DESKTOP_PICTURE_LATENCY=120ms`, or JSON `"picture-latency":"120ms"`
  with the same setting. A peer that negotiates `FeaturePictureLatency`
  (bit 40) can call `SetPictureLatency(ctx, target)` while connected. A peer
  that negotiates `FeatureOutputSize` (bit 39) can separately change only the
  transmitted picture size with `SetOutputSize(ctx, percent, maxSize)`.
  See the [wire reference](../reference/session.md#picture-credit-and-controls).
- A configurable video provider receives the current target budget on opening
  a stream. If the encoder implements `SetBitrate(context.Context, int) error`,
  Session may update that budget at a complete picture boundary. If unsupported,
  it may reopen the encoder at a rate-limited boundary, sending the existing
  keyframe/reset notification before any dependent picture. Legacy factories can also change bitrate in place if the host
  explicitly supplies their initial bitrate in `VideoBitrate` and the returned
  encoder implements the setter. Fixed factories without this capability
  benefit from pacing, but cannot be reopened at a different configured rate.
- Optional `PacingPolicy.OnSample` exposes the completed picture payload size,
  outstanding picture-request count, write/service/codec/credit-wait
  durations, and target
  FPS/bitrate/JPEG quality, plus new receiver feedback when available.
  Local writes are not network delivery or screen presentation.
  A transport with deep buffering can hide congestion; host-side
  buffer limits remain important.

## Receiver and presentation feedback

For Native Session hybrid visuals, the client automatically acknowledges
consumption after it has applied the lossless update or validated the encoded
video packet. This is **not** a video decode or presentation acknowledgement.
A renderer can also report the actual stage without waiting on the network:

```go
visual, err := client.NextVisual(ctx)
if err != nil { return err }
// Draw the ordered update, then report that the draw was submitted.
if visual.DeliveryID != 0 {
    _ = client.ReportPresentation(visual.DeliveryID, session.VisualSubmitted)
}
// If the native renderer provides a real presentation callback, it can
// separately report session.VisualPresented for the same token.
```

The SDK's Canvas viewer reports submission automatically. Canvas submission
is not monitor scanout. Bindings also expose the delivery token and the
nonblocking report operation (WASI: `gd_native_visual_delivery_id` and
`gd_native_report_presentation`; Rust: `last_native_visual_delivery_id` and
`report_native_presentation`). The token is distinct from a frame sequence
because an exact repair may reuse a source sequence. Disposable previews have
no reliable delivery token.

The sender measures elapsed delivery-to-feedback on its own clock, and the
client measures queue and processing time on its own clock. Neither is
cross-machine timestamp subtraction or a standalone RTT estimate. Consumer
delay can reduce cadence without treating pure network RTT as a reason to
reduce fidelity. The feedback queue coalesces stages; it does not alter
reference ordering or interfere with receipt acknowledgements.

## Standard VNC/Tight JPEG

The `go-desktop serve` VNC/Web endpoint enables negotiation of standard
Tight JPEG. For an embedded server, opt in with `rfb.ServerConfig.AllowJPEG`.
The viewer must also advertise a JPEG quality level. The Go client does so via
`rfb.ClientConfig.JPEGQuality` (1–100, rounded to the standard ten levels;
zero disables). No private wire extension is required. See the [RFB protocol's
JPEG quality pseudo-encoding](https://github.com/rfbproto/rfbproto/blob/master/rfbproto.rst#jpeg-quality-level-pseudo-encoding).

Viewers without a JPEG quality offer still receive only lossless updates.
In the Web viewer, **Exact (Lossless)** disables the offer; **Auto**,
**Balanced**, and **Fast** offer different JPEG quality levels. Small UI
rectangles are exact. Changed rectangles are partitioned by sampled local structure; continuous
photo regions may use JPEG while structured UI remains exact. This is
pixel-content analysis, not semantic text detection. Each approximate region
has its own 250 ms quiet deadline and is refined exactly on the next
applicable incremental request, even if a different region is still moving.
Nonincremental or partial requests remain exact. CopyRect is allowed only
when every source rectangle in the ordered move batch is known exact;
unrelated lossy regions do not disable safe copies. Substantive time blocked
inside transport writes can lower the negotiated JPEG quality (never above
the viewer or host ceiling); fast writes gradually restore quality. This is
not a presentation ACK and does not remove TCP head-of-line blocking.

The browser's RFB options object supports `jpegQuality` on the client and
`allowJPEG` on the server. For the provided viewer, pass e.g.
`{ protocol: "rfb", jpegQuality: 50 }` when starting a connection.
The WASI metadata flags expose `GD_META_ALLOW_JPEG` and
`GD_META_JPEG_QUALITY_LEVEL(n)` (1–10 maps to 10–100; zero disables).

Set `session.ServerConfig.JPEGQuality` (zero defaults to 80) to choose the adaptive JPEG ceiling; the floor never exceeds that ceiling. For Tight, `rfb.ServerConfig.JPEGQuality` caps the viewer-offered quality without enabling JPEG for viewers that did not negotiate it. For Native Session over stdio, use `--jpeg-quality 40` with `--video auto`. Exact repair remains lossless at the selected viewport resolution.

### Interruptible exact restoration

When the picture-latency policy observes sustained blocked writes,
a large lossless restoration is transferred in bounded messages rather than
as one nonpreemptible write. Before the next message, Session checks for a
new acquisition. If it changed, the incomplete restoration is superseded
without advancing the exact reference. A small new text or pointer-driven
change can therefore become visible without waiting for the obsolete
restoration. An unchanged desktop finishes the transaction and restores exact
pixels. No new drawing API, layer ownership or transport is required.
This divides transfer work, not the actual renderer's frame; it does not
progressively draw an incomplete exact image. A single reliable transport
still cannot cancel bytes already accepted by its send buffer; a separately
bound picture lane and disposable previews remain useful on weak links.

## Real desktop interaction fixture

On Linux with Xorg dummy, GTK3/PyGObject, and the X11 utilities installed,
run `scripts/gtk-experience.sh` (set `GO_DESKTOP_GTK_PROTOCOLS="gds1 rdp"` for the same fixture over both protocols). It starts an isolated authenticated X11
display, sends keyboard, wheel and drag input through Native Session, and
reports callback-marker visibility times plus final exact screenshot matching
under LAN, shaped 1 Mbps / 160ms RTT, and shaped 2 Mbps / 300ms RTT / 3% loss.
These are controlled desktop tests, not monitor scanout or public WAN tests.

## Adaptive output resolution

A live scalable viewport (`AttachScaledViewport`) implements
`desktop.AdaptiveOutputSizer` independently from the caller's
`desktop.OutputSizer`. Network adaptation scales the *result* of that
view's requested size/fit, never the hardware display and never another
subscriber. Exact-only connections and fixed viewports remain unchanged.
Native Session uses this only when the peer has negotiated hybrid raster
and output sizing; full resolution is retained on fast networks and for
ordinary small exact text/copy updates.

Sustained oversized lossy pictures after quality/bitrate reduction can
lower resolution in bounded steps. Transient spikes or propagation delay
alone do not qualify. Recovery is slower while motion continues; after an
unchanged source settles, the requested resolution is restored exactly even
if the link remains slow. Each change uses normal geometry generation and
exact repair, preserving input mapping to the frame the user actually saw.

`PacingPolicy.MinOutputScale` defaults to 50; set it to 100 to lock the
view's requested resolution. For native Session stdio, the standard CLI,
environment and JSON config support `--min-output-scale 100`,
`GO_DESKTOP_MIN_OUTPUT_SCALE=100`, and
`"min-output-scale":100`, respectively. Fixed `--output-width` /
`--output-height` views are not resized by the adaptive policy.

## Native encoder preference

On Windows and macOS interactive desktop opens, the SDK tries the native
surface path first with a bounded startup and verifies an initial CPU repair
readback. Unsupported or failing native startup falls back to the regular
platform CPU capture. A scalable viewport retains its paired native lease
only when the **actual** output geometry and color depth are identity; other
views use exact transformed pixels. No pixel/texture of another acquisition
is substituted. The hybrid encoder can use a negotiated codec's native
surface or native ROI support, otherwise using CPU input with the same codec.
A representation change or automatic native encoder failure uses the normal
decoder reset and keyframe; GPU availability never requires the viewer to
negotiate a different protocol.

Use `WithCPUCapture()` and `ServerConfig.DisableNativePreference` to
explicitly choose CPU input, or `--cpu-capture` on the native Session auto
stdio tool. `VideoNative` and `WithNativeSurfaces()` are strict explicit
native modes. Native encoder input is not a promise that an entire desktop
has zero CPU readback: exact classification/repair still need pixels, and
consumer code that requests CPU frames still receives them.

## Source motion and output sizing

A source may nominate up to four motion vectors tied to its preceding
sequence (for example validated Desktop Duplication move metadata). The
engine remaps the sequence, and a scaled view projects only vectors whose
coordinates are exactly representable as integer output-pixel offsets. The
same verified planner is used by GDS1, and nominated moves are translated
into safe ordered CopyRect / SurfaceToSurface operations where standard
VNC or RDP permits them. All candidate pixels are checked against the
actual exact reference; missing, stale, fractional or incorrect hints use
normal motion discovery and repair. No new wire capability or transport is
required.

For mixed native video sessions (`AdaptiveVideoPolicy.Region`), video eligibility
uses the same local content classifier as mixed raster. A dense changed region
alone is not sufficient: structured nonuniform UI is kept exact, a candidate
video rectangle may narrow to the largest eligible continuous region, and an
active region that becomes structured is repaired exactly. Uniform backdrops
may accompany continuous areas. If no appropriate video region is selected,
negotiated mixed raster remains available. The analysis is sampled and is not
semantic text recognition.
