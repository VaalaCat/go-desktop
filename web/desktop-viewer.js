import { keysym, bindCanvasInput } from "./input.js";
// Framework-independent exact RFB / native Session canvas viewer.
// Import the module without starting a connection; every start is explicit.
let runtimePromise;
let runtimeFailure;
const localAsset = name => new URL(name, import.meta.url);
const integer = (n, min, max) => Number.isSafeInteger(n) && n >= min && n <= max;
const abortError = () => new DesktopError("aborted", "Viewer stopped");

export class DesktopError extends Error {
  constructor(code, message) { super(message); this.name = "DesktopError"; this.code = typeof code === "string" && code.trim() ? code : "failed"; }
}
export const desktopError = (error, code = "failed", message = "Desktop operation failed") =>
  error instanceof DesktopError ? error : new DesktopError(typeof error?.code === "string" && error.code.trim() ? error.code : error?.name === "AbortError" ? "aborted" : code,
    error?.message ?? (typeof error === "string" ? error : message));

/** Load one shared Go/WASM runtime. The matching wasm_exec.js is local. */
export async function loadGoDesktop(options = {}) {
  const { wasmURL = localAsset("./go-desktop-browser.wasm"), runtimeURL = localAsset("./wasm_exec.js") } = options ?? {};
  if (runtimeFailure) return Promise.reject(runtimeFailure);
  if (globalThis.GoDesktop?.abiVersion === 1) return Promise.resolve(globalThis.GoDesktop);
  if (runtimePromise) return runtimePromise;
  runtimePromise = (async () => {
    if (typeof globalThis.Go !== "function") {
      if (typeof document === "undefined") await import(runtimeURL.toString());
      else await new Promise((resolve, reject) => {
        const script = document.createElement("script");
        script.src = runtimeURL;
        script.onload = resolve;
        script.onerror = () => { script.remove(); reject(new DesktopError("wasm-load-failed", "Cannot load Go WASM runtime")); };
        document.head.append(script);
      });
    }
    const go = new globalThis.Go();
    const response = await fetch(wasmURL, { credentials: "same-origin" });
    if (!response.ok) throw new DesktopError("wasm-load-failed", "Cannot load browser WASM (" + response.status + ")");
    // fetch 已处理 Content-Encoding；检查实际字节，也支持原样托管的 gzip。
    let bytes = await response.arrayBuffer();
    const magic = new Uint8Array(bytes, 0, Math.min(bytes.byteLength, 2));
    if (magic[0] === 0x1f && magic[1] === 0x8b) {
      if (typeof DecompressionStream !== "function") throw new DesktopError("unsupported", "Gzip WASM requires DecompressionStream");
      bytes = await new Response(new Blob([bytes]).stream().pipeThrough(new DecompressionStream("gzip"))).arrayBuffer();
    }
    const result = await WebAssembly.instantiate(bytes, go.importObject);
    await new Promise((resolve, reject) => {
      const previous = globalThis.__goDesktopReady;
      const ready = () => { globalThis.__goDesktopReady = previous; resolve(); };
      globalThis.__goDesktopReady = ready;
      const ended = error => {
        runtimeFailure = desktopError(error, "wasm-runtime-exited", "Go WASM runtime exited");
        if (globalThis.__goDesktopReady === ready) globalThis.__goDesktopReady = previous;
        reject(runtimeFailure);
      };
      void go.run(result.instance).then(() => ended(), ended);
    });
    if (globalThis.GoDesktop?.abiVersion !== 1) throw new DesktopError("unsupported", "Unsupported go-desktop WASM ABI");
    return globalThis.GoDesktop;
  })().catch(error => { runtimePromise = undefined; throw desktopError(error, "wasm-load-failed"); });
  return runtimePromise;
}

// 浏览器客户端底层 ABI；原始句柄与 Viewer 的连接相互独立。
const wasmClientExports = [
  "abiVersion", "sessionVersion", "onChange", "createClient", "createClientWithOptions", "createClientWithPassword",
  "createNativeClient", "createNativeVideoClient", "createNativeVideoClientWithCodecs", "createNativeHybridClientWithCodecs",
  "createNativeRegionClientWithCodecs", "createNativeExtendedClient", "createNativeLaneClient", "createNativeHybridClient",
  "createNativeRegionClient", "nativeLaneState", "feedNativeLane", "drainNativeLane", "endNativeLane", "desktopCapabilities", "nextVisual", "reportNativePresentation",
  "listDisplays", "displayModes", "setDisplayMode", "switchDisplay", "resizeDesktop", "setOutputSize", "setPictureLatency", "setColorDepth", "setVisualPaused",
  "takeOperationError", "nativeExtensionFeatures", "beginNativeExtension", "takeNativeExtension", "sendPhysicalKey", "typeText",
  "nativeDigitizer", "sendTouchFrame", "sendPenEvent", "sendClipboardContent", "setClipboardContent", "nativeClipboardSnapshot", "cursorInfo", "copyCursorSnapshot",
  "clipboardSnapshot", "close", "endInput", "status", "feed", "drain", "frameInfo", "copyFrame", "copyFrameSnapshot", "copyFrameDelta",
  "sendKey", "sendPointer", "sendClipboard", "sendScroll",
];
// 只有同一设备、几何和按键状态下的连续移动可以相互替代。
function digitizerMoveKey({ frame, pen, kind, id, phase, width, height, eraser, barrel, buttons }) {
  if (frame) {
    if (!frame.Contacts?.length || !frame.Contacts.every(contact => contact.Phase === 2)) return;
    const { Generation, Revision, Size } = frame.Geometry;
    return "touch:" + JSON.stringify([Generation, Revision, Size.X, Size.Y, frame.Contacts.map(contact => contact.ID).sort((a, b) => a - b)]);
  }
  if (pen) {
    if (pen.Phase !== 2 && pen.Phase !== 5) return;
    const { Generation, Revision, Size } = pen.Geometry;
    return JSON.stringify(["pen", Generation, Revision, Size.X, Size.Y, pen.ID, pen.Phase, !!pen.Eraser, !!pen.Barrel]);
  }
  if (phase === 2 || (kind === "pen" && phase === 5)) {
    if (kind !== "pen") return `touch:browser:${id}:${width}:${height}`;
    return JSON.stringify(["browser-pen", id, phase, width, height, !!eraser, !!barrel, buttons ?? 0]);
  }
}
const transportLanes = ({ pictureUrl, previewUrl }, protocol) =>
  ["control", ...(protocol === "native" && pictureUrl ? ["picture"] : []), ...(protocol === "native" && previewUrl ? ["preview"] : [])];

const littleEndian = new Uint8Array(new Uint32Array([1]).buffer)[0] === 1;

function websocketURL(value, allowCrossOrigin, allowSameOriginPlaintext) {
  let url;
  try { url = new URL(value ?? "/vnc", location.href); }
  catch (error) { throw desktopError(error, "invalid-argument"); }
  if (url.protocol === "http:") url.protocol = "ws:";
  if (url.protocol === "https:") url.protocol = "wss:";
  if (!["ws:", "wss:"].includes(url.protocol) || url.username || url.password || url.hash)
    throw new DesktopError("invalid-argument", "Invalid WebSocket endpoint (no URL credentials)");
  if (location.protocol === "https:" && url.protocol !== "wss:") throw new DesktopError("security-policy", "HTTPS requires WSS");
  const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
  const origin = new URL(url);
  origin.protocol = url.protocol === "wss:" ? "https:" : "http:";
  if (url.protocol === "ws:" && !loopback && !(allowSameOriginPlaintext && origin.origin === location.origin))
    throw new DesktopError("security-policy", "Nonlocal desktop endpoints require WSS");
  if (!allowCrossOrigin && origin.origin !== location.origin) throw new DesktopError("security-policy", "Cross-origin endpoint requires explicit opt-in");
  return url.href;
}

