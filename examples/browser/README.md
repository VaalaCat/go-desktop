# Browser viewer (Go/WASM + Canvas)

The example is a browser-based RFB remote desktop viewer.
The Go SDK owns RFB negotiation, frame decoding, and metadata; a small dependency-free
JavaScript ES module owns the WebSocket, byte pump, Canvas2D renderer and UI.
No npm package install, external CDN, service, or node server is required for use.

## Open the viewer

Use a [release binary](https://github.com/VaalaCat/go-desktop/releases), or
run `bash scripts/build-release.sh` from the checkout to embed the page and its
WASM runtime in one executable. To try the interactive demo without sharing
your desktop, run:

```sh
go-desktop serve --synthetic --protocol vnc --vnc-listen='' --http 127.0.0.1:6080
```

Open <http://127.0.0.1:6080>. The English viewer discovers the same server and
connects automatically if no password is set. If the server has a Web/VNC
password, the page prompts for it. For real-screen access, omit `--synthetic`
and grant the [platform permissions](../../docs/capabilities.md). Use
`--view-only` to enforce read-only access on the server. Do not expose a
passwordless listener to untrusted networks.

The canvas fills the space below the toolbar. On narrow screens, secondary
controls move into **More**:

- **Read only / Control** toggles browser input when allowed by the server.
- **Trackpad** moves the remote pointer relative to finger motion; **Direct**
  maps touches to the desktop position. These modes send RFB pointer events,
  not native touch or pen. Pinch to zoom; two-finger gestures scroll or pan
  according to the active mode. **Follow cursor** pans a zoomed view to keep
  the pointer in view.
- **Keyboard** opens the device keyboard and a strip of common remote keys.
  **Keys** sends supported key combinations; **Clipboard** sends or copies text
  explicitly.
- **View** offers Fit, 1:1, and manual zoom, picture quality presets, optional
  **Stream stats** (resolution, render FPS, frame count and zoom), fullscreen
  via the toolbar, and a PNG screenshot. On a desktop, Alt-drag or Alt-scroll
  pans a zoomed view; Ctrl-scroll zooms. Changing picture quality reconnects.
  The built-in `go-desktop serve` endpoint supports RFB Tight JPEG negotiation:
  **Exact (Lossless)** requests lossless updates, while **Auto**, **Balanced**,
  and **Fast** offer JPEG quality levels for eligible updates.
- **Clients** shows the WebSocket endpoint, enabled native VNC/RDP addresses,
  and the RDP username and TLS fingerprint when available. It also offers
  manual WebSocket connection settings.

For a live desktop and remote viewers, see the
[CLI quickstart](../../docs/guides/quickstart.md). Use HTTPS/WSS with a trusted
certificate for remote browser access; the shipped page allows same-origin
plaintext WebSocket for HTTP deployments. A separate viewer deployment falls
back to manual connection settings if server metadata is unavailable. To
build the separate viewer bundle from source, run
`bash scripts/build-quickstart.sh`; pass `--web-dir dist/quickstart/web` to
serve those assets rather than the embedded copy.

## Embed in your application

The ES module is intentionally framework agnostic. Host the module and
matching Go runtime locally alongside the WASM binary. No CSS or page
controller is required if your product supplies its own layout.

```html
<div class="screen">
  <canvas id="desktop"></canvas>
  <canvas id="cursor" aria-hidden="true"></canvas>
</div>
<style>
  .screen { display:grid; }
  .screen canvas { grid-area:1/1; width:100%; height:auto; display:block; }
  #cursor { pointer-events:none; }
</style>
<script type="module">
  import { DesktopViewer } from "./desktop-viewer.js";
  const viewer = new DesktopViewer({
    canvas: document.querySelector("#desktop"),
    cursorCanvas: document.querySelector("#cursor"),
  });
  viewer.addEventListener("state", event => console.log(event.detail));
  viewer.addEventListener("frame", event => console.log(event.detail));
  // Call in response to a real connection action in your UI:
  await viewer.start({ url:"/vnc", password: sessionPassword, clipboard:true });
  viewer.setInputEnabled(true); // explicit control; focus stays inside canvas
  // On a disconnect or framework unmount:
  // viewer.stop();       // restartable
  // viewer.destroy();    // remove listeners after final unmount
</script>
```

For a trusted loopback test endpoint, pass `allowTrustedNone:true` explicitly
instead of a password. A non-loopback plaintext connection needs explicit
`allowSameOriginPlaintext:true` and a same-origin endpoint. The reusable
component blocks cross-origin endpoints by default; a caller enabling
cross-origin WSS also needs the server to allow that origin. You can provide custom `wasmURL` and `runtimeURL`
or pre-load the low-level GoDesktop API and pass it as `api`.
The browser uses a singleton runtime, then allocates/cleans one WASM session per
viewer. `start` resolves after protocol handshake; `frame` and `stats` events
arrive when actual frame data is decoded. Reconnect starts a new session.
The transport pump retains every unaccepted input suffix, caps queued bytes
and WebSocket buffered bytes, and closes rather than dropping protocol bytes
when the receive limit is exceeded. `capturePNG()` exports the last decoded
framebuffer (not the separate cursor layer).

**Clipboard** is separately opt-in at connection time. `viewer.sendClipboard(text)`
sends explicit text; `clipboard` events expose remote text. The example can
load local text into an editable box only after the user clicks **Paste from
device**; a separate **Send text** click transmits it. Copying remote text to the local
system clipboard also requires an explicit click. The reusable component has
no navigator.clipboard accesses. User/OS/browser clipboard permissions can
deny the action; the editable text box remains available. RFB supports
independent clipboard authorization, including exclusive server controller
ownership: toggling the browser's local view-only mode releases held keys
but the server's controller lease is released at disconnect. A second peer
can view and receive clipboard updates while the first controls; switching
controllers requires disconnect.

**Keyboard and mouse**: pointer position mapping, left/middle/right buttons,
wheel and common X11 keysym mappings are implemented. Keyboard input is
focus-scoped, and held keys/buttons release on blur, pointer cancel and stop.
The embedding component is view only by default; the example opts into local
control when the toolbar is set to **Control**. This does not override
server-side rights. IME composition, browser-intercepted system shortcuts or
platform Unicode injection are not claimed universally; native platform
capabilities govern the result.

**Native touch and pen**: when a Native Session viewer negotiates input
(`protocol:"native", enableInput:true`) and local control is enabled, true
touch/pen pointer events use the negotiated digitizer API by default. More
than one independent touch contact can be active. The viewer requests a
geometry token for the rendered frame before sending a gesture, keeps
ordered pending phases bounded, maps pen hover/pressure/tilt only when
negotiated, and clears contacts on cancel, lost capture, blur and connection
stop. Browser-reported touch pressure is optional (`forwardTouchPressure:true`);
a generic browser may report synthetic values, so it is not assumed to be
physical sensor data. Pen pressure is the browser-reported value.

If the peer/runtime does not support a digitizer, these inputs do not
silently turn into mouse actions. Choose `digitizerMode:"mouse"` explicitly
for Native Session mouse compatibility. Standard RFB retains its existing
mouse-compatibility default. Viewer state distinguishes the chosen mode
and negotiated `nativeTouch` / `nativePen`. Mouse, keyboard and wheel
behavior remains unchanged. On an asynchronous failure after digitizer input
was admitted, the viewer closes the session instead of replaying uncertain
events; the Native Session server reset releases any residual contacts.

```js
await viewer.start({
  protocol: "native",
  url: "/session",
  allowTrustedNone: true,
  enableInput: true,
  digitizerMode: "native", // default for Native Session
});
viewer.setInputEnabled(true);
```

The viewer renders decoded frames through a **CPU framebuffer path**. Its optional ABI-1
`copyFrameDelta(session, after, destination)` copies packed BGRA rectangles of
one atomic snapshot, using the exact previously rendered sequence. The default
component converts and submits those tiles separately to Canvas2D instead of
copying/converting/uploading a full image every update. Initial frames, resize,
unavailable damage chains and dense damage use a full repaint. RFB retains a
bounded damage trail across skipped updates; Native Session retains its ordered
visual credit until a successful copy (short destinations do not consume it).
Older ABI-1 runtimes without the method retain the full-copy behavior.
`ViewerStats.pixelBytes` counts WASM-to-JS bytes, `pixelRects` counts Canvas
submissions and `fullFrames` counts full updates; these are distinct from wire
traffic. No claim is made about the browser's internal GPU transfer behavior.
The viewer never claims native GPU video decode or zero copy. The low-level JS ABI also exposes a direct
native Session, video/ROI packet metadata, independent cursor/clipboard and
extension operations (see [the API types](go-desktop.d.ts) and [codec negotiation](multicodec.md)).
The component can render an exact native Session through a caller-owned
trusted WebSocket bridge using `protocol:"native", allowTrustedNone:true`
and `enableInput:true` if input negotiation is wanted; the CLI's browser
`/vnc` endpoint is RFB only. No native Session WebSocket service or browser
RDP implementation is implied. Arbitrary transport hosts can still use the
lower-level `feed` / `drain` API and choose their own renderer.
