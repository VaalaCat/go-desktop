# Adaptive session pacing

Native Session allows two reliable pictures in flight by default. For
high-latency links, set `ClientConfig.PictureWindow` to request up to eight
with `FeatureExtendedPictureCredit` (bit 38). Set `PictureBytesTarget` to
adjust how many requests are refilled based on recent picture sizes; it is
not a hard byte limit. A host can also lower the active limit with
`Client.SetPictureCredit(n)` without discarding pictures already requested.
Extended credit does not require a separate picture lane.

The server's optional `PacingPolicy` bounds frame cadence and adjusts lossy
picture budgets when writes repeatedly block. It does not change the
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
capture, or create an encoder. If `Pacing` is nil, the SDK responds to picture requests without this
pacing policy. The CLI enables pacing automatically for Session `-video
auto` and adaptive or region video modes, not for fixed-video or RFB modes. The policy also works for a lossless-only Session if opted in.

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
- By default, exact frames are not reclassified just because the network is slow.
  Hybrid chooses its mode by source content and negotiated capabilities. For an
  application that prefers responsiveness to temporary image clarity, set
  `PacingPolicy.TargetPictureLatency` (for example, `120*time.Millisecond`).
  After sustained blocked picture writes (or one exceptionally long large write), the policy can choose a negotiated mixed raster
  update for a smaller change, only if that candidate is actually smaller
  than the exact payload. Small writes and idle time are not congestion evidence.
  Cheap small UI changes use PNG and retain exact pixels. Under explicit latency pressure the JPEG quality can decrease more quickly, respecting the minimum quality (default 40 with a latency target; otherwise 55).
  Sustained fast writes restore the normal rule; idle repair restores exact
  pixels. This is an opt-in local write-time objective, not a display deadline.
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
  FPS/bitrate/JPEG quality. This is sender-side backpressure feedback, **not**
  an RTT estimate, network-delivery or rendered-frame acknowledgement, or CPU
  measurement. A transport with deep buffering can hide congestion; host-side
  buffer limits remain important.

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
rectangles are exact. Large rich-color rectangles may be temporarily lossy;
a stationary scene is refined exactly on the next applicable incremental
request. Nonincremental or partial requests remain exact. CopyRect is not
emitted from a surface with outstanding lossy regions.

The browser's RFB options object supports `jpegQuality` on the client and
`allowJPEG` on the server. For the provided viewer, pass e.g.
`{ protocol: "rfb", jpegQuality: 50 }` when starting a connection.
The WASI metadata flags expose `GD_META_ALLOW_JPEG` and
`GD_META_JPEG_QUALITY_LEVEL(n)` (1–10 maps to 10–100; zero disables).

Set `session.ServerConfig.JPEGQuality` (zero defaults to 80) to choose the adaptive JPEG ceiling; the floor never exceeds that ceiling. For Tight, `rfb.ServerConfig.JPEGQuality` caps the viewer-offered quality without enabling JPEG for viewers that did not negotiate it. For Native Session over stdio, use `--jpeg-quality 40` with `--video auto`. Exact repair remains lossless at the selected viewport resolution.
