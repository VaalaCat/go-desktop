# Opt-in multi-codec Direct Session browser host

`nextVisual` reads the next ordered update for any Direct Session client,
including exact, legacy H.264, and explicitly negotiated codecs. Existing RFB
continues to use `copyFrameSnapshot`.

```js
const id = GoDesktop.createNativeRegionClientWithCodecs(
  1 << 20, 1920 * 1080, true, 0, ['av1', 'vp9', 'h264']
);
// Register onChange(id, schedulePump) and schedule a pump on incoming bytes.
// Use feed and drain on the authenticated transport, then read visual updates.
const update = GoDesktop.nextVisual(id);
if (update) {
  // Clear the canvas on isFullFrame. Paint rects in order, then decode and
  // draw video in video.region. Decoder reset alone does not clear pixels.
}
```

Offer only codecs supported by the host decoder. The server selects its
preferred mutual codec. Legacy H.264 has Annex-B video data, empty config and
`timeScale` 0. Video configuration and payload are separate Uint8Arrays. PTS
is an exact signed decimal string. Every update must be drawn in order;
Mixed raster updates contain only changed rectangles, with independently decodable PNG for cheap exact UI changes and JPEG for lossy motion. Browser consumers can decode the declared `kind` (`png` or `jpeg`) before overlaying the rect.

The sibling runnable Node tests use the compiled Go JS/WASM/WASI reactor
and actual Go Session stdio. The fixture provider injects independently
encoded AV1 config and access units; it is **not** a hardware encoder test.

```sh
# from repository root
bash scripts/build-web.sh
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -buildmode=c-shared -o /tmp/vd-wasi.wasm ./cmd/go-desktop-wasi
go build -o /tmp/vd-peer ./protocol/session/host/testdata/multicodecpeer
node web/native-multicodec-roundtrip-node.mjs dist/web/go-desktop-browser.wasm dist/web/wasm_exec.js /tmp/vd-peer protocol/scrcpy/testdata/source.av1
node examples/wasi/native-multicodec-roundtrip.mjs /tmp/vd-wasi.wasm /tmp/vd-peer protocol/scrcpy/testdata/source.av1
# Same arguments plus "hybrid" or "region", using:
# web/native-multicodec-visual-node.mjs
# examples/wasi/native-multicodec-visual.mjs
```

Real browser render acceptance (Chromium 142): `native-multicodec-live.mjs`
uses the same peer in ROI mode, the real Go WASM binding, an actual browser
VideoDecoder, and Canvas compositing with pixel checks outside the ROI.
Set PLAYWRIGHT_PACKAGE, CHROMIUM_BIN, and optionally SCREENSHOT; pass the
same four arguments as native-multicodec-roundtrip-node.mjs. Verified
the exact baseline and two decoded AV1 pictures, separate configuration,
PTS, ordered rectangle drawing, and fragmented transport.

Browser decoder stalls report `video-decode-timeout`. Configure the deadline with
`DesktopViewer.start({ videoDecodeTimeoutMs: 5000 })` or the component attribute
`video-decode-timeout`; the viewer reconnects without video after a decoder failure.
