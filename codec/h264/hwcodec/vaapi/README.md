# Linux VA-API H.264 surfaces

The `vaapi` package connects H.264 codecs to native DMA-BUF surfaces on Linux
amd64 and arm64. It requires an accessible DRM render node and a VA driver
that supports the stream, formats, and operations you select. It is optional;
installing the SDK alone does not select a hardware codec.

## Direct VA-API (default)

`SurfaceDecoderFactory` and `SurfaceEncoderFactory` use the system
`libva.so.2` and `libva-drm.so.2` directly, without GStreamer or CGO. The
low-delay decoder takes a complete Annex-B H.264 access unit at a time and
returns a leased NV12 DMA-BUF. The encoder imports a compatible DMA-BUF on
its render node and can use VA video processing for conversion or cropping.
`SurfaceRegionEncoderFactory` selects a region of the same native source.

```go
import "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/vaapi"

// Pass these factories to a native-surface protocol client and server.
decoder := vaapi.DirectSurfaceDecoderFactoryOn("/dev/dri/renderD128")
encoder := vaapi.SurfaceEncoderFactory(vaapi.EncoderOptions{
    RenderNode: "/dev/dri/renderD128",
})
// RFB: ClientConfig.H264SurfaceDecoder and ServerConfig.H264SurfaceEncoder.
```

Without an explicit node, the decoder requires a uniquely identifiable GPU.
The encoder can use the source's render-node identity when available; it
rejects a device mismatch. The native paths do not silently fall back to a
software codec, CPU mapping, or pixel upload. Driver-side GPU copies are
possible. Use RFB `ReadSurfaceUpdate` or `RunSurface` to consume native
frames, and retain each lease until dependent GPU work has finished. Do not
close borrowed plane FDs directly.

## Explicit GStreamer path

Use `GStreamerSurfaceDecoderFactory` or `GStreamerSurfaceEncoderFactory`
if your deployment uses the GStreamer VA plugin. These are explicit
alternatives, not fallback paths. Install the relevant GStreamer libraries
and VA elements (decoder: `vah264dec`; encoder: VA postprocessor and
H.264 encoder), `h264parse`, and compatible libva/DRM support. The native
format and driver still have to support DMA-BUF import or export.

## Import into an existing VA display

For applications that already own an initialized `VADisplay`, `NewImporter`
imports a compatible lease with DRM PRIME2. It does not terminate the display
and is not itself a codec. This importer accepts upright, linear,
single-plane BGRA/XRGB DMA-BUF surfaces. Treat the imported surface as
read-only, finish external GPU work before closing it, and close all imports
before terminating the caller-owned display.
