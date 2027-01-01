# Browser SDK and `<go-desktop-viewer>`

Embed a remote desktop in any web app without a framework, npm dependencies,
or a CDN. The shipped Web page uses the same component and runs entirely from
locally served assets. A live desktop still needs a connection to its host.

## Run the built-in viewer

Use a [release binary](https://github.com/VaalaCat/go-desktop/releases), or run
`bash scripts/build-release.sh` from the checkout and use the binary in
`dist/release/`. Try an interactive synthetic desktop on loopback:

```sh
go-desktop serve --synthetic --http 127.0.0.1:6080 --vnc-listen='' --rdp-listen=''
```

Open <http://127.0.0.1:6080>. The page discovers the server through `GET /api/info`
and connects over Native Session (`/session` with an optional independent raster
preview on `/session/preview`). It connects automatically without a password
or shows a login card when one is configured. Native sign-in posts the password
to `/api/auth`, which issues a session cookie and a token. The component pairs
the two WebSockets and passes the token when needed; do not put passwords in URLs.

The toolbar offers **View**, **Displays** when supported, **Keys**, **Clipboard**,
and **Clients**; secondary controls move into **More** on narrow screens.
Use **Trackpad** for relative pointer movement and **Direct** for absolute
pointer or negotiated digitizer input. Pinch to zoom, pan, or enable **Follow
cursor**. **Keyboard** opens the device keyboard and shortcut strip. The **ⓘ**
(**Stream info**) card reports the actual encoding, FPS, up/down bitrate and
cumulative traffic. **Clients** shows enabled VNC/RDP addresses and the RDP
TLS fingerprint. RDP requires an external client.

`--protocol vnc` (or `rfb`) uses `/vnc` for the browser instead. In RFB mode,
**Exact (Lossless)** omits the JPEG offer; **Auto**, **Balanced**, and **Fast**
offer Tight JPEG levels for eligible updates. The viewer reports the actual
RFB encoding from `frameInfo().encoding`, not the requested quality preset.
For native sharing, permissions and secure remote access, see the
[CLI quickstart](../docs/guides/quickstart.md) and [security policy](../SECURITY.md).

## Choose a layer

| Layer | Use it when |
|---|---|
| 1. `DesktopTransport` | You own the connection. Use `WebSocketTransport` or inject ordered `control` bytes, an optional reliable `picture` lane, and an optional best-effort `preview` lane. |
| 2. `DesktopViewer` + `desktop-worker.js` | You supply the canvas layout and controls. `DesktopViewer` moves Native Session decoding into a Worker by default; the Go WASM runtime handles the protocol and the Worker uses WebCodecs for supported video. |
| 3. `<go-desktop-viewer>` | You want a reusable Shadow DOM viewer with input, display controls, mobile gestures, login, and stream stats. Module import registers the element. |

For embedding, run `bash scripts/build-web.sh` from the repository root and
serve the matching files from `dist/web/`. The build also includes four
TypeScript declaration files. Keep `go-desktop-element.js`,
`desktop-viewer.js`, `desktop-worker.js`, `input.js`, `viewer.css`,
`go-desktop-browser.wasm`, and `wasm_exec.js` together, or explicitly set
`workerURL`, `wasmURL`, and `runtimeURL` in the connection options. The other
runtime files (`index.html` and `viewer.js`) are the standalone page and its
server discovery. No asset requires Internet access. Use a modern browser with
Web Workers, WebAssembly, and Canvas; video depends on browser WebCodecs support.

## Embed the component

The following connects to a same-origin passwordless Native Session on a trusted
loopback demo. The bare element does not discover CLI settings; use explicit
options, set its `clientInfo` from `/api/info`, or let the bundled page do it.

```html
<script type="module" src="/desktop/go-desktop-element.js"></script>
<go-desktop-viewer style="display:block;height:70vh"
  protocol="native" url="/session" preview-url="/session/preview"
  allow-plaintext view-only controls autoconnect>
</go-desktop-viewer>
```

`autoconnect` is opt-in for an embedded element. Otherwise, call
`await element.connect(options)` after it mounts. Use HTTPS/WSS in a deployment;
`allow-plaintext` is only for a trusted same-origin HTTP setup. `view-only`
limits the browser UI, not a hostile client: enforce server-side read-only
access with `--view-only` or your host's authorization policy.

### Customize the UI and login

```html
<style>
  #desktop { display: block; height: 65vh; --gd-accent: #397e72; --gd-radius: 10px; }
  #desktop::part(toolbar) { border-bottom: 2px solid var(--gd-accent); }
</style>
<go-desktop-viewer id="desktop" theme="auto" protocol="native" url="/session"
  controls="input,view,keys,stats,fullscreen" hide-controls="fullscreen">
  <span slot="toolbar-start">Lab desktop</span>
</go-desktop-viewer>
<script type="module">
  import "/desktop/go-desktop-element.js";
  const element = document.querySelector("#desktop");
  element.labels = { View: "Ansicht", Connected: "Verbunden" };
  element.shortcuts = [{ label: "Escape", keys: ["Escape"] }];
  element.onAuth = async password => {
    const result = await fetch("/api/auth", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ password }),
    });
    if (!result.ok) throw new Error("Desktop sign-in failed");
    return result.json(); // { token }; can also supply url and previewUrl
  };
  element.clientInfo = await fetch("/api/info").then(response => response.json());
  element.addEventListener("gd-stats", ({ detail }) => console.log(detail.encoding));
  if (!element.clientInfo.password_required) await element.connect();
</script>
```

- `theme="dark|light|auto"` selects the theme; `auto` follows the system.
  Override tokens such as `--gd-bg`, `--gd-surface`, `--gd-text`,
  `--gd-accent`, and `--gd-toolbar-height` on the element. Style exposed
  `::part(...)` names: `root`, `toolbar`, `canvas-stage`, `canvas`, `auth-card`,
  `stats-hud`, `keyboard-bar`, and `popover`.
- Slots: `toolbar-start` and `toolbar-end` add toolbar content; `overlay`
  adds content over the stage; `auth` replaces the default login card. A
  replacement form can listen for `gd-auth-required` and call
  `connect({ password })` or supply a host-issued `{ token }`.
- Omit `controls` to hide the built-in UI; use bare `controls` for the
  default toolbar or a comma-separated allowlist. `hide-controls` removes
  items from that set. Names: `input`, `displays`, `view`, `keys`, `clipboard`,
  `stats`, `clients`, `fullscreen`, `keyboard`, `touch`. These change UI, not
  permissions. Set `labels` as a partial map keyed by the default English
  text; `shortcuts` replaces the Keys menu with `{ label, keys }` entries.
- `onAuth(password)` can supply a token and replacement endpoints for Native
  Session. Without that hook, the element uses `clientInfo.auth_path` when
  available. RFB uses VNCAuth. The component emits bubbling, composed events:
  `gd-state`, `gd-stats`, `gd-displays`, `gd-clipboard`, `gd-extension`,
  `gd-error`, and `gd-auth-required`.
- `pause()` stops the connection; `resume()` reconnects using its options.
  Use `keepLastFrameOnDisconnect` to control whether the last frame stays
  visible. An injected transport needs `transportFactory` for resuming or
  reconnecting. `disconnect()` ends the connection; unmounting releases it.

## Bring your own transport

`DesktopTransport` is a TypeScript interface, not a JS constructor. Adapt
an already authenticated application connection; for example, map the reliable
lanes to mux streams and `preview` to a separate best-effort connection. The
host must implement the same [Session lane layout](../docs/guides/session-lanes.md).

Use `transportFactory(context)` to open a fresh transport after WASM is ready.
It can return a `DesktopTransport` or a `Promise<DesktopTransport>` and is
called again on reconnect or codec fallback. The context contains
`{ sessionVersion, abiVersion, protocol, lanes, signal }`: `lanes` lists the
requested lanes, and the returned transport declares its actual lanes. Honor
`signal` so in-flight setup can stop when the connection is stopped, replaced,
or fails. The viewer and element expose the read-only `sessionVersion` as soon
as WASM reports it. It is the local Native Session wire version, not a version
negotiated with the peer; it is `undefined` before initialization.

```js
// createAuthorizedDesktopMux() is the host's adapter, not a go-desktop API.
async function makeTransport(context) {
  const mux = await createAuthorizedDesktopMux(context);
  return {
    lanes: ["control", "picture", "preview"],
    send: (lane, bytes) => mux.send(lane, bytes),
    onData: handler => mux.onBytes(handler),       // handler(lane, Uint8Array)
    onClose: handler => mux.onLaneClosed(handler), // handler(reason?, lane?)
    close: () => mux.close(),
  };
}
await document.querySelector("go-desktop-viewer").connect({
  protocol: "native", transportFactory: makeTransport,
});
```

`control` is required. Advertise only lanes the peer provides. Preserve
ordered bytes on both reliable lanes and packet boundaries on preview. A
preview-only close reports `"preview"` so the main session can continue.
`WebSocketTransport` provides the same interface through `url`, `pictureUrl`,
and `previewUrl`; the CLI uses a single reliable connection plus optional
preview, not a separate `picture` endpoint. The viewer owns the injected
transport for one connection and closes it at teardown.

If you only need decoding and rendering, instantiate `new DesktopViewer({ canvas })`
from `desktop-viewer.js`, listen for `state` and `frame`, then
call `start()` with the same connection options. For Native Session pass
`allowTrustedNone: true` only after authorizing the transport; it is not an
authentication mechanism. Call `setInputEnabled(true)` explicitly if you want
local control and negotiated it with `enableInput: true`. Use `stop()` for a
restartable disconnect or `destroy()` when discarding the viewer. When
`getCapabilities().visualPause` is true, `setVisualPaused(true)` keeps the
connection and last picture. After `setVisualPaused(false)`, use the returned
resume ID to identify the next current picture (`frame`), or the confirmation
that the retained picture is already current (`visualconfirmed`).

Native Worker rendering defaults to `offscreenRender: true`: where supported,
the Worker draws directly to a transferred `OffscreenCanvas`. Set
`offscreenRender: false` in the start/connect options, or set the element's
`offscreenRender` property to `false` before connecting, to keep canvas drawing
on the main thread while still decoding in the Worker. Choose before the first
start; a canvas transfer cannot be undone. `wasmURL` accepts either raw `.wasm`
or `.wasm.gz`. HTTP `Content-Encoding: gzip` is handled by the browser; if the
fetched bytes are still gzip-compressed, the loader detects them and decompresses
them with `DecompressionStream` before instantiation.

## What the browser client can negotiate

| Feature | Use it |
|---|---|
| Exact and hybrid pictures | Lossless updates, region video, mixed raster, and exact recovery at rest. Video offers include H.264, H.265, AV1, VP8, and VP9, filtered by browser decoder support and peer capabilities. With no mutual video codec the session can still carry raster updates. |
| Independent raster preview | Provide a preview lane to show timely pictures while reliable updates catch up. The CLI pairs `/session` and `/session/preview` with a session ID; the element manages that pairing. |
| Picture controls | Use `dynamic-size` on the element or call `setOutputSize(percent, maxWidth?, maxHeight?)` to scale transmission, not the physical display. Native **Balanced**, **Smooth**, and **Sharp** select latency targets of 120, 60, and 0 ms; zero disables the early-lossy target. Use `setLatencyTarget()` to set it directly. |
| Displays and modes | `listDisplays()`, `switchDisplay()`, `displayModes()`, `setDisplayMode()`, and `resizeDesktop()` where the server and backend grant them. |
| Input | Keyboard, text, pointer, and wheel through the methods below. `getDigitizerInfo()`, `sendTouchFrame()`, and `sendPenEvent()` use negotiated touch or pen support. Use `digitizerMode: "mouse"` for explicit mouse compatibility. |
| Clipboard and extensions | `clipboard` opts in; `sendClipboardContent({ text, png })` handles Native Session text and PNG. Call `getExtensionFeatures()` and `callExtension(request, data?)` for negotiated file, accessibility/semantic, and virtual-output operations. The host must explicitly authorize those extensions. |
| Capture and statistics | `capturePNG()` returns a PNG `Blob` of the decoded framebuffer, without cursor or preview overlays. `getStats()` on the element (or `viewer.getStats()` at layer 2) gives encoding, FPS, bitrate, byte totals and frame dimensions. |

Use `getCapabilities()` after connection instead of assuming that every peer,
OS backend, or CLI configuration enables every feature. For example, the
browser API can request file and semantic operations, but the built-in CLI
server does not grant them. See [codec negotiation](multicodec.md) for the
low-level visual pipeline and [digitizer input](../docs/guides/digitizer.md)
for coordinate and authorization rules.

### Send input directly

Both `DesktopViewer` and `<go-desktop-viewer>` expose these methods. Input
must be enabled locally and allowed by the session. A `true` return means the
viewer accepted the input for sending, not that the remote app handled it.

- `sendKey(keyOrKeysym: string | number, down: boolean)` sends one press or
  release for a DOM key name or numeric X11 keysym.
- `sendPhysicalKey(hidUsage: number, down: boolean)` sends a physical USB HID
  keyboard usage (page 7), independent of the key's text. It requires negotiated
  physical-key support.
- `typeText(text: string)` sends text through the negotiated text-input path,
  not through the clipboard.
- `sendPointer(x, y, buttons?, wheel?)` sends framebuffer pixel coordinates
  and an RFB button mask (`1` left, `2` middle, `4` right; default `0`). The
  optional wheel argument sends one pulse: `8` up, `16` down, `32` left,
  `64` right. If `buttons` is omitted for a wheel pulse, the viewer preserves
  the currently held buttons.

On `DesktopViewer`, `await viewer.setClipboardContent({ text, png })` waits for
an opted-in Native Session peer to accept the clipboard. The promise rejects
on errors and disconnects. The existing `sendClipboardContent` still reports
queue acceptance only.

### Use the low-level WASM client

`await viewer.getWasmClientAPI(options?)` (also available on a mounted element)
returns a read-only `DesktopWasmClientAPI` with the client-side WASM exports
on the calling thread, separate from the viewer's Worker. Optional parameters
are `{ wasmURL, runtimeURL, api }`. Raw session handles created through this
API are independent of the viewer's connection; register `onChange(handle, fn)`
to schedule the transport pump and call `close(handle)` when done.

TypeScript declarations: [element, properties and events](go-desktop-element.d.ts),
[viewer and transport](desktop-viewer.d.ts), [input binding](input.d.ts),
and [low-level Go WASM ABI](go-desktop.d.ts).
The declarations are source files and are not needed by the embedded runtime.

### Input and statistics in a custom UI

Use `bindPointer: false` when constructing a `DesktopViewer` whose host owns input.
Import `bindDesktopInput` from `./input.js` to bind a surface, keyboard target and
optional IME field without mounting the web component. Supply `getViewport()`
with the framebuffer size, surface size, scale and image origin relative to the
surface; pass an `AbortSignal` to release input and remove listeners on unmount.

`getStats()` reads the latest counters. Call `setStatsEnabled(true)` on a custom
viewer to sample rates once per second. The web component manages sampling when
Stream info is open. `DesktopError` and the `gd-error` event detail carry
`code` and `message`; use `code` for decisions and `message` for display.
`videoDecodeTimeoutMs` (component attribute `video-decode-timeout`) defaults to
`5000` and controls how long the viewer waits for decoder output before falling
back to the non-video stream. `worker: false` and injected WASM APIs use the
main-thread renderer with the same event-driven WASM notifications.