// 使用独立 WebSocket 传送各个 lane；每条预览消息对应一个 datagram。
export class WebSocketTransport {
  #sockets = new Map(); #pending = new Map(); #closed = false; #reason; #read; #open; #close; #limit;
  constructor({ url = "/vnc", pictureUrl, previewUrl, token, allowCrossOrigin = false,
                allowPlaintext = true, maxBufferedBytes = 512 * 1024, socketFactory = address => new WebSocket(address) } = {}) {
    // 1. 建立可靠主路和可选的独立画面、预览路。
    this.#limit = maxBufferedBytes;
    const endpoints = Object.entries({ control: url, picture: pictureUrl, preview: previewUrl }).filter(([, path]) => path);
    this.lanes = Object.freeze(endpoints.map(([lane]) => lane));
    try {
      for (const [lane, path] of endpoints) {
        const address = new URL(websocketURL(path, allowCrossOrigin, allowPlaintext));
        if (token) address.searchParams.set("token", token);
        const socket = socketFactory(address.href);
        this.#sockets.set(lane, socket);
        socket.binaryType = "arraybuffer";
        this.#pending.set(lane, []);
        socket.onopen = () => {
          for (const data of this.#pending.get(lane).splice(0)) this.send(lane, data);
          this.#open?.(lane);
        };
        socket.onmessage = ({ data }) => {
          if (data instanceof ArrayBuffer) this.#read?.(lane, new Uint8Array(data));
          else this.close("Expected binary WebSocket data");
        };
        socket.onerror = () => { if (lane !== "preview") this.close("WebSocket connection failed"); };
        socket.onclose = () => {
          if (lane === "preview") { this.#sockets.delete(lane); this.#close?.(undefined, lane); return; }
          this.close();
        };
      }
    } catch (error) { this.close(); throw desktopError(error, "transport-failed"); }
  }
  // 返回已打开的 WebSocket 还能接收多少发送字节。
  availableSendBytes(lane) {
    const socket = this.#sockets.get(lane);
    return socket?.readyState === 1 ? Math.max(0, this.#limit - socket.bufferedAmount) : 0;
  }
  isOpen(lane) { return this.#sockets.get(lane)?.readyState === 1; }
  onOpen(handler) { this.#open = handler; }
  send(lane, data) {
    const socket = this.#sockets.get(lane);
    if (this.#closed || (!socket && lane === "preview")) return;
    if (!socket) throw new DesktopError("invalid-argument", `Unknown transport lane: ${lane}`);
    if (socket.readyState === 0) {
      if (lane === "preview") return;
      const queue = this.#pending.get(lane);
      if (queue.length >= Math.ceil(this.#limit / 65536)) throw new DesktopError("backpressure", "WebSocket send queue is full");
      queue.push(data.slice());
    } else if (socket.readyState === 1) {
      if (socket.bufferedAmount + data.length > this.#limit) {
        if (lane === "preview") return;
        throw new DesktopError("backpressure", "WebSocket send queue is full");
      }
      try { socket.send(data); } catch (error) { throw desktopError(error, "transport-failed"); }
    }
  }
  onData(handler) { this.#read = handler; }
  onClose(handler) { this.#close = handler; if (this.#closed) handler(this.#reason); }
  // 结束小图的独立连接，不通知主流断开。
  closePreview() {
    const socket = this.#sockets.get("preview");
    if (!socket) return;
    this.#sockets.delete("preview");
    this.#pending.delete("preview");
    socket.onopen = socket.onmessage = socket.onerror = socket.onclose = null;
    socket.close();
  }
  close(reason) {
    if (this.#closed) return;
    this.#closed = true; this.#reason = reason;
    for (const socket of this.#sockets.values()) {
      socket.onopen = socket.onmessage = socket.onerror = socket.onclose = null;
      socket.close();
    }
    this.#sockets.clear(); this.#pending.clear();
    this.#close?.(reason);
  }
}

function rgbaCopy(pixels, image, stride) {
  const width = image.width, height = image.height;
  if (littleEndian && stride === width * 4) {
    const src = new Uint32Array(pixels.buffer, pixels.byteOffset, width * height);
    const dst = new Uint32Array(image.data.buffer, image.data.byteOffset, src.length);
    for (let i = 0; i < src.length; i++) {
      const p = src[i];
      dst[i] = (0xff000000 | (p & 0xff00) | ((p & 0xff) << 16) | ((p >>> 16) & 0xff)) >>> 0;
    }
    return;
  }
  for (let y = 0; y < height; y++) for (let x = 0; x < width; x++) {
    const i = y * stride + x * 4, j = (y * width + x) * 4;
    image.data[j] = pixels[i + 2]; image.data[j + 1] = pixels[i + 1];
    image.data[j + 2] = pixels[i]; image.data[j + 3] = 255;
  }
}


// Native digitizer input has no implicit mouse fallback. One geometry query
// binds each contact group to a frame the host actually rendered. Pending
// events share the ordinary input queue, so keyboard and touch/pen phases
// cannot reorder while the asynchronous mapping is fetched.
const nativeTouchFlag = 2 ** 48, nativePenFlag = 2 ** 49;
const hasFeature = (features, bit) => Number.isSafeInteger(features) && Math.floor(features / bit) % 2 === 1;
const maxPendingInput = 1024;
const terminalContact = phase => phase === 3 || phase === 4 || phase === 6;
const validToken = value => typeof value === "string" && /^(0|[1-9][0-9]{0,19})$/.test(value) && BigInt(value) <= 18446744073709551615n;

class ViewerDigitizer {
  constructor(run, { rendered, current, report, fail, schedule, capture, releaseCapture, immediateAccepted }) {
    Object.assign(this, { run, rendered, current, report, fail, schedule, capture, releaseCapture, immediateAccepted });
    this.bindings = new Set();
    this.binding = null;
    this.nextID = 0;
    this.touch = this.pen = false;
    this.penHover = null; // observed capability, not a fabricated hover
    this.hasSent = false;
    this.reported = new Set();
  }
  negotiate() {
    const a = this.run.api, id = this.run.id;
    // The mask is a JS safe integer; bitwise operators truncate at 32 bits.
    const features = typeof a.desktopCapabilities === "function" ? a.desktopCapabilities(id) : 0;
    this.nativeCoordinates = hasFeature(features, 2**39);
    const query = typeof a.nativeDigitizer === "function";
    this.touch = query && hasFeature(features, nativeTouchFlag) && typeof a.sendTouchFrame === "function";
    this.pen = query && hasFeature(features, nativePenFlag) && typeof a.sendPenEvent === "function";
  }
  supported(kind) { return kind === "touch" ? this.touch : this.pen; }
  unavailable(kind) {
    if (this.reported.has(kind)) return;
    this.reported.add(kind);
    this.report("Native "+kind+" input unavailable; choose digitizerMode: 'mouse' explicitly for compatibility");
  }
  begin() {
    const { width, height, sequence } = this.rendered();
    if (!integer(sequence, 1, Number.MAX_SAFE_INTEGER) || !width || !height) return null;
    const b = { sequence, width, height, info: null, local: new Map(), remote: new Map(), peakTouches: 0, abandoned: false };
    this.bindings.add(b); this.binding = b;
    // Start without waiting; the normal transport pump keeps draining.
    Promise.resolve().then(() => {
      if (!this.current() || b.abandoned) return null;
      return this.run.api.nativeDigitizer(this.run.id, String(sequence));
    }).then(info => {
      if (!this.current() || b.abandoned) return;
      const g = info?.Geometry, c = info?.Capabilities, size = this.rendered();
      if (!g || !validToken(g.Generation) || g.Generation === "0" || !validToken(g.Revision) ||
          !integer(g.Size?.X,1,65535) || !integer(g.Size?.Y,1,65535) ||
          !this.nativeCoordinates && (g.Size.X !== width || g.Size.Y !== height || size.width !== width || size.height !== height) ||
          !c || !integer(c.MaxTouches, 0, 256) || typeof c.Pen !== "boolean")
        throw new DesktopError("digitizer-stale", "Digitizer mapping is stale or invalid");
      // If a permission/target changes while the query is in flight, do not
      // dispatch a partially admitted gesture. No phase has been submitted yet.
      const records = this.run.pendingInputs.filter(entry => entry[2]?.binding === b).map(entry => entry[2]);
      if (b.peakTouches > c.MaxTouches ||
          records.some(v => v.kind === "pen" && !c.Pen))
        throw new DesktopError("unsupported", "Remote digitizer does not support this gesture");
      b.info = { Geometry: { Generation:g.Generation, Revision:g.Revision, Size:{ X:g.Size.X, Y:g.Size.Y } }, Capabilities:{ ...c } };
      if (c.Pen) this.penHover=!!c.PenHover;
      if (!c.PenHover) {
        // A backend may inject contact without hovering. Drop only the
        // optional unsent hover/leave phases, not the following pen Down.
        this.run.pendingInputs = this.run.pendingInputs.filter(entry => !(entry[2]?.binding === b && entry[2].kind === "pen" && (entry[2].phase === 5 || entry[2].phase === 6)));
        for (const [id,p] of b.local) if (p.kind === "pen" && !p.down) b.local.delete(id);
        if (!b.local.size && this.binding === b) this.binding = null;
      }
      for (const entry of this.run.pendingInputs) {
        if (entry[2]?.binding === b && !entry[0]) this.encodeEntry(entry);
      }
      this.schedule();
      this.retire(b);
    }).catch(error => {
      if (!this.current() || b.abandoned) return;
      this.abandon(b);
      this.report(desktopError(error));
    });
    return b;
  }
  retire(b) {
    if (b.local.size || b.remote.size || this.run.pendingInputs.some(entry => entry[2]?.binding === b)) return;
    b.abandoned = true;
    this.bindings.delete(b);
    if (this.binding === b) this.binding = null;
  }
  abandon(b) {
    b.abandoned = true;
    this.run.pendingInputs = this.run.pendingInputs.filter(entry => entry[2]?.binding !== b);
    const ids = [...b.local.keys()];
    b.local.clear();
    for (const id of ids) this.releaseCapture(id);
    this.bindings.delete(b);
    if (this.binding === b) this.binding = null;
    this.schedule();
  }
  // Each entry is a concrete ordered phase. Geometry is supplied exactly
  // once; -3 is the only retryable (definitely unaccepted) queue result.
  encodeEntry(entry) {
    const r = entry[2], { Geometry, Capabilities:c } = r.binding.info;
    const {x, y, width, height} = r.position;
    const Position = this.nativeCoordinates ? {
      X:Math.floor((x+0.5) * Geometry.Size.X / width),
      Y:Math.floor((y+0.5) * Geometry.Size.Y / height),
    } : { X:x, Y:y };
    const data = { ID:r.id, Phase:r.phase, Position };
    const pressure = r.kind === "touch" ? c.TouchPressure && this.run.forwardTouchPressure : c.PenPressure;
    if (pressure && Number.isFinite(r.pressure) && r.pressure >= 0 && r.pressure <= 1) {
      data.HasPressure = true; data.Pressure = terminalContact(r.phase) ? 0 : Math.round(r.pressure * 65535);
    }
    if (r.kind === "pen") {
      if (c.PenTilt && integer(r.tiltX,-90,90) && integer(r.tiltY,-90,90)) {
        data.HasTilt = true; data.TiltX = r.tiltX; data.TiltY = r.tiltY;
      }
      data.Eraser = r.eraser; data.Barrel = r.barrel;
      entry[0] = "sendPenEvent";
      entry[1] = [JSON.stringify({ Geometry, ...data })];
    } else {
      entry[0] = "sendTouchFrame";
      entry[1] = [JSON.stringify({ Geometry, Contacts:[data] })];
    }
  }
  queue(b, p, phase, position = p.position) {
    if (!this.current() || b.abandoned) return false;
    const record = { ...p, position:{ ...position }, binding:b, phase };
    const entry = [null, null, record];
    if (b.info) this.encodeEntry(entry);
    const queue = this.run.pendingInputs;
    if (phase === 2 || phase === 5) {
      for (let i = queue.length - 1; i >= 0; i--) {
        const prior = queue[i][2];
        if (prior?.binding === b && prior.id === p.id && prior.phase === phase &&
            prior.eraser === p.eraser && prior.barrel === p.barrel && prior.buttons === p.buttons) {
          queue.splice(i, 1);
          queue.push(entry);
          return true;
        }
        if (p.kind !== "touch" || prior?.binding !== b || prior.kind !== "touch" || prior.phase !== 2) break;
      }
    }
    if (this.run.pendingInputs.length >= maxPendingInput) {
      this.fail("Digitizer input queue exceeded its limit; session closed for safety");
      return false;
    }
    if (entry[0] && !this.run.pendingInputs.length) {
      let result;
      try { result = this.run.api[entry[0]](this.run.id,...entry[1]); }
      catch { result = -1; }
      if (result === 0) {
        this.accepted(record); this.immediateAccepted(); this.schedule(); return true;
      }
      if (result !== -3) { this.fail("Native digitizer event rejected; session closed for safety"); return false; }
    }
    this.run.pendingInputs.push(entry);
    this.schedule();
    return true;
  }
  accepted(record) {
    const b = record.binding;
    this.hasSent = true;
    // Pen Up may remain hovering. Non-hover pen injectors end the tool at Up.
    if (record.phase === 4 || record.phase === 6 || record.phase === 3 && (record.kind === "touch" || !b.info.Capabilities.PenHover))
      b.remote.delete(record.pointerId);
    else b.remote.set(record.pointerId, record);
    this.retire(b);
  }
  find(id) {
    for (const b of this.bindings) if (b.local.has(id)) return b;
    return null;
  }
  update(p, event, position) {
    Object.assign(p, { position:{...position}, pressure:event.pressure, tiltX:event.tiltX, tiltY:event.tiltY, buttons:event.buttons,
      eraser:event.button === 5 || !!(event.buttons & 32), barrel:!!(event.buttons & 2) });
  }
  dispatch(event, action, position) {
    const known=this.find(event.pointerId);
    const kind = ["touch","pen"].includes(event.pointerType) ? event.pointerType : known?.local.get(event.pointerId)?.kind;
    if (action === "cancel") { this.cancel(event.pointerId); return; }
    if (!kind || !this.supported(kind)) { if (kind && action === "down") this.unavailable(kind); return; }
    const id = event.pointerId;
    let b = this.find(id), p = b?.local.get(id);
    if (action === "leave") {
      if (kind === "pen" && p && !p.down) {
        b.local.delete(id);
        if (!b.info || b.info.Capabilities.PenHover) this.queue(b,p,6);
        if (!b.local.size && this.binding === b) this.binding = null;
        this.retire(b);
      }
      return;
    }
    if (!position) return;
    if (action === "down" || (kind === "pen" && action === "move" && !p && !(event.buttons & 1) && this.penHover !== false)) {
      if (p?.down || (p && kind !== "pen")) return;
      const created = !p;
      if (!b) b = this.binding ?? this.begin();
      if (!b) return;
      if (created) {
        if (kind === "pen" && [...b.local.values()].some(v => v.kind === "pen")) return;
        const count = [...b.local.values()].filter(v => v.kind === "touch").length;
        if (kind === "touch" && count >= (b.info?.Capabilities.MaxTouches ?? 256)) { this.report("Remote touch contact limit reached"); return; }
        if (this.nextID >= 0xffffffff) { this.fail("Digitizer contact ID limit exceeded"); return; }
        p = { pointerId:id, id:++this.nextID, kind, down:false };
        b.local.set(id,p);
        if (kind === "touch") b.peakTouches = Math.max(b.peakTouches,count+1);
      }
      this.update(p,event,position);
      if (action === "down") {
        p.down = true;
        this.capture(id);
        this.queue(b,p,1);
      } else {
        // Pen-only hover is optional. Once a backend is known not to support
        // hover, retain no phantom tool; its next Down can start a gesture.
        if (!b.info || b.info.Capabilities.PenHover) this.queue(b,p,5);
        else { b.local.delete(id); this.retire(b); }
      }
      return;
    }
    if (!p || p.kind !== kind) return;
    if (action === "move") {
      this.update(p,event,position);
      if (kind === "pen" && !p.down) {
        if (!b.info || b.info.Capabilities.PenHover) this.queue(b,p,5);
      } else if (p.down) this.queue(b,p,2);
      return;
    }
    if (action !== "up" || !p.down) return;
    // Native terminal phases use the last injected position. Preserve a
    // changed final position with Move before Up.
    const changed = p.position.x !== position.x || p.position.y !== position.y || p.position.width !== position.width || p.position.height !== position.height;
    this.update(p,event,position);
    if (changed) this.queue(b,p,2);
    p.down = false;
    this.queue(b,p,3);
    if (kind === "touch" || b.info && !b.info.Capabilities.PenHover) b.local.delete(id);
    if (!b.local.size && this.binding === b) this.binding = null;
    this.releaseCapture(id);
    this.retire(b);
  }
  cancel(id) {
    const b = this.find(id);
    if (!b) return;
    b.local.delete(id);
    // Never send a delayed Down after cancellation. If host queue already
    // accepted a phase, release exactly that contact with its existing token.
    this.run.pendingInputs = this.run.pendingInputs.filter(entry => !(entry[2]?.binding === b && entry[2].pointerId === id));
    const prior = b.remote.get(id);
    if (prior) this.queue(b,prior,4);
    if (!b.local.size && this.binding === b) this.binding = null;
    this.releaseCapture(id);
    this.retire(b);
  }
  releaseAll() {
    for (const b of [...this.bindings]) {
      this.run.pendingInputs = this.run.pendingInputs.filter(entry => entry[2]?.binding !== b);
      const ids = [...b.local.keys()];
      b.local.clear();
      for (const id of ids) this.releaseCapture(id);
      for (const prior of b.remote.values()) if (!this.queue(b,prior,4)) return false;
      this.retire(b);
    }
    this.binding = null;
    return true;
  }
}

/**
 * Embed with two same-sized canvases (cursor optional) and own the surrounding UI.
 * State/events are local; no automatic clipboard, network, login, or input.
 */
export class DesktopViewer extends EventTarget {
  #canvas; #cursor; #preview; #ctx; #cursorCtx; #shape; #shapeCtx;
  #worker; #sessionVersion; #runtimeOptions; #generation = 0; #offscreen = false; #offscreenPreview = false;
  #statsEnabled = false;
  #captureID = 0; #captures = new Map();
  #run = null; #destroyed = false; #listeners = new AbortController();
  #canvasListeners = new AbortController(); #bindPointer;
  #heldKeys = new Set(); #heldPhysicalKeys = new Set();
  #input = false; #touchAction; #keys = new Map(); #capturePointer = { id: null }; #lastPosition = { x: 0, y: 0, mask: 0, width: 0, height: 0 };
  #state = { phase: "idle", error: null, inputEnabled: false, digitizerMode: "mouse", nativeTouch: false, nativePen: false };
  #stats = { width: 0, height: 0, sequence: 0, receivedBytes: 0, sentBytes: 0, inputEvents: 0, pixelBytes: 0, pixelRects: 0, fullFrames: 0 };

  constructor(options) {
    super();
    const { canvas, cursorCanvas = null, previewCanvas = null, bindPointer = true } = options ?? {};
    if (!(canvas instanceof HTMLCanvasElement) || (cursorCanvas !== null && !(cursorCanvas instanceof HTMLCanvasElement)) || cursorCanvas === canvas)
      throw new DesktopError("invalid-argument", "Provide a framebuffer canvas and optional separate cursor canvas");
    this.#canvas = canvas; this.#cursor = cursorCanvas; this.#preview = previewCanvas;
    this.#cursorCtx = cursorCanvas?.getContext("2d") ?? null;
    if (cursorCanvas && !this.#cursorCtx) throw new DesktopError("unsupported", "Canvas2D is unavailable");
    this.#shape = document.createElement("canvas"); this.#shapeCtx = this.#shape.getContext("2d");
    canvas.tabIndex = 0;
    this.#bindPointer = bindPointer;
    this.#attachInput();
    const signal = this.#listeners.signal;
    window.addEventListener("blur", () => this.#releaseInputs(), { signal });
    document.addEventListener("visibilitychange", () => { if (document.hidden) this.#releaseInputs(); }, { signal });
    window.addEventListener("pagehide", () => this.stop(), { signal });
  }
  get sessionVersion() { return this.#sessionVersion; }
  async getStatus() {
    const run = this.#run;
    if (run?.worker && run.started) return this.#workerRequest(run, { kind: "status" });
    try { return run?.id ? run.api.status(run.id) : null; }
    catch (error) { throw desktopError(error); }
  }

  /** Obtain the client-only ABI in this thread; callers own any raw session handles. */
  async getWasmClientAPI(options = this.#runtimeOptions) {
    const api = options?.api ?? await loadGoDesktop(options);
    return Object.freeze(Object.fromEntries(wasmClientExports.map(name => [name, api[name]])));
  }
  get state() { return { ...this.#state }; }
  getStats() { return { protocol: this.#run?.protocol ?? "rfb", encoding: "Unavailable", videoMode: "none",
    quality: this.#run?.quality ?? "auto", frames: 0, fps: 0, downloadBps: 0, uploadBps: 0,
    outputWidth: this.#stats.width, outputHeight: this.#stats.height,
    zoom: 1, inputMode: this.#input ? "control" : "read-only", touchMode: "direct", ...this.#stats }; }
  #emit(type, detail) { this.dispatchEvent(new CustomEvent(type, { detail })); }
  #phase(phase, error = null) {
    this.#state = { phase, error, inputEnabled: this.#input, digitizerMode:this.#run?.digitizerMode ?? this.#state.digitizerMode,
      nativeTouch:!!this.#run?.digitizer?.touch || hasFeature(this.capabilities, 2 ** 48), nativePen:!!this.#run?.digitizer?.pen || hasFeature(this.capabilities, 2 ** 49) };
    this.#emit("state", this.state);
  }
  #reportOperation(error) {
    const { code, message } = desktopError(error);
    if (code === "cursor-unavailable") console.debug(message);
    else this.#emit("operationerror", { code, message });
  }
  setStatsEnabled(enabled) {
    this.#statsEnabled = Boolean(enabled);
    if (this.#run?.ready) this.#configureSampling(this.#run);
  }
  #configureSampling(run) {
    clearInterval(run.sampleTimer);
    run.sampleTimer = undefined;
    if (!this.#statsEnabled) return;
    this.#beginSampling(run);
    run.sampleTimer = setInterval(() => this.#sample(run), 1000);
  }
  #emitStats() { this.#emit("stats", this.getStats()); }
  #beginSampling(run) {
    const { frames = 0, receivedBytes, sentBytes } = this.#stats;
    run.sample = { at: performance.now(), frames, receivedBytes, sentBytes };
  }
  #sample(run) {
    const now = performance.now();
    const stats = this.#stats;
    const elapsed = (now - run.sample.at) / 1000;
    if (elapsed < 1) return;
    stats.fps = ((stats.frames ?? 0) - run.sample.frames) / elapsed;
    stats.downloadBps = 8 * (stats.receivedBytes - run.sample.receivedBytes) / elapsed;
    stats.uploadBps = 8 * (stats.sentBytes - run.sample.sentBytes) / elapsed;
    run.sample = { at: now, frames: stats.frames ?? 0, receivedBytes: stats.receivedBytes, sentBytes: stats.sentBytes };
    this.#emitStats();
  }
  #clearView() {
    if (this.#offscreen) this.#worker.postMessage({ kind: "clear" });
    else this.#canvas.width = this.#canvas.height = 1;
    if (this.#cursor) this.#cursor.width = this.#cursor.height = 1;
    if (this.#preview && !this.#offscreenPreview) this.#preview.width = this.#preview.height = 1;
    this.#stats = { width: 0, height: 0, sequence: 0, receivedBytes: 0, sentBytes: 0, inputEvents: 0, pixelBytes: 0, pixelRects: 0, fullFrames: 0 };
    this.#emitStats();
  }

  /**
   * Start a fresh session; resolves when the protocol handshake is ready.
   * RFB requires password or explicit allowTrustedNone. Native Session always
   * requires explicit trust and never uses the VNC password protocol.
   */
  async start(options = {}) {
    try { await this.#start(options); }
    catch (error) { throw desktopError(error); }
  }

  async #start(options) {
    if (!options || typeof options !== "object") throw new DesktopError("invalid-argument", "Invalid viewer options");
    if (this.#destroyed) throw new DesktopError("closed", "Viewer has been destroyed");
    if (this.#run) this.#run.replacingPicture = !!options.keepPicture;
    this.stop();
    if (!options.keepPicture) this.#clearView();
    else Object.assign(this.#stats, { frames: 0, receivedBytes: 0, sentBytes: 0, fps: 0, downloadBps: 0, uploadBps: 0 });
    const { api = null, url, password = "", allowTrustedNone = false,
      protocol = "rfb", clipboard = false, continuousUpdates = true,
      digitizerMode = protocol === "native" ? "native" : "mouse", forwardTouchPressure = false,
      capacity = 256 * 1024, maxPixels = 3840 * 2160,
      maxQueuedBytes = 8 * 1024 * 1024, maxBufferedBytes = 512 * 1024,
      timeoutMs = 15000, allowCrossOrigin = false, allowSameOriginPlaintext = false,
      socketFactory = href => new WebSocket(href), wasmURL, runtimeURL } = options;
    if (!["rfb", "native"].includes(protocol) || !["native","mouse"].includes(digitizerMode) || typeof forwardTouchPressure !== "boolean" || !integer(capacity, 1, 16 << 20) ||
        !integer(maxPixels, 1, 16 << 20) || !integer(maxQueuedBytes, 65536, 64 << 20) ||
        !integer(maxBufferedBytes, 65536, 16 << 20) || !integer(timeoutMs, 100, 120000))
      throw new DesktopError("invalid-argument", "Invalid viewer options");
    if (protocol === "native" && (!allowTrustedNone || password))
      throw new DesktopError("invalid-argument", "Native Session requires an explicitly trusted stream (no VNC password)");
    if (protocol === "rfb" && !password && !allowTrustedNone)
      throw new DesktopError("invalid-argument", "Enter a VNC password, or explicitly allow a local trusted demo");
    if (password && (typeof password !== "string" || new TextEncoder().encode(password).length > 8 || password.includes("\0")))
      throw new DesktopError("invalid-argument", "VNC password must be 1–8 non-NUL bytes");
    const { initialColorDepth } = options;
    if (initialColorDepth !== undefined && ![32, 16, 8, 4].includes(initialColorDepth))
      throw new DesktopError("invalid-argument", "Invalid initial color depth");
    const jpegQuality = options.jpegQuality ?? 0;
    if (!integer(options.videoDecodeTimeoutMs ?? 5000, 1, 120000)) throw new DesktopError("invalid-argument", "Invalid video decode timeout");
    if (!Number.isInteger(jpegQuality) || jpegQuality<0 || jpegQuality>100 || (jpegQuality>0 && protocol!=="rfb"))
      throw new DesktopError("invalid-argument", "VNC JPEG quality must be 0–100 and is available only for RFB");
    this.#runtimeOptions = { api, wasmURL, runtimeURL };
    if (this.#offscreen && (api || options.worker === false)) throw new DesktopError("unsupported", "The canvas already belongs to the desktop Worker");
    if (!api && options.worker !== false && (typeof Worker === "function" || this.#worker)) return this.#startWorkerSession(options, protocol);
    this.#ctx ??= this.#canvas.getContext("2d", { alpha: false });
    if (!this.#ctx) throw new DesktopError("unsupported", "Canvas2D is unavailable");
    const endpoint = options.transport || options.transportFactory ? null : websocketURL(url ?? (protocol === "native" ? "/session" : "/vnc"), allowCrossOrigin, allowSameOriginPlaintext);
    const endpointURL = endpoint && new URL(endpoint);
    if (endpointURL && options.token) endpointURL.searchParams.set("token", options.token);
    const pageSocketOrigin = location.origin.replace(/^http/, "ws");
    if (protocol === "rfb" && !password && endpointURL && !["localhost", "127.0.0.1", "[::1]"].includes(endpointURL.hostname) &&
        !(allowSameOriginPlaintext && endpointURL.origin === pageSocketOrigin))
      throw new DesktopError("security-policy", "Passwordless RFB is only allowed for an explicit loopback demo");
    const run = { opts: options, api: null, id: 0, socket: null, packets: [], pendingInputs: [], queued: 0, ready: false,
      deadline: performance.now() + timeoutMs, maxQueuedBytes, maxBufferedBytes, maxPixels, clipboard,
      pixels: new Uint8Array(0), image: null, rgba: new Uint8ClampedArray(0), cursorID: -1, cursorX: -1, cursorY: -1, cursorVisible: false,
      cursorBytes: new Uint8Array(0), cursorShapeID: -1, clipboardSequence: 0, out: new Uint8Array(65536), resolve: null, reject: null, cancelStart: null, deadlineTimer: null,
      inputAllowed: protocol === "rfb" || options.enableInput === true, protocol, quality: options.quality, digitizerMode, forwardTouchPressure, digitizer:null };
    if (digitizerMode === "native") run.digitizer = new ViewerDigitizer(run,{
      rendered:()=>this.getStats(), current:()=>this.#run===run,
      report:message=>this.#reportOperation(message), fail:message=>this.#fail(run,message),
      schedule:()=>this.#schedule(run), immediateAccepted:()=>{this.#stats.inputEvents++;},
      capture:id=>{try{this.#canvas.setPointerCapture(id);}catch{}},
      releaseCapture:id=>{try{if(this.#canvas.hasPointerCapture(id))this.#canvas.releasePointerCapture(id);}catch{}},
    });
    this.#run = run; this.#phase("loading");
    if (this.#run !== run) throw abortError();
    const canceled = new Promise((_, reject) => { run.cancelStart = reject; });
    run.deadlineTimer = setTimeout(() => this.#fail(run, "Viewer startup timed out"), timeoutMs);
    try {
      run.api = await Promise.race([api ? Promise.resolve(api) : loadGoDesktop({ wasmURL, runtimeURL }), canceled]);
      if (this.#run !== run) throw abortError();
      if (run.api.abiVersion !== 1) throw new DesktopError("unsupported", "Unsupported go-desktop WASM ABI");
      this.#sessionVersion = run.api.sessionVersion?.();
      const transport = run.transport = await Promise.race([this.#connectTransport(run, ["control"], run.api.abiVersion), canceled]);
      run.cancelStart = null;
      if (this.#run !== run) throw abortError();
      const flags = (this.#cursor ? 1 : 0) | (clipboard ? 2 : 0);
      const rfbOptions = jpegQuality > 0
        ? {cursor:!!this.#cursor,clipboard,continuousUpdates,jpegQuality}
        : (flags | (continuousUpdates ? 4 : 0));
      if (protocol === "native") {
        // Native input is negotiated only if explicitly requested by the host.
        const nativeFlags = flags | (options.enableInput === true ? 4 : 0);
        run.id = run.api.createNativeClient(capacity, maxPixels, true, nativeFlags, ...(initialColorDepth ? [initialColorDepth] : []));
      } else if (password) {
        if (typeof run.api.createClientWithPassword !== "function") throw new DesktopError("unsupported", "This WASM build lacks authenticated RFB support");
        run.id = run.api.createClientWithPassword(capacity, maxPixels, password, rfbOptions);
      } else {
        run.id = run.api.createClientWithOptions(capacity, maxPixels, true, rfbOptions);
      }
      if (!run.id) throw new DesktopError("wasm-session-failed", "WASM session initialization failed");
      this.#beginSampling(run);
      const socket = run.socket = transport ? this.#controlSocket(transport, protocol) : socketFactory(endpointURL.href);
      socket.binaryType = "arraybuffer";
      this.#phase("connecting");
      if (this.#run !== run) throw abortError();
      return await new Promise((resolve, reject) => {
        run.resolve = resolve; run.reject = reject;
        run.api.onChange(run.id, () => this.#schedule(run));
        socket.onmessage = event => {
          if (this.#run !== run) return;
          if (!(event.data instanceof ArrayBuffer)) { this.#fail(run, "Expected binary WebSocket message"); return; }
          const data = new Uint8Array(event.data);
          if (!data.length) return;
          if (data.length > run.maxQueuedBytes - run.queued || run.packets.length >= 4096) {
            this.#fail(run, "Receive backpressure limit exceeded"); return;
          }
          run.packets.push(data); run.queued += data.length; this.#stats.receivedBytes += data.length;
          this.#schedule(run);
        };
        socket.onerror = error => this.#fail(run, desktopError(error?.code ? error : null, "transport-failed", "WebSocket connection failed"));
        socket.onclose = () => {
          if (this.#run !== run) return;
          if (run.ready) this.#finish(run, "disconnected");
          else {
            run.socketClosed = true;
            this.#schedule(run);
          }
        };
        socket.onopen = () => this.#schedule(run);
        this.#schedule(run);
      });
    } catch (error) {
      if (this.#run === run) this.#fail(run, error);
      throw error;
    }
  }
  #controlSocket(transport, protocol) {
    const native = protocol === "native";
    if (!transport.lanes.includes("control") || transport.lanes.some(lane => lane !== "control" && !(native && lane === "preview")))
      throw new DesktopError("invalid-argument", "A single reliable control lane is required");
    if (native) transport.closePreview?.();
    const socket = { readyState: 1, bufferedAmount: 0,
      send: data => transport.send("control", data.slice()), close: () => transport.close() };
    transport.onData((lane, data) => {
      if (lane === "control") socket.onmessage?.({ data: data.slice().buffer });
    });
    transport.onClose((reason, lane) => {
      if (lane === "preview") return;
      queueMicrotask(() => {
        socket.readyState = 3;
        if (reason) socket.onerror?.(desktopError(reason, "transport-failed")); else socket.onclose?.();
      });
    });
    return socket;
  }

  // 创建长期 Worker；一旦转移画布，后续会话沿用同一块画布。
  #getWorker(options) {
    if (!this.#worker) {
      const worker = new Worker(options.workerURL ?? localAsset("./desktop-worker.js"), { type: options.workerType ?? "module" });
      this.#worker = worker;
      worker.onmessage = ({ data }) => {
        if (data.kind === "capture-result") {
          const pending = this.#captures.get(data.request);
          this.#captures.delete(data.request);
          if (data.error) pending?.reject(desktopError(data.error));
          else pending?.resolve(new Blob([data.bytes], { type: "image/png" }));
          return;
        }
        if (data.kind === "worker-init-error" && data.generation === undefined) {
          this.#discardWorker(worker, data.error);
          return;
        }
        const run = this.#run;
        if (!run?.worker || data.generation !== run.generation) {
          data.image?.close();
          for (const tile of data.tiles ?? []) tile.image?.close();
          return;
        }
        try { this.#workerMessage(run, data); }
        catch (error) { this.#fail(run, error); }
      };
      worker.onerror = event => this.#discardWorker(worker, desktopError(event.error ?? event.message, "worker-init-failed", "Desktop Worker failed to load"));
    }
    if (options.offscreenRender !== false && !this.#ctx && !this.#offscreen &&
        typeof OffscreenCanvas !== "undefined" && typeof this.#canvas.transferControlToOffscreen === "function") {
      let canvas, preview;
      try { canvas = this.#canvas.transferControlToOffscreen(); }
      catch { /* A caller may already have acquired a Canvas2D context. */ }
      if (canvas) {
        try { preview = this.#preview?.transferControlToOffscreen?.(); }
        catch { /* The preview can still be drawn on the main thread. */ }
        this.#offscreen = true;
        this.#offscreenPreview = !!preview;
        this.#worker.postMessage({ kind: "init", canvas, preview }, preview ? [canvas, preview] : [canvas]);
      }
    }
    if (!this.#offscreen) {
      this.#ctx ??= this.#canvas.getContext("2d", { alpha: false });
      if (!this.#ctx) throw new DesktopError("unsupported", "Canvas2D is unavailable");
    }
    return this.#worker;
  }

  #discardWorker(worker, message) {
    if (this.#worker !== worker) return;
    this.#worker = undefined;
    this.#sessionVersion = undefined;
    worker.onmessage = worker.onerror = null;
    worker.terminate();
    for (const { reject } of this.#captures.values()) reject(desktopError(message));
    this.#captures.clear();
    if (this.#offscreen) {
      // 转移不可逆；用相同属性的新 DOM 节点重建画布和事件监听。
      this.#canvasListeners.abort();
      this.#canvasListeners = new AbortController();
      const canvas = this.#canvas.cloneNode(false);
      this.#canvas.replaceWith(canvas);
      this.#canvas = canvas;
      if (this.#offscreenPreview) {
        const preview = this.#preview.cloneNode(false);
        this.#preview.replaceWith(preview);
        this.#preview = preview;
      }
      this.#offscreen = this.#offscreenPreview = false;
      this.#attachInput();
      this.#clearView();
      this.#emit("canvaschange", { canvas, previewCanvas: this.#preview });
    }
    if (this.#run?.worker === worker) this.#fail(this.#run, message);
  }

  // 先取得 ABI 版本，再允许宿主异步创建传输。
  async #connectTransport(run, lanes, abiVersion) {
    const { transport, transportFactory } = run.opts;
    if (transport || !transportFactory) return transport;
    if (!integer(this.#sessionVersion, 1, Number.MAX_SAFE_INTEGER)) throw new DesktopError("unsupported", "WASM does not report a Session version");
    const signal = (run.transportAbort = new AbortController()).signal;
    const result = await transportFactory({ abiVersion, sessionVersion: this.#sessionVersion, protocol: run.protocol, lanes, signal });
    if (signal.aborted) { result?.close(); throw abortError(); }
    if (!result) throw new DesktopError("invalid-argument", "Desktop transport factory did not return a transport");
    return result;
  }

  #post(run, event, transfer = []) {
    if (event.kind === "input" && !event.moveKey) this.#flushMovement(run);
    try { run.worker.postMessage({ ...event, generation: run.generation }, transfer); }
    catch (error) { throw desktopError(error, "worker-message-failed"); }
  }

  // 给长期 Worker 启动一个新会话，把主线程传输绑定到这次连接。
  #startWorkerSession(options, protocol) {
    const native = protocol === "native";
    const { url = native ? "/session" : "/vnc", previewUrl, pictureUrl, token, transport: provided,
      allowCrossOrigin = false, allowSameOriginPlaintext = native, capacity = 256 << 10,
      pictureCapacity = 256 << 10, maxPixels = 3840 * 2160, timeoutMs = 15000, socketFactory,
      codecs = "auto", clipboard = false, enableInput = false, quality = native ? "balanced" : "auto", extensions = 31,
      forwardTouchPressure = false, digitizerMode = native ? "native" : "mouse", password = "", continuousUpdates = true,
      jpegQuality = 0, maxQueuedBytes = 8 << 20, maxBufferedBytes = 512 << 10,
    } = options;
    if (native && (!integer(extensions, 0, 31) || !integer(pictureCapacity, 1, 16 << 20))) throw new DesktopError("invalid-argument", "Invalid native extension or picture capacity options");
    const worker = this.#getWorker(options);
    const run = this.#run = { protocol, quality, worker, generation: ++this.#generation, requests: new Map(), request: 0,
      clipboard, inputAllowed: !native || enableInput, ready: false, capabilities: 0, extensionFeatures: 0, opts: options, digitizerMode };
    return new Promise((resolve, reject) => {
      run.resolve = resolve; run.reject = reject;
      this.#phase(options.transportFactory && !provided ? "loading" : "connecting");
      if (this.#run !== run) return;
      run.deadlineTimer = setTimeout(() => this.#fail(run, "Desktop handshake timed out"), timeoutMs);
      const runtimeOptions = {
        wasmURL: options.wasmURL && new URL(options.wasmURL, location.href).href,
        runtimeURL: options.runtimeURL && new URL(options.runtimeURL, location.href).href,
      };
      const startSession = async abiVersion => {
        let socketOptions;
        const desired = transportLanes(options, protocol);
        const transport = run.transport = provided ?? (options.transportFactory && await this.#connectTransport(run, desired, abiVersion));
        if (this.#run !== run) { transport?.close(); return; }
        const lanes = transport?.lanes ?? desired;
        if (!lanes.includes("control") || new Set(lanes).size !== lanes.length ||
            lanes.some(lane => !["control", "picture", "preview"].includes(lane)) || (!native && lanes.length !== 1))
          throw new DesktopError("invalid-argument", "Invalid desktop transport lanes");
        if (!transport) {
          const endpoint = new URL(websocketURL(url, allowCrossOrigin, allowSameOriginPlaintext));
          if (!native && !password && !["localhost", "127.0.0.1", "[::1]"].includes(endpoint.hostname) &&
              !(allowSameOriginPlaintext && endpoint.origin === location.origin.replace(/^http/, "ws")))
            throw new DesktopError("security-policy", "Passwordless RFB is only allowed for an explicit loopback demo");
          socketOptions = { url: endpoint.href, token, allowCrossOrigin, allowPlaintext: allowSameOriginPlaintext, maxBufferedBytes };
          if (native && previewUrl) socketOptions.previewUrl = websocketURL(previewUrl, allowCrossOrigin, allowSameOriginPlaintext);
          if (native && pictureUrl) socketOptions.pictureUrl = websocketURL(pictureUrl, allowCrossOrigin, allowSameOriginPlaintext);
          if (!this.#offscreen || socketFactory) {
            run.transport = new WebSocketTransport({ ...socketOptions, socketFactory });
            socketOptions = undefined;
          }
        }
        if (this.#state.phase !== "connecting") this.#phase("connecting");
        if (this.#run !== run) return;
        this.#beginSampling(run);
        run.started = true;
        this.#post(run, { kind: "startSession", options: {
          ...runtimeOptions, protocol, lanes: [...lanes], socketOptions,
          codecs: codecs === "auto" || codecs === "none" ? codecs : typeof codecs === "string" ? codecs.split(",") : codecs,
          capacity, pictureCapacity, maxPixels, timeoutMs, clipboard, enableInput, extensions, initialColorDepth: options.initialColorDepth, forwardTouchPressure, cursor: !!this.#cursor,
          password, jpegQuality, continuousUpdates, maxQueuedBytes, videoDecodeTimeoutMs: options.videoDecodeTimeoutMs ?? 5000,
        } });
        run.transport?.onData((lane, bytes) => {
          if (this.#run !== run || !lanes.includes(lane)) return;
          this.#stats.receivedBytes += bytes.length;
          const copy = bytes.slice();
          this.#post(run, { kind: "bytes", lane, data: copy }, [copy.buffer]);
        });
        run.transport?.onClose((reason, lane) => {
          if (this.#run !== run) return;
          const failure = reason ? desktopError(reason, "transport-failed") : undefined;
          this.#post(run, { kind: "lane-end", lane, reason: failure && { code: failure.code, message: failure.message } });
          if (lane !== "preview" && run.ready) run.closeTimer = setTimeout(() => this.#transportEnded(run, reason), 1000);
        });
      };
      const launch = abiVersion => { void startSession(abiVersion).catch(error => this.#fail(run, error)); };
      if (options.transportFactory && !provided) {
        run.launch = launch;
        this.#post(run, { kind: "prepare", options: runtimeOptions });
      } else launch();
    });
  }

  #workerMessage(run, event) {
    switch (event.kind) {
      case "prepared": {
        const launch = run.launch;
        run.launch = undefined;
        this.#sessionVersion = event.sessionVersion;
        launch?.(event.abiVersion);
        break;
      }
      case "worker-init-error": this.#discardWorker(run.worker, event.error); break;
      case "ready": {
        this.#sessionVersion = event.sessionVersion;
        run.capabilities = event.capabilities;
        run.extensionFeatures = event.extensionFeatures;
        run.ready = true;
        if (run.protocol === "native") run.inputAllowed &&= hasFeature(event.capabilities, 2 ** 1);
        clearTimeout(run.deadlineTimer);
        this.#configureSampling(run);
        const resolve = run.resolve;
        run.resolve = run.reject = null;
        this.#phase("ready");
        resolve?.();
        break;
      }
      case "bytes":
        try { run.transport.send(event.lane, event.data); this.#stats.sentBytes += event.data.length; }
        catch (error) { this.#fail(run, error); }
        break;
      case "preview-closed": run.transport?.closePreview?.(); break;
      case "visual-confirmed": this.#emit("visualconfirmed", { resumeID: event.resumeID }); break;
      case "first-visual": this.#emit("firstvisual", { receivedAt: event.receivedAt - performance.timeOrigin }); break;
      case "traffic": {
        this.#stats.receivedBytes = event.receivedBytes;
        this.#stats.sentBytes = event.sentBytes;
        break;
      }
      case "codecs": this.#emit("codecs", { codecs: event.codecs }); break;
      case "clipboard": this.#emit("clipboard", { sequence: event.sequence, text: event.text, png: event.png }); break;
      case "ended": this.#transportEnded(run, event.reason); break;
      case "extension": {
        const pending = run.requests.get(event.request);
        run.requests.delete(event.request);
        pending?.resolve(event.result);
        this.#emit("extension", { operation: event.operation, ...event.result, error: event.error });
        break;
      }
      case "operationerror": this.#reportOperation(event.error); break;
      case "error": this.#fail(run, event.error); break;
      case "videoerror": {
        this.#emit("videoerror", event.error);
        if (run.opts.codecs === "none" || (run.opts.transport && !run.opts.transportFactory)) {
          this.#fail(run, event.error);
          break;
        }
        const input = this.#input;
        const { resolve, reject } = run;
        run.resolve = run.reject = null;
        const fallback = { ...run.opts, transport: undefined, codecs: "none", keepPicture: true };
        if (!fallback.transportFactory && fallback.previewUrl && fallback.url) {
          const main = new URL(fallback.url, location.href), preview = new URL(fallback.previewUrl, location.href);
          if (main.searchParams.has("sid")) {
            const sid = Array.from(crypto.getRandomValues(new Uint32Array(4)), value => value.toString(16)).join("");
            main.searchParams.set("sid", sid);
            preview.searchParams.set("sid", sid);
            fallback.url = main; fallback.previewUrl = preview;
          }
        }
        void this.start(fallback).then(() => {
          if (input) this.setInputEnabled(true);
          resolve?.();
        }, error => { reject?.(error); this.#reportOperation(error); });
        break;
      }
      case "result": {
        const request = run.requests.get(event.request);
        run.requests.delete(event.request);
        if (event.error) request?.reject(desktopError(event.error));
        else request?.resolve(event.value);
        break;
      }
      case "cursor": {
        const { cursor, pixels } = event;
        if (this.#cursorCtx) {
          if (pixels) {
            this.#shape.width = cursor.width; this.#shape.height = cursor.height;
            this.#shapeCtx.putImageData(new ImageData(new Uint8ClampedArray(pixels.buffer), cursor.width, cursor.height), 0, 0);
          }
          this.#cursorCtx.clearRect(0, 0, this.#cursor.width, this.#cursor.height);
          if (cursor.visible && cursor.width && cursor.height) this.#cursorCtx.drawImage(this.#shape, cursor.x - cursor.hotspotX, cursor.y - cursor.hotspotY);
        }
        this.#emit("cursor", { ...cursor, pixels, shapeChanged: event.shapeChanged });
        break;
      }
      case "frame": {
        const { width, height, tiles, full, sequence, encoding, videoMode } = event;
        this.#resizeFrame(run, width, height);
        if (this.#preview && !this.#offscreenPreview && (this.#preview.width !== width || this.#preview.height !== height)) {
          this.#preview.width = width; this.#preview.height = height;
        }
        if (tiles && full) this.#ctx.clearRect(0, 0, width, height);
        for (const tile of tiles ?? []) {
          const { x, y, width, height, pixels, image } = tile;
          if (image) {
            try { this.#ctx.drawImage(image, x, y, width, height); }
            finally { image.close(); }
          } else this.#ctx.putImageData(new ImageData(new Uint8ClampedArray(pixels.buffer, pixels.byteOffset, pixels.byteLength), width, height), x, y);
        }
        Object.assign(this.#stats, { encoding, videoMode });
        this.#completeFrame(width, height, sequence, event.pixelBytes ?? 0, event.rectCount ?? tiles.length, full, event.resumeID);
        if (tiles) this.#post(run, { kind: "frame-drawn", sequence });
        this.#emitStats();
        break;
      }
      case "preview-clear": {
        const ctx = !this.#offscreenPreview && this.#preview?.getContext("2d");
        if (ctx) {
          if (event.reset) ctx.clearRect(0, 0, this.#preview.width, this.#preview.height);
          else for (const rect of event.clear) ctx.clearRect(rect.x, rect.y, rect.width, rect.height);
        }
        break;
      }
      case "preview": {
        const { rect, image } = event;
        try { if (!this.#offscreenPreview) this.#preview?.getContext("2d")?.drawImage(image, rect.x, rect.y, rect.width, rect.height); }
        finally { image.close(); }
        break;
      }
    }
  }

  #transportEnded(run, reason) {
    if (reason || !run.ready) this.#fail(run, desktopError(reason, reason ? "transport-failed" : "transport-closed", "Desktop transport closed during handshake"));
    else this.#finish(run, "disconnected");
  }

  get capabilities() { return this.#run?.capabilities ?? 0; }
  get scrollCapabilities() {
    return Number(hasFeature(this.capabilities,2**44)) | (Number(hasFeature(this.capabilities,2**45)) << 1);
  }
  sendScroll(x,y,unit,dx,dy,end=false) {
    const {width,height}=this.#stats;
    if (!this.#input || !width || !height || !(unit===1||unit===2) || !(this.scrollCapabilities & unit)
      || !Number.isFinite(x) || !Number.isFinite(y) || !integer(dx,-32767,32767) || !integer(dy,-32767,32767)
      || (!dx&&!dy&&!end) || (end && unit!==1)) return false;
    x=Math.min(width-1,Math.max(0,Math.round(x)));y=Math.min(height-1,Math.max(0,Math.round(y)));
    return this.#sendInput("sendScroll",x,y,unit,dx,dy,width,height,!!end);
  }
  // 解析原生协商项；保留原始位掩码以便使用后续协议能力。
  getCapabilities() {
    // 1. 用数值位移读取超过 32 位的标记。
    const bits = this.capabilities;
    const fields = { input: 1, physicalKeys: 2, textInput: 3, clipboard: 4, cursor: 5, displays: 6, displayManagement: 7,
      h264: 21, h265: 22, av1: 23, vp8: 24, vp9: 25, files: 26, semantic: 27, semanticActions: 28,
      virtualOutputs: 29, virtualOutputManagement: 30, jpeg: 31, resize: 32, picture: 36, preview: 46, visualPause: 47,
      outputSize: 39, pictureLatency: 40, colorDepth: 41, scrollPixels:44,scrollWheel120:45,touch: 48, pen: 49 };
    return { bits, ...Object.fromEntries(Object.entries(fields).map(([name, bit]) => [name, hasFeature(bits, 2 ** bit)])) };
  }
  getExtensionFeatures() { return this.#run?.extensionFeatures ?? 0; }
  // 开始扩展请求，按需求等待接收确认或最终结果。
  #extension(request, data, wait) {
    // 1. 将请求和可选二进制数据排入同一会话的 Worker。
    const run = this.#run;
    if (!run?.ready) return Promise.reject(new DesktopError("not-ready", "Connect before requesting an extension"));
    if (!run.worker || run.protocol !== "native") return Promise.reject(new DesktopError("unsupported", "Extensions require a Native Session Worker"));
    return this.#workerRequest(run, { kind: "input", extension: { request, data, wait } });
  }
  beginExtension(request, data = new Uint8Array()) { return this.#extension(request, data, false).then(() => undefined); }
  callExtension(request, data = new Uint8Array()) { return this.#extension(request, data, true); }
  get inputAvailable() { return this.#run?.inputAllowed === true; }
  setQualityLabel(quality) { if (this.#run) this.#run.quality = quality; }
  #request(method, ...args) {
    const run = this.#run;
    if (!run?.ready) return Promise.reject(new DesktopError("not-ready", "Connect before requesting a desktop operation"));
    if (run.protocol !== "native") return Promise.reject(new DesktopError("unsupported", "This operation requires a Native Session"));
    if (!run.worker) return Promise.resolve().then(() => {
      if (this.#run !== run) throw abortError();
      const result = run.api[method](run.id, ...args);
      this.#schedule(run);
      return result;
    }).catch(error => { throw desktopError(error); })
      .finally(() => this.#schedule(run));
    return this.#workerRequest(run, { kind: "input", method, args });
  }
  #workerRequest(run, event) {
    return new Promise((resolve, reject) => {
      const request = ++run.request;
      run.requests.set(request, { resolve, reject });
      try { this.#post(run, { ...event, request }); }
      catch (error) { run.requests.delete(request); reject(desktopError(error)); }
    });
  }
  listDisplays() { return this.#request("listDisplays"); }
  switchDisplay(id) { this.#cancelWorkerTouches(); return this.#request("switchDisplay", id); }
  displayModes(id) { return this.#request("displayModes", id); }
  setDisplayMode(id, modeID) { this.#cancelWorkerTouches(); return this.#request("setDisplayMode", id, modeID); }
  resizeDesktop(width, height) { this.#cancelWorkerTouches(); return this.#request("resizeDesktop", width, height); }
  setOutputSize(percent, maxWidth = 0, maxHeight = 0) { return this.#request("setOutputSize", percent, maxWidth, maxHeight); }
  setVisualPaused(paused) { return this.#request("setVisualPaused", paused); }
  setPictureLatency(milliseconds) { return this.#request("setPictureLatency", milliseconds); }
  setColorDepth(depth) {
    if (![32, 16, 8, 4].includes(depth)) return Promise.reject(new DesktopError("invalid-argument", "Invalid color depth"));
    const run = this.#run;
    if (run?.ready && this.getCapabilities().colorDepth) run.opts = { ...run.opts, initialColorDepth: depth };
    return this.#request("setColorDepth", depth);
  }
  setLatencyTarget(milliseconds) { return this.setPictureLatency(milliseconds); }
  getDigitizerInfo() {
    const run = this.#run;
    if (!run?.ready) return Promise.reject(new DesktopError("not-ready", "Connect before requesting digitizer geometry"));
    if (run.worker) return this.#request("nativeDigitizer");
    if (!run.renderSequence) return Promise.reject(new DesktopError("not-ready", "Wait for a displayed Native Session frame"));
    if (typeof run.api.nativeDigitizer !== "function") return Promise.reject(new DesktopError("unsupported", "Digitizer geometry is unavailable"));
    return this.#request("nativeDigitizer", String(run.renderSequence));
  }
  sendTouchFrame(frame) { return this.#sendDigitizer({ frame }, "sendTouchFrame", 48); }
  sendPenEvent(pen) { return this.#sendDigitizer({ pen }, "sendPenEvent", 49); }
  #sendDigitizer(data, method, bit) {
    const run = this.#run;
    if (!run?.ready || !this.#input || !hasFeature(this.capabilities, 2 ** bit)) return false;
    const moveKey = digitizerMoveKey(data);
    if (!run.worker) return this.#queueInput(method, [JSON.stringify(data.frame ?? data.pen)], moveKey);
    return this.#queueWorkerInput(run, { kind: "input", digitizer: moveKey ? structuredClone(data) : data, moveKey });
  }
  sendDigitizerPointer(event, phase, x, y) {
    const run = this.#run, pen = event.pointerType === "pen";
    if (!run?.ready || !this.#input || !hasFeature(this.capabilities, 2 ** (pen ? 49 : 48))) return false;
    const { width, height } = this.#stats;
    if (!width || !height) return false;
    if (!run.worker) {
      const action = [null, "down", "move", "up", "cancel", "move", "leave"][phase];
      if (!action || !run.digitizer) return false;
      run.digitizer.dispatch(event, action, { x, y, width, height });
      return true;
    }
    const digitizer = { kind: pen ? "pen" : "touch", id: event.pointerId, phase, x, y, width, height,
      pressure: event.pressure, tiltX: event.tiltX, tiltY: event.tiltY, buttons: event.buttons,
      eraser: event.button === 5 || !!(event.buttons & 32), barrel: !!(event.buttons & 2) };
    return this.#queueWorkerInput(run, { kind: "input", digitizer, moveKey: digitizerMoveKey(digitizer) });
  }
  sendPhysicalKey(usage, down) {
    if (!this.#input || !hasFeature(this.capabilities, 2 ** 2) || !integer(usage, 1, 65535) || typeof down !== "boolean") return false;
    if (!this.#sendInput("sendPhysicalKey", usage, down)) return false;
    if (down) this.#heldPhysicalKeys.add(usage);
    else this.#heldPhysicalKeys.delete(usage);
    return true;
  }
  typeText(text) {
    return this.#input && hasFeature(this.capabilities, 2 ** 3) && typeof text === "string" && this.#sendInput("typeText", text);
  }
  sendTouch(id, phase, x, y) {
    return this.sendDigitizerPointer({ pointerType: "touch", pointerId: id, buttons: 0, pressure: 0 }, phase, x, y);
  }
  #cancelWorkerTouches() {
    if (this.#run?.worker && (hasFeature(this.capabilities, 2 ** 48) || hasFeature(this.capabilities, 2 ** 49))) {
      this.#post(this.#run, { kind: "input", digitizer: { phase: "cancel" } });
    }
  }

  #schedule(run) {
    if (this.#run !== run || run.scheduled || !run.socket) return;
    run.scheduled = true;
    queueMicrotask(() => { run.scheduled = false; this.#pump(run); });
  }
  #pump(run) {
    if (this.#run !== run) return;
    try {
      if (!run.ready && performance.now() > run.deadline) throw new DesktopError("timeout", "Protocol handshake timed out");
      if (runtimeFailure) throw runtimeFailure;
      let more = false;
      const a = run.api, id = run.id, socket = run.socket;
      if (socket.readyState === 1 || run.socketClosed) {
        // Preserve every accepted/unaccepted suffix; never drop bytes.
        let fed = 0;
        for (; fed < 32 && run.packets.length; fed++) {
          const p = run.packets[0], n = a.feed(id, p);
          if (!integer(n, 0, p.length)) throw desktopError(a.status(id)?.error, "session-closed", "WASM input stream closed");
          run.queued -= n;
          if (n === p.length) run.packets.shift();
          else if (n) run.packets[0] = p.subarray(n);
          else break;
        }
        more ||= fed === 32 && run.packets.length > 0;
        // WebSocket 关闭后，先交付最后收到的握手数据，再交付 EOF。
        if (run.socketClosed && !run.packets.length && !run.endedInput) {
          run.endedInput = true;
          if (typeof a.endInput !== "function") throw desktopError(a.status(id)?.error, "transport-closed", "WebSocket closed during handshake");
          a.endInput(id);
        }
      }
      const flush = () => {
        if (socket.readyState !== 1) return;
        let drained = 0;
        for (; drained < 16 && socket.bufferedAmount < run.maxBufferedBytes; drained++) {
          const available = run.maxBufferedBytes - socket.bufferedAmount;
          const out = run.out.subarray(0, Math.min(available, run.out.length));
          const n = a.drain(id, out);
          if (!integer(n, 0, out.length)) throw new DesktopError("session-closed", "WASM output stream closed");
          if (!n) break;
          socket.send(out.subarray(0, n)); this.#stats.sentBytes += n;
        }
        const pending = a.status(id)?.outputReady > 0;
        if (pending && socket.bufferedAmount >= run.maxBufferedBytes) {
          run.congestionTimer ??= setTimeout(() => { run.congestionTimer = undefined; this.#schedule(run); }, 16);
        } else {
          clearTimeout(run.congestionTimer);
          run.congestionTimer = undefined;
          if (pending && drained === 16) more = true;
        }
      };
      const state = a.status(id);
      if (!state || state.status === 4 || state.status === 3) throw desktopError(state?.error, "session-closed", "Protocol session closed");
      if (state.status === 2 && !run.ready) {
        if (run.socketClosed) throw new DesktopError("transport-closed", "WebSocket closed during handshake");
        run.ready = true;
        if (run.protocol === "native") {
          run.capabilities = a.desktopCapabilities?.(id) ?? 0;
          run.extensionFeatures = a.nativeExtensionFeatures?.(id) ?? 0;
        }
        run.digitizer?.negotiate(); clearTimeout(run.deadlineTimer); this.#configureSampling(run); this.#phase("ready");
        run.resolve?.(); run.resolve = run.reject = null;
        if (this.#run !== run) return;
      }
      if (run.ready) {
        let consumed = 0;
        for (; consumed < 128 && !run.clipboardPending && run.pendingInputs.length; consumed++) {
          const [method, args, record, , clipboard] = run.pendingInputs[0];
          if (!method) break; // pending digitizer geometry; keep pumping transport
          if (clipboard) {
            run.pendingInputs.shift();
            run.clipboardPending = clipboard;
            Promise.resolve(a[method](id, ...args)).then(clipboard.resolve, error => clipboard.reject(desktopError(error))).finally(() => {
              run.clipboardPending = null;
              this.#schedule(run);
            });
            break;
          }
          const result = a[method](id, ...args);
          if (result === -3) break;
          run.pendingInputs.shift();
          if (result !== 0) throw new DesktopError("input-rejected", "Queued input was rejected");
          if (record) run.digitizer.accepted(record);
          if (method !== "sendClipboard") this.#stats.inputEvents++;
        }
        more ||= consumed === 128 && run.pendingInputs.length > 0;
        for (let error; (error = a.takeOperationError(id)) !== null;) {
          if (error.code === "digitizer-stale") { run.digitizer?.releaseAll(); continue; }
          this.#reportOperation(error);
          if (error.code === "cursor-unavailable") continue;
          if (this.#run !== run) return;
          // Input errors are asynchronous and not tagged to the originating
          // event. Once a true digitizer phase was admitted, an unknown
          // failure could leave a held contact. Close/reset rather than replay.
          if (run.digitizer?.hasSent) throw desktopError(error);
        }
        this.#renderFrame(run);
        this.#renderCursor(run);
        if (run.clipboard) {
          const clip = run.protocol === "native" && a.nativeClipboardSnapshot ? a.nativeClipboardSnapshot(id) : a.clipboardSnapshot(id);
          if (clip?.sequence && clip.sequence !== run.clipboardSequence) {
            run.clipboardSequence = clip.sequence;
            this.#emit("clipboard", { sequence: clip.sequence, text: clip.text, png: clip.png?.length ? clip.png : null });
          }
        }
      }
      flush();
      this.#emitStats();
      if (more) this.#schedule(run);
    } catch (error) { this.#fail(run, error); }
  }
  #frameLayout(info, maxPixels) {
    if (!info || !integer(info.width, 1, 65535) || !integer(info.height, 1, 65535) ||
        info.width * info.height > maxPixels || !integer(info.stride, info.width * 4, 64 << 20) ||
        !integer(info.stride * info.height, 1, 64 << 20)) throw new DesktopError("invalid-frame", "Invalid framebuffer layout");
    return info.stride * info.height;
  }
  #resizeFrame(run, width, height) {
    if (width === (this.#offscreen ? this.#stats.width : this.#canvas.width) &&
        height === (this.#offscreen ? this.#stats.height : this.#canvas.height)) return true;
    if (this.#stats.sequence && run.digitizer && !run.digitizer.nativeCoordinates) {
      if (!run.digitizer.releaseAll()) return false;
      run.digitizer.penHover=null;
    }
    if (!this.#offscreen) { this.#canvas.width = width; this.#canvas.height = height; }
    if (this.#cursor) { this.#cursor.width = width; this.#cursor.height = height; }
    run.image = null;
    run.cursorID = -1;
    return true;
  }
  #completeFrame(width, height, sequence, bytes, rects, full, resumeID = 0) {
    this.#stats.frames = (this.#stats.frames ?? 0) + 1;
    this.#stats.pixelBytes += bytes;
    this.#stats.pixelRects += rects;
    this.#stats.fullFrames += full ? 1 : 0;
    Object.assign(this.#stats, { width, height, sequence });
    this.#emit("frame", { width, height, sequence, resumeID });
  }
  #renderFrame(run) {
    const a = run.api, id = run.id, info = a.frameInfo(id);
    if (!info?.sequence || info.sequence === run.renderSequence) return;
    if (typeof info.encoding === "string") this.#stats.encoding = info.encoding;
    else if (info.encoding !== undefined) this.#stats.encoding = ({ 0: "Raw", 1: "CopyRect", 7: "Tight", 16: "ZRLE" })[info.encoding] ?? "Unavailable";
    const wanted = this.#frameLayout(info, run.maxPixels);
    if (run.pixels.length !== wanted) run.pixels = new Uint8Array(wanted);
    if (typeof a.copyFrameDelta === "function") {
      this.#renderDelta(run, info);
      return;
    }
    // Backward-compatible with ABI-1 runtimes predating incremental export.
    const actual = a.copyFrameSnapshot(id, run.pixels);
    if (!actual || actual.bytes === -2) return; // actual size changed; retry next pump
    const size = this.#frameLayout(actual, run.maxPixels);
    if (actual.bytes !== size || size > run.pixels.length) throw new DesktopError("invalid-frame", "Incomplete framebuffer snapshot");
    const { width, height, stride, sequence } = actual;
    if (!this.#resizeFrame(run, width, height)) return;
    if (!run.image) run.image = this.#ctx.createImageData(width, height);
    rgbaCopy(run.pixels, run.image, stride);
    this.#ctx.putImageData(run.image, 0, 0);
    run.renderSequence = sequence;
    this.#completeFrame(width, height, sequence, size, 1, true);
  }
  #renderDelta(run, info) {
    const { width: oldWidth, height: oldHeight } = this.#stats, last = run.renderSequence ?? 0;
    const after = oldWidth === info.width && oldHeight === info.height &&
      this.#canvas.width === oldWidth && this.#canvas.height === oldHeight ? last : 0;
    const d = run.api.copyFrameDelta(run.id, after, run.pixels);
    if (!d || d.bytes === -2) return; // no pending frame or geometry changed
    const { width, height, sequence, bytes, rects, full, base } = d;
    const size = this.#frameLayout({ width, height, stride: width * 4 }, run.maxPixels);
    // Validate every rectangle and the entire packed payload before changing
    // canvas pixels. Incremental updates require the exact rendered base;
    // a stale/missing base or changed geometry must come as a full update.
    if (!integer(sequence, 1, Number.MAX_SAFE_INTEGER) || sequence <= last ||
        !integer(bytes, 0, size) || bytes !== d.requiredBytes || bytes > run.pixels.length ||
        !Array.isArray(rects) || rects.length > 256 || typeof full !== "boolean" ||
        (full ? base !== 0 || rects.length !== 1 : !after || base !== after || width !== oldWidth || height !== oldHeight))
      throw new DesktopError("invalid-frame", "Invalid framebuffer delta");
    let total = 0;
    for (const r of rects) {
      if (!integer(r.x, 0, width-1) || !integer(r.y, 0, height-1) ||
          !integer(r.width, 1, width-r.x) || !integer(r.height, 1, height-r.y))
        throw new DesktopError("invalid-frame", "Invalid framebuffer delta rectangle");
      total += r.width * r.height * 4;
    }
    if (total !== bytes || (full && bytes !== size)) throw new DesktopError("invalid-frame", "Incomplete framebuffer delta");
    if (!this.#resizeFrame(run, width, height)) return;
    let offset = 0;
    for (const r of rects) {
      const n = r.width * r.height * 4;
      if (run.rgba.length < n) run.rgba = new Uint8ClampedArray(n);
      // Hand Canvas only a tightly packed dirty tile (not a full-sized
      // ImageData with a dirtyRect hint). The synchronous call copies its
      // pixels, allowing the next tile to reuse RGBA scratch memory.
      const tile = new ImageData(run.rgba.subarray(0, n), r.width, r.height);
      rgbaCopy(run.pixels.subarray(offset, offset+n), tile, r.width*4);
      this.#ctx.putImageData(tile, r.x, r.y);
      offset += n;
    }
    run.renderSequence = sequence;
    this.#completeFrame(width, height, sequence, bytes, rects.length, full);
  }
  #renderCursor(run) {
    if (!this.#cursorCtx) return;
    const a = run.api, id = run.id, cur = a.cursorInfo(id);
    if (!cur || (cur.shapeId === run.cursorID && cur.x === run.cursorX && cur.y === run.cursorY && cur.visible === run.cursorVisible)) return;
    if (cur.visible && cur.shapeId !== run.cursorShapeID && cur.width && cur.height) {
      if (!integer(cur.width, 1, 512) || !integer(cur.height, 1, 512)) throw new DesktopError("invalid-frame", "Invalid cursor layout");
      const size = cur.width * cur.height * 4;
      if (run.cursorBytes.length !== size) run.cursorBytes = new Uint8Array(size);
      const actual = a.copyCursorSnapshot(id, run.cursorBytes);
      if (!actual || actual.bytes !== size || actual.shapeId !== cur.shapeId) return;
      this.#shape.width = actual.width; this.#shape.height = actual.height;
      this.#shapeCtx.putImageData(new ImageData(new Uint8ClampedArray(run.cursorBytes), actual.width, actual.height), 0, 0);
      run.cursorShapeID = actual.shapeId;
    }
    this.#cursorCtx.clearRect(0, 0, this.#cursor.width, this.#cursor.height);
    if (cur.visible && cur.shapeId === run.cursorShapeID && cur.width && cur.height)
      this.#cursorCtx.drawImage(this.#shape, cur.x - cur.hotspotX, cur.y - cur.hotspotY);
    run.cursorID = cur.shapeId;
    run.cursorX = cur.x; run.cursorY = cur.y; run.cursorVisible = cur.visible;
    this.#emit("cursor", { x: cur.x, y: cur.y, visible: cur.visible });
  }

  // Input must be opted in after connection; focus and pointer capture scope
  // each event to this canvas. Never attach capture handlers to the page.
  setInputEnabled(enabled) {
    enabled = !!enabled;
    if (enabled && (!this.#run?.ready || !this.#run.inputAllowed)) throw new DesktopError("not-ready", "Connect with input capability before enabling input");
    if (!enabled) this.#releaseInputs();
    if (enabled && !this.#input && this.#canvas.style) { this.#touchAction=this.#canvas.style.touchAction; this.#canvas.style.touchAction="none"; }
    if (!enabled) this.#restoreTouchAction();
    this.#input = enabled;
    this.#phase(this.#state.phase, this.#state.error);
  }
  #restoreTouchAction() {
    if (this.#touchAction !== undefined && this.#canvas.style) this.#canvas.style.touchAction=this.#touchAction;
    this.#touchAction=undefined;
  }
  #focused() {
    return this.#canvas.getRootNode().activeElement === this.#canvas;
  }
  #sendInput(method, ...args) { return this.#queueInput(method, args); }

  #queueInput(method, args, moveKey) {
    const run = this.#run;
    if (!run?.ready) return false;
    if (run.worker) {
      if (!this.#queueWorkerInput(run, { kind: "input", method, args, moveKey })) return false;
      if (method !== "sendClipboard") this.#stats.inputEvents++;
      return true;
    }
    try {
      const result = run.pendingInputs.length || run.clipboardPending ? -3 : run.api[method](run.id, ...args);
      if (result === -3) {
        const queue = run.pendingInputs;
        if (moveKey) {
          const touch = moveKey.startsWith("touch:");
          // 只在队尾的连续触控移动区间中找旧帧；新帧仍排在最后。
          for (let i = queue.length - 1; i >= 0; i--) {
            const prior = queue[i][3];
            if (prior === moveKey) { queue.splice(i, 1); break; }
            if (!touch || !prior?.startsWith("touch:")) break;
          }
        }
        if (queue.length >= maxPendingInput) { this.#fail(run,"Input queue exceeded its limit; session closed for safety"); return false; }
        queue.push([method, args, undefined, moveKey]);
        this.#schedule(run);
        return true;
      }
      if (result !== 0) return false;
    } catch { return false; }
    if (method !== "sendClipboard") this.#stats.inputEvents++;
    this.#schedule(run);
    return true;
  }

  #queueWorkerInput(run, event) {
    if (run.worker !== this.#worker) return false;
    if (event.moveKey) {
      if (run.pendingMovement?.moveKey !== event.moveKey) this.#flushMovement(run);
      run.pendingMovement = event;
      if (!run.movementScheduled) {
        run.movementScheduled = true;
        queueMicrotask(() => this.#flushMovement(run));
      }
    } else this.#post(run, event);
    return true;
  }

  #flushMovement(run) {
    run.movementScheduled = false;
    const movement = run.pendingMovement;
    run.pendingMovement = undefined;
    if (movement && this.#run === run && this.#worker === run.worker) this.#post(run, movement);
  }

  sendKey(keyOrKeysym, down) {
    const key = typeof keyOrKeysym === "string" ? keysym({ key: keyOrKeysym }) : keyOrKeysym;
    if (!this.#input || !integer(key, 1, 0xffffffff) || typeof down !== "boolean" || !this.#sendKey(key, down)) return false;
    if (down) this.#heldKeys.add(key);
    else this.#heldKeys.delete(key);
    return true;
  }
  #sendKey(key, down) { return this.#sendInput("sendKey", key, down); }
  #sendPointer(x, y, mask, {width, height} = this.#stats) {
    const moveKey = mask < 8 && mask === this.#lastPosition.mask ? `mouse:${mask}:${width}:${height}` : undefined;
    if (!this.#queueInput("sendPointer", [x, y, mask, width, height], moveKey)) return false;
    this.#lastPosition = { x, y, mask, width, height };
    return true;
  }
  #position(e) {
    const r = this.#canvas.getBoundingClientRect(), { width, height } = this.#stats;
    if (!width || !height || !r.width || !r.height) return null;
    return { x: Math.min(width-1, Math.max(0, Math.floor((e.clientX-r.left)*width/r.width))),
             y: Math.min(height-1, Math.max(0, Math.floor((e.clientY-r.top)*height/r.height))), width, height };
  }
  #releaseInputs(closeOnFailure = true) {
    let safe = true;
    if (this.#run?.ready) {
      this.#cancelWorkerTouches();
      if (this.#run.digitizer && !this.#run.digitizer.releaseAll()) safe=false;
      for (const usage of this.#heldPhysicalKeys) if (!this.#sendInput("sendPhysicalKey", usage, false)) safe = false;
      for (const key of new Set([...this.#keys.values(), ...this.#heldKeys])) if (!this.#sendKey(key, false)) safe = false;
      const { x, y, mask } = this.#lastPosition;
      if (mask && !this.#sendPointer(x, y, 0, this.#lastPosition)) safe = false;
    }
    this.#keys.clear(); this.#heldKeys.clear(); this.#heldPhysicalKeys.clear(); this.#lastPosition.mask = 0;
    const pointer = this.#capturePointer.id; this.#capturePointer.id = null;
    try { if (pointer !== null && this.#canvas.hasPointerCapture(pointer)) this.#canvas.releasePointerCapture(pointer); } catch {}
    if (!safe && closeOnFailure && this.#run) this.#fail(this.#run, "Input release failed; session closed for safety");
  }
  #nativePointer(event, action) {
    if (this.#run?.worker && this.#run.digitizerMode !== "mouse" &&
        (event.pointerType === "pen" ? this.state.nativePen : event.pointerType === "touch" && this.state.nativeTouch)) {
      if (!this.#input) return true;
      if (action === "down") {
        this.#canvas.focus({ preventScroll: true });
        try { this.#canvas.setPointerCapture(event.pointerId); } catch { /* No capture for synthetic pointer tests. */ }
      }
      const point = this.#position(event);
      if (point) {
        const phase = { down: 1, move: event.pointerType === "pen" && !(event.buttons & 33) ? 5 : 2, up: 3, cancel: 4, leave: 6 }[action];
        if (event.pointerType === "pen" || phase < 5) this.sendDigitizerPointer(event, phase, point.x, point.y);
      }
      event.preventDefault();
      return true;
    }
    const d=this.#run?.digitizer;
    if (!d || !["touch","pen"].includes(event.pointerType) && !d.find(event.pointerId)) return false;
    if (!this.#input) return true;
    if (action==="down") this.#canvas.focus({preventScroll:true});
    if (action==="down" || action==="cancel" || action==="leave" || this.#focused()) {
      d.dispatch(event,action,this.#position(event));
      event.preventDefault();
    }
    return true;
  }
  #attachInput() {
    if (!this.#bindPointer) return;
    bindCanvasInput({ canvas: this.#canvas, signal: this.#canvasListeners.signal, keys: this.#keys, pointer: this.#capturePointer,
      canInput: () => this.#input, focused: () => this.#focused(), sendKey: (key, down) => this.#sendKey(key, down),
      sendPointer: (x, y, mask) => this.#sendPointer(x, y, mask), sendScroll: (x,y,unit,dx,dy,end) => this.sendScroll(x,y,unit,dx,dy,end), scrollCapabilities: () => this.scrollCapabilities, nativePointer: (event, phase) => this.#nativePointer(event, phase),
      position: event => this.#position(event), releaseInputs: () => this.#releaseInputs(),
      buttonMask: () => this.#lastPosition.mask, digitizer: () => this.#run?.digitizer,
      fail: message => { if (this.#run) this.#fail(this.#run, message); }, bindPointer: true });
  }
  // 以当前画面坐标发送按钮状态或一格滚轮事件。
  sendPointer(x, y, buttons = undefined, wheel = 0) {
    buttons ??= wheel ? this.#lastPosition.mask & 7 : 0;
    // 1. 将坐标限制在已解码的画面内。
    const { width, height } = this.#stats;
    if (!this.#input || !width || !height || !Number.isFinite(x) || !Number.isFinite(y) ||
        !integer(buttons, 0, 7) || ![0, 8, 16, 32, 64].includes(wheel)) return false;
    x = Math.min(width - 1, Math.max(0, Math.round(x)));
    y = Math.min(height - 1, Math.max(0, Math.round(y)));
    // 2. 发送按钮状态；滚轮和按钮释放失败时关闭会话。
    if (!this.#sendPointer(x, y, buttons | wheel)) {
      if ((this.#lastPosition.mask & ~buttons) && this.#run)
        this.#fail(this.#run, "Pointer release failed; session closed for safety");
      return false;
    }
    if (wheel && !this.#sendPointer(x, y, buttons)) {
      if (this.#run) this.#fail(this.#run, "Wheel release failed; session closed for safety");
      return false;
    }
    return true;
  }
  // 按顺序按下组合键，再逆序松开。
  sendKeys(keys) {
    // 1. 转换为 RFB 键名，忽略已经由物理键盘按住的键。
    if (!this.#input || !keys.length) return false;
    const keysyms = [...new Set(keys.map(key => keysym({ key })))];
    if (keysyms.includes(0)) return false;
    const held = new Set([...this.#keys.values(), ...this.#heldKeys]);
    const pressed = [];
    // 2. 发送组合键，并松开已成功按下的键。
    for (const key of keysyms) {
      if (!held.has(key)) {
        if (!this.#sendKey(key, true)) break;
        pressed.push(key);
      }
    }
    const complete = pressed.length === keysyms.filter(key => !held.has(key)).length;
    for (const key of pressed.reverse()) {
      if (!this.#sendKey(key, false)) {
        if (this.#run) this.#fail(this.#run, "Key release failed; session closed for safety");
        return false;
      }
    }
    return complete;
  }
  /** Send text only after explicit clipboard opt-in; does not touch navigator.clipboard. */
  sendClipboard(text) {
    const r = this.#run;
    if (!r?.ready || !r.clipboard || typeof text !== "string") return false;
    return this.#sendInput("sendClipboard", text);
  }
  sendClipboardContent({ text = "", png = null }) {
    const run = this.#run;
    if (!run?.ready || !run.clipboard || typeof text !== "string" || (png !== null && !(png instanceof Uint8Array))) return false;
    if (run.protocol !== "native") return !png?.length && this.sendClipboard(text);
    return this.#sendInput("sendClipboardContent", text, png ?? new Uint8Array());
  }
  /** Resolve only when the Native Session peer accepts the clipboard. */
  setClipboardContent({ text = "", png = null }) {
    const run = this.#run;
    if (!run?.ready || !run.clipboard || typeof text !== "string" || (png !== null && !(png instanceof Uint8Array))) {
      return Promise.reject(new DesktopError("clipboard-unavailable", "Clipboard is unavailable or invalid"));
    }
    if (run.protocol !== "native") return Promise.reject(new DesktopError("unsupported", "This operation requires a Native Session"));
    const args = [text, png ?? new Uint8Array()];
    if (run.worker) return this.#workerRequest(run, { kind: "input", method: "setClipboardContent", args });
    return new Promise((resolve, reject) => {
      if (run.pendingInputs.length >= maxPendingInput) {
        reject(new DesktopError("input-rejected", "Input queue exceeded its limit"));
        return;
      }
      run.pendingInputs.push(["setClipboardContent", args, undefined, undefined, { resolve, reject }]);
      this.#schedule(run);
    });
  }
  /** PNG of the last decoded framebuffer (cursor overlay excluded). */
  async capturePNG() {
    if (this.#destroyed) throw new DesktopError("closed", "Viewer has been destroyed");
    if (!this.#stats.sequence) return Promise.reject(new DesktopError("not-ready", "No decoded framebuffer"));
    if (this.#offscreen) {
      return new Promise((resolve, reject) => {
        const request = ++this.#captureID;
        this.#captures.set(request, { resolve, reject });
        try { this.#worker.postMessage({ kind: "capture", request }); }
        catch (error) { this.#captures.delete(request); reject(desktopError(error, "capture-failed")); }
      });
    }
    return new Promise((resolve, reject) => this.#canvas.toBlob(b => b ? resolve(b) : reject(new DesktopError("capture-failed", "PNG capture failed")), "image/png"))
      .catch(error => { throw desktopError(error, "capture-failed"); });
  }
  #fail(run, error) {
    const { code, message } = desktopError(error);
    this.#finish(run, "error", { code, message });
  }
  #finish(run, phase, error = null) {
    if (this.#run !== run || run.finishing) return;
    run.finishing=true;
    this.#releaseInputs(false);
    this.#run = null; this.#input = false; this.#restoreTouchAction();
    clearTimeout(run.congestionTimer); clearTimeout(run.deadlineTimer); clearInterval(run.sampleTimer);
    run.transportAbort?.abort();
    run.cancelStart?.(error ? desktopError(error) : abortError()); run.cancelStart = null;
    if (run.worker) {
      clearTimeout(run.closeTimer);
      for (const { reject } of run.requests.values()) reject(abortError());
      run.transport?.close();
      if (this.#worker === run.worker && run.started) this.#post(run, { kind: "closeSession" });
      if (!this.#offscreenPreview) this.#preview?.getContext("2d")?.clearRect(0, 0, this.#preview.width, this.#preview.height);
    }
    if (!run.worker) {
      run.clipboardPending?.reject(abortError());
      for (const [, , , , clipboard] of run.pendingInputs) clipboard?.reject(abortError());
      if (!run.socket) run.transport?.close();
    }
    if (run.socket) {
      run.socket.onopen = run.socket.onmessage = run.socket.onerror = run.socket.onclose = null;
      try { run.socket.close(); } catch { /* already closed */ }
    }
    try { if (run.id) { run.api.onChange(run.id, null); run.api.close(run.id); } } catch { /* runtime might have failed */ }
    if (run.packets) run.packets.length = run.queued = 0;
    run.reject?.(error ? desktopError(error) : abortError());
    run.resolve = run.reject = null;
    if (this.#cursorCtx) this.#cursorCtx.clearRect(0, 0, this.#cursor.width, this.#cursor.height);
    if (run.opts?.keepLastFrameOnDisconnect === false && !run.replacingPicture) this.#clearView();
    this.#phase(phase, error);
  }
  /** Stop the current transport/session, leave the last decoded frame available. */
  stop() { if (this.#run) this.#finish(this.#run, "disconnected"); }
  /** Final cleanup for framework unmount. Create a new instance to mount again. */
  destroy() {
    if (this.#destroyed) return;
    this.stop(); this.#destroyed = true; this.#listeners.abort(); this.#canvasListeners.abort();
    this.#worker?.terminate();
    for (const { reject } of this.#captures.values()) reject(abortError());
    this.#captures.clear();
  }
}
