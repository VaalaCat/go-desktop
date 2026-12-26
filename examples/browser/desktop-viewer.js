// Framework-independent exact RFB / native Session canvas viewer.
// Import the module without starting a connection; every start is explicit.
let runtimePromise;
let runtimeFailure;
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
const localAsset = name => new URL(name, import.meta.url);
const integer = (n, min, max) => Number.isSafeInteger(n) && n >= min && n <= max;
const abortError = () => new DOMException("Viewer stopped", "AbortError");

/** Load one shared Go/WASM runtime. The matching wasm_exec.js is local. */
export function loadGoDesktop({ wasmURL = localAsset("./go-desktop-browser.wasm"),
                                 runtimeURL = localAsset("./wasm_exec.js") } = {}) {
  if (runtimeFailure) return Promise.reject(runtimeFailure);
  if (globalThis.GoDesktop?.abiVersion === 1) return Promise.resolve(globalThis.GoDesktop);
  if (runtimePromise) return runtimePromise;
  runtimePromise = (async () => {
    if (typeof globalThis.Go !== "function") {
      await new Promise((resolve, reject) => {
        const script = document.createElement("script");
        script.src = runtimeURL;
        script.onload = resolve;
        script.onerror = () => { script.remove(); reject(new Error("Cannot load Go WASM runtime")); };
        document.head.append(script);
      });
    }
    const go = new globalThis.Go();
    const response = await fetch(wasmURL, { credentials: "same-origin" });
    if (!response.ok) throw new Error("Cannot load browser WASM (" + response.status + ")");
    // Some local static servers do not set application/wasm correctly.
    const result = typeof WebAssembly.instantiateStreaming === "function" &&
      response.headers.get("content-type")?.includes("application/wasm")
      ? await WebAssembly.instantiateStreaming(response, go.importObject)
      : await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject);
    void go.run(result.instance).then(() => {
      runtimeFailure = new Error("Go WASM runtime exited");
    }, error => { runtimeFailure = new Error("Go WASM runtime failed", { cause: error }); });
    for (let i = 0; i < 100 && !globalThis.GoDesktop; i++) {
      if (runtimeFailure) throw runtimeFailure;
      await delay(10);
    }
    if (globalThis.GoDesktop?.abiVersion !== 1) throw new Error("Unsupported go-desktop WASM ABI");
    return globalThis.GoDesktop;
  })().catch(error => { runtimePromise = undefined; throw error; });
  return runtimePromise;
}

const specialKeys = {
  Backspace: 0xff08, Tab: 0xff09, Enter: 0xff0d, Escape: 0xff1b,
  Home: 0xff50, ArrowLeft: 0xff51, ArrowUp: 0xff52, ArrowRight: 0xff53,
  ArrowDown: 0xff54, PageUp: 0xff55, PageDown: 0xff56, End: 0xff57,
  Insert: 0xff63, Delete: 0xffff, Pause: 0xff13, PrintScreen: 0xff61,
  CapsLock: 0xffe5, NumLock: 0xff7f, ScrollLock: 0xff14, ContextMenu: 0xff67,
};
const modifiers = { Shift: [0xffe1, 0xffe2], Control: [0xffe3, 0xffe4],
  Alt: [0xffe9, 0xffea], Meta: [0xffeb, 0xffec], AltGraph: [0xfe03, 0xfe03] };
function keysym(event) {
  if (event.isComposing || event.key === "Dead" || event.key === "Unidentified") return 0;
  if (modifiers[event.key]) return modifiers[event.key][event.location === 2 ? 1 : 0];
  if (specialKeys[event.key]) return specialKeys[event.key];
  if (/^F([1-9]|1[0-9]|2[0-4])$/.test(event.key)) return 0xffbd + Number(event.key.slice(1));
  const characters = [...event.key];
  if (characters.length !== 1) return 0;
  const code = characters[0].codePointAt(0);
  if (code < 0x20 || code === 0x7f) return 0;
  return code <= 0xff ? code : 0x01000000 | code;
}
const mouseButtons = buttons => (buttons & 1) | ((buttons & 2) << 1) | ((buttons & 4) >> 1);
const littleEndian = new Uint8Array(new Uint32Array([1]).buffer)[0] === 1;

function websocketURL(value, allowCrossOrigin, allowSameOriginPlaintext) {
  const url = new URL(value ?? "/vnc", location.href);
  if (url.protocol === "http:") url.protocol = "ws:";
  if (url.protocol === "https:") url.protocol = "wss:";
  if (!["ws:", "wss:"].includes(url.protocol) || url.username || url.password || url.hash)
    throw new Error("Invalid WebSocket endpoint (no URL credentials)");
  if (location.protocol === "https:" && url.protocol !== "wss:") throw new Error("HTTPS requires WSS");
  const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
  const origin = new URL(url);
  origin.protocol = url.protocol === "wss:" ? "https:" : "http:";
  if (url.protocol === "ws:" && !loopback && !(allowSameOriginPlaintext && origin.origin === location.origin))
    throw new Error("Nonlocal desktop endpoints require WSS");
  if (!allowCrossOrigin && origin.origin !== location.origin) throw new Error("Cross-origin endpoint requires explicit opt-in");
  return url.href;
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
        throw new Error("Digitizer mapping is stale or invalid");
      // If a permission/target changes while the query is in flight, do not
      // dispatch a partially admitted gesture. No phase has been submitted yet.
      const records = this.run.pendingInputs.filter(entry => entry[2]?.binding === b).map(entry => entry[2]);
      if (b.peakTouches > c.MaxTouches ||
          records.some(v => v.kind === "pen" && !c.Pen))
        throw new Error("Remote digitizer does not support this gesture");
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
      this.report(error instanceof Error ? error.message : String(error));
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
    if (this.run.pendingInputs.length >= maxPendingInput) {
      this.fail("Digitizer input queue exceeded its limit; session closed for safety");
      return false;
    }
    const record = { ...p, position:{ ...position }, binding:b, phase };
    const entry = [null, null, record];
    if (b.info) this.encodeEntry(entry);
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
    Object.assign(p, { position:{...position}, pressure:event.pressure, tiltX:event.tiltX, tiltY:event.tiltY,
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
  #canvas; #cursor; #ctx; #cursorCtx; #shape; #shapeCtx;
  #run = null; #destroyed = false; #listeners = new AbortController();
  #input = false; #touchAction; #keys = new Map(); #pointer = null; #lastPosition = { x: 0, y: 0, mask: 0, width: 0, height: 0 };
  #state = { phase: "idle", error: "", inputEnabled: false, digitizerMode: "mouse", nativeTouch: false, nativePen: false };
  #stats = { width: 0, height: 0, sequence: 0, receivedBytes: 0, sentBytes: 0, inputEvents: 0, pixelBytes: 0, pixelRects: 0, fullFrames: 0 };

  constructor({ canvas, cursorCanvas = null, bindPointer = true }) {
    super();
    if (!(canvas instanceof HTMLCanvasElement) || (cursorCanvas !== null && !(cursorCanvas instanceof HTMLCanvasElement)) || cursorCanvas === canvas)
      throw new TypeError("Provide a framebuffer canvas and optional separate cursor canvas");
    this.#canvas = canvas; this.#cursor = cursorCanvas;
    this.#ctx = canvas.getContext("2d", { alpha: false });
    this.#cursorCtx = cursorCanvas?.getContext("2d") ?? null;
    if (!this.#ctx || (cursorCanvas && !this.#cursorCtx)) throw new Error("Canvas2D is unavailable");
    this.#shape = document.createElement("canvas"); this.#shapeCtx = this.#shape.getContext("2d");
    canvas.tabIndex = 0;
    this.#attachInput(bindPointer);
  }
  get state() { return { ...this.#state }; }
  get stats() { return { ...this.#stats }; }
  #emit(type, detail) { this.dispatchEvent(new CustomEvent(type, { detail })); }
  #phase(phase, error = "") {
    this.#state = { phase, error, inputEnabled: this.#input, digitizerMode:this.#run?.digitizerMode ?? this.#state.digitizerMode,
      nativeTouch:!!this.#run?.digitizer?.touch, nativePen:!!this.#run?.digitizer?.pen };
    this.#emit("state", this.state);
  }
  #emitStats() { this.#emit("stats", this.stats); }
  #clearView() {
    this.#canvas.width = this.#canvas.height = 1;
    if (this.#cursor) this.#cursor.width = this.#cursor.height = 1;
    this.#stats = { width: 0, height: 0, sequence: 0, receivedBytes: 0, sentBytes: 0, inputEvents: 0, pixelBytes: 0, pixelRects: 0, fullFrames: 0 };
    this.#emitStats();
  }

  /**
   * Start a fresh session; resolves when the protocol handshake is ready.
   * RFB requires password or explicit allowTrustedNone. Native Session always
   * requires explicit trust and never uses the VNC password protocol.
   */
  async start(options = {}) {
    if (this.#destroyed) throw new Error("Viewer has been destroyed");
    this.stop(); this.#clearView();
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
      throw new Error("Invalid viewer options");
    if (protocol === "native" && (!allowTrustedNone || password))
      throw new Error("Native Session requires an explicitly trusted stream (no VNC password)");
    if (protocol === "rfb" && !password && !allowTrustedNone)
      throw new Error("Enter a VNC password, or explicitly allow a local trusted demo");
    if (password && (typeof password !== "string" || new TextEncoder().encode(password).length > 8 || password.includes("\0")))
      throw new Error("VNC password must be 1–8 non-NUL bytes");
    const jpegQuality = options.jpegQuality ?? 0;
    if (!Number.isInteger(jpegQuality) || jpegQuality<0 || jpegQuality>100 || (jpegQuality>0 && protocol!=="rfb"))
      throw new Error("VNC JPEG quality must be 0–100 and is available only for RFB");
    const endpoint = websocketURL(url ?? (protocol === "native" ? "/session" : "/vnc"), allowCrossOrigin, allowSameOriginPlaintext);
    const endpointURL = new URL(endpoint);
    const pageSocketOrigin = location.origin.replace(/^http/, "ws");
    if (protocol === "rfb" && !password && !["localhost", "127.0.0.1", "[::1]"].includes(endpointURL.hostname) &&
        !(allowSameOriginPlaintext && endpointURL.origin === pageSocketOrigin))
      throw new Error("Passwordless RFB is only allowed for an explicit loopback demo");
    const run = { api: null, id: 0, socket: null, packets: [], pendingInputs: [], queued: 0, timer: null, ready: false,
      deadline: performance.now() + timeoutMs, maxQueuedBytes, maxBufferedBytes, maxPixels, clipboard,
      pixels: new Uint8Array(0), image: null, rgba: new Uint8ClampedArray(0), cursorID: -1, cursorX: -1, cursorY: -1, cursorVisible: false,
      cursorBytes: new Uint8Array(0), cursorShapeID: -1, clipboardSequence: 0, out: new Uint8Array(65536), resolve: null, reject: null, cancelStart: null, deadlineTimer: null,
      inputAllowed: protocol === "rfb" || options.enableInput === true, digitizerMode, forwardTouchPressure, digitizer:null };
    if (digitizerMode === "native") run.digitizer = new ViewerDigitizer(run,{
      rendered:()=>this.stats, current:()=>this.#run===run,
      report:message=>this.#emit("operationerror",{message}), fail:message=>this.#fail(run,message),
      schedule:()=>this.#schedule(run,0), immediateAccepted:()=>{this.#stats.inputEvents++;},
      capture:id=>{try{this.#canvas.setPointerCapture(id);}catch{}},
      releaseCapture:id=>{try{if(this.#canvas.hasPointerCapture(id))this.#canvas.releasePointerCapture(id);}catch{}},
    });
    this.#run = run; this.#phase("loading");
    if (this.#run !== run) throw abortError();
    const canceled = new Promise((_, reject) => { run.cancelStart = reject; });
    run.deadlineTimer = setTimeout(() => this.#fail(run, "Viewer startup timed out"), timeoutMs);
    try {
      run.api = await Promise.race([api ? Promise.resolve(api) : loadGoDesktop({ wasmURL, runtimeURL }), canceled]);
      run.cancelStart = null;
      if (this.#run !== run) throw abortError();
      if (run.api.abiVersion !== 1) throw new Error("Unsupported go-desktop WASM ABI");
      const flags = (this.#cursor ? 1 : 0) | (clipboard ? 2 : 0);
      const rfbOptions = jpegQuality > 0
        ? {cursor:!!this.#cursor,clipboard,continuousUpdates,jpegQuality}
        : (flags | (continuousUpdates ? 4 : 0));
      if (protocol === "native") {
        // Native input is negotiated only if explicitly requested by the host.
        run.id = run.api.createNativeClient(capacity, maxPixels, true, flags | (options.enableInput === true ? 4 : 0));
      } else if (password) {
        if (typeof run.api.createClientWithPassword !== "function") throw new Error("This WASM build lacks authenticated RFB support");
        run.id = run.api.createClientWithPassword(capacity, maxPixels, password, rfbOptions);
      } else {
        run.id = run.api.createClientWithOptions(capacity, maxPixels, true, rfbOptions);
      }
      if (!run.id) throw new Error("WASM session initialization failed");
      const socket = run.socket = socketFactory(endpoint);
      socket.binaryType = "arraybuffer";
      this.#phase("connecting");
      if (this.#run !== run) throw abortError();
      return await new Promise((resolve, reject) => {
        run.resolve = resolve; run.reject = reject;
        socket.onmessage = event => {
          if (this.#run !== run) return;
          if (!(event.data instanceof ArrayBuffer)) { this.#fail(run, "Expected binary WebSocket message"); return; }
          const data = new Uint8Array(event.data);
          if (!data.length) return;
          if (data.length > run.maxQueuedBytes - run.queued || run.packets.length >= 4096) {
            this.#fail(run, "Receive backpressure limit exceeded"); return;
          }
          run.packets.push(data); run.queued += data.length; this.#stats.receivedBytes += data.length;
        };
        socket.onerror = () => this.#fail(run, "WebSocket connection failed");
        socket.onclose = () => {
          if (this.#run !== run) return;
          if (run.ready) this.#finish(run, "disconnected");
          else {
            run.socketClosed = true;
            this.#schedule(run, 0);
          }
        };
        socket.onopen = () => this.#schedule(run, 0);
        this.#schedule(run, 0);
      });
    } catch (error) {
      if (this.#run === run) this.#fail(run, error instanceof Error ? error.message : String(error));
      throw error;
    }
  }
  #schedule(run, ms) {
    if (this.#run !== run || run.timer !== null) return;
    run.timer = setTimeout(() => { run.timer = null; this.#pump(run); }, ms);
  }
  #pump(run) {
    if (this.#run !== run) return;
    try {
      if (!run.ready && performance.now() > run.deadline) throw new Error("Protocol handshake timed out");
      if (runtimeFailure) throw runtimeFailure;
      const a = run.api, id = run.id, socket = run.socket;
      if (socket.readyState === 1 || run.socketClosed) {
        // Preserve every accepted/unaccepted suffix; never drop bytes.
        for (let i = 0; i < 32 && run.packets.length; i++) {
          const p = run.packets[0], n = a.feed(id, p);
          if (!integer(n, 0, p.length)) throw new Error(a.status(id)?.error || "WASM input stream closed");
          run.queued -= n;
          if (n === p.length) run.packets.shift();
          else { if (n) run.packets[0] = p.subarray(n); break; }
        }
        // WebSocket 关闭后，先交付最后收到的握手数据，再交付 EOF。
        if (run.socketClosed && !run.packets.length && !run.endedInput) {
          run.endedInput = true;
          if (typeof a.endInput !== "function") throw new Error(a.status(id)?.error || "WebSocket closed during handshake");
          a.endInput(id);
        }
      }
      if (socket.readyState === 1) {
        for (let i = 0; i < 16 && socket.bufferedAmount < run.maxBufferedBytes; i++) {
          const available = run.maxBufferedBytes - socket.bufferedAmount;
          const out = run.out.subarray(0, Math.min(available, run.out.length));
          const n = a.drain(id, out);
          if (!integer(n, 0, out.length)) throw new Error("WASM output stream closed");
          if (!n) break;
          socket.send(out.subarray(0, n)); this.#stats.sentBytes += n;
        }
      }
      const state = a.status(id);
      if (!state || state.status === 4 || state.status === 3) throw new Error(state?.error || "Protocol session closed");
      if (state.status === 2 && !run.ready) {
        if (run.socketClosed) throw new Error("WebSocket closed during handshake");
        run.ready = true; run.digitizer?.negotiate(); clearTimeout(run.deadlineTimer); this.#phase("ready");
        run.resolve?.(); run.resolve = run.reject = null;
        if (this.#run !== run) return;
      }
      if (run.ready) {
        for (let i = 0; i < 128 && run.pendingInputs.length; i++) {
          const [method, args, record] = run.pendingInputs[0];
          if (!method) break; // pending digitizer geometry; keep pumping transport
          const result = a[method](id, ...args);
          if (result === -3) break;
          run.pendingInputs.shift();
          if (result !== 0) throw new Error("Queued input was rejected");
          if (record) run.digitizer.accepted(record);
          if (method !== "sendClipboard") this.#stats.inputEvents++;
        }
        for (let message; (message = a.takeOperationError(id)) !== null;) {
          this.#emit("operationerror", { message });
          if (this.#run !== run) return;
          // Input errors are asynchronous and not tagged to the originating
          // event. Once a true digitizer phase was admitted, an unknown
          // failure could leave a held contact. Close/reset rather than replay.
          if (run.digitizer?.hasSent) throw new Error("Native digitizer input state uncertain: "+message);
        }
        this.#renderFrame(run);
        this.#renderCursor(run);
        if (run.clipboard) {
          const clip = a.clipboardSnapshot(id);
          if (clip?.sequence && clip.sequence !== run.clipboardSequence) {
            run.clipboardSequence = clip.sequence;
            this.#emit("clipboard", { sequence: clip.sequence, text: clip.text });
          }
        }
      }
      this.#emitStats();
      this.#schedule(run, run.queued || state.outputReady || run.pendingInputs.length ? 4 : 20);
    } catch (error) { this.#fail(run, error instanceof Error ? error.message : String(error)); }
  }
  #frameLayout(info, maxPixels) {
    if (!info || !integer(info.width, 1, 65535) || !integer(info.height, 1, 65535) ||
        info.width * info.height > maxPixels || !integer(info.stride, info.width * 4, 64 << 20) ||
        !integer(info.stride * info.height, 1, 64 << 20)) throw new Error("Invalid framebuffer layout");
    return info.stride * info.height;
  }
  #resizeFrame(run, width, height) {
    if (width === this.#canvas.width && height === this.#canvas.height) return true;
    if (this.#stats.sequence && run.digitizer && !run.digitizer.nativeCoordinates) {
      if (!run.digitizer.releaseAll()) return false;
      run.digitizer.penHover=null;
    }
    this.#canvas.width = width; this.#canvas.height = height;
    if (this.#cursor) { this.#cursor.width = width; this.#cursor.height = height; }
    run.image = null;
    run.cursorID = -1;
    return true;
  }
  #completeFrame(width, height, sequence, bytes, rects, full) {
    this.#stats.pixelBytes += bytes;
    this.#stats.pixelRects += rects;
    this.#stats.fullFrames += full ? 1 : 0;
    Object.assign(this.#stats, { width, height, sequence });
    this.#emit("frame", { width, height, sequence });
  }
  #renderFrame(run) {
    const a = run.api, id = run.id, info = a.frameInfo(id);
    if (!info?.sequence || info.sequence === this.#stats.sequence) return;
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
    if (actual.bytes !== size || size > run.pixels.length) throw new Error("Incomplete framebuffer snapshot");
    const { width, height, stride, sequence } = actual;
    if (!this.#resizeFrame(run, width, height)) return;
    if (!run.image) run.image = this.#ctx.createImageData(width, height);
    rgbaCopy(run.pixels, run.image, stride);
    this.#ctx.putImageData(run.image, 0, 0);
    this.#completeFrame(width, height, sequence, size, 1, true);
  }
  #renderDelta(run, info) {
    const { width: oldWidth, height: oldHeight, sequence: last } = this.#stats;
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
      throw new Error("Invalid framebuffer delta");
    let total = 0;
    for (const r of rects) {
      if (!integer(r.x, 0, width-1) || !integer(r.y, 0, height-1) ||
          !integer(r.width, 1, width-r.x) || !integer(r.height, 1, height-r.y))
        throw new Error("Invalid framebuffer delta rectangle");
      total += r.width * r.height * 4;
    }
    if (total !== bytes || (full && bytes !== size)) throw new Error("Incomplete framebuffer delta");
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
    this.#completeFrame(width, height, sequence, bytes, rects.length, full);
  }
  #renderCursor(run) {
    if (!this.#cursorCtx) return;
    const a = run.api, id = run.id, cur = a.cursorInfo(id);
    if (!cur || (cur.shapeId === run.cursorID && cur.x === run.cursorX && cur.y === run.cursorY && cur.visible === run.cursorVisible)) return;
    if (cur.visible && cur.shapeId !== run.cursorShapeID && cur.width && cur.height) {
      if (!integer(cur.width, 1, 512) || !integer(cur.height, 1, 512)) throw new Error("Invalid cursor layout");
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
    if (enabled && (!this.#run?.ready || !this.#run.inputAllowed)) throw new Error("Connect with input capability before enabling input");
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
  #sendInput(method, ...args) {
    const r = this.#run;
    if (!r?.ready) return false;
    try {
      const result = r.pendingInputs.length ? -3 : r.api[method](r.id, ...args);
      if (result === -3) {
        if (r.pendingInputs.length >= maxPendingInput) { this.#fail(r,"Input queue exceeded its limit; session closed for safety"); return false; }
        r.pendingInputs.push([method, args]); return true;
      }
      if (result !== 0) return false;
    } catch { return false; }
    if (method !== "sendClipboard") this.#stats.inputEvents++;
    return true;
  }
  #sendKey(key, down) { return this.#sendInput("sendKey", key, down); }
  #sendPointer(x, y, mask, {width, height} = this.#stats) {
    if (!this.#sendInput("sendPointer", x, y, mask, width, height)) return false;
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
      if (this.#run.digitizer && !this.#run.digitizer.releaseAll()) safe=false;
      for (const key of this.#keys.values()) if (!this.#sendKey(key, false)) safe = false;
      const { x, y, mask } = this.#lastPosition;
      if (mask && !this.#sendPointer(x, y, 0, this.#lastPosition)) safe = false;
    }
    this.#keys.clear(); this.#lastPosition.mask = 0;
    const pointer = this.#pointer; this.#pointer = null;
    try { if (pointer !== null && this.#canvas.hasPointerCapture(pointer)) this.#canvas.releasePointerCapture(pointer); } catch {}
    if (!safe && closeOnFailure && this.#run) this.#fail(this.#run, "Input release failed; session closed for safety");
  }
  #nativePointer(event, action) {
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
  #attachInput(bindPointer) {
    const signal = this.#listeners.signal, canvas = this.#canvas;
    const on = (name, fn, options = {}) => canvas.addEventListener(name, fn, { ...options, signal });
    on("keydown", event => {
      if (!this.#input || !this.#focused()) return;
      const id = event.code || event.key, key = this.#keys.get(id) || keysym(event);
      if (!key) return;
      if (this.#keys.has(id)) { event.preventDefault(); return; }
      if (this.#sendKey(key, true)) { this.#keys.set(id, key); event.preventDefault(); }
    });
    on("keyup", event => {
      const id = event.code || event.key, key = this.#keys.get(id);
      if (!key) return;
      if (!this.#sendKey(key, false) && this.#run) this.#fail(this.#run, "Key release failed; session closed for safety");
      this.#keys.delete(id); event.preventDefault();
    });
    on("blur", () => this.#releaseInputs());
    window.addEventListener("blur", () => this.#releaseInputs(), { signal });
    document.addEventListener("visibilitychange", () => { if (document.hidden) this.#releaseInputs(); }, { signal });
    window.addEventListener("pagehide", () => this.stop(), { signal });
    if (!bindPointer) return;
    on("pointerdown", event => {
      if (this.#nativePointer(event,"down")) return;
      if (!this.#input || !event.isPrimary) return;
      const p = this.#position(event); if (!p) return;
      canvas.focus({ preventScroll: true });
      const mask = mouseButtons(event.buttons & 7);
      if (this.#sendPointer(p.x, p.y, mask)) {
        this.#pointer = event.pointerId;
        try { canvas.setPointerCapture(event.pointerId); } catch { /* no capture for synthetic events */ }
        event.preventDefault();
      }
    });
    on("pointermove", event => {
      if (this.#nativePointer(event,"move")) return;
      if (!this.#input || !this.#focused() || !event.isPrimary || (this.#pointer !== null && this.#pointer !== event.pointerId)) return;
      const p = this.#position(event); if (p) this.#sendPointer(p.x, p.y, mouseButtons(event.buttons & 7));
    });
    on("pointerup", event => {
      if (this.#nativePointer(event,"up")) return;
      if (!this.#input || !event.isPrimary) return;
      const p = this.#position(event), mask = mouseButtons(event.buttons & 7);
      if (p && !this.#sendPointer(p.x, p.y, mask) && this.#run) {
        this.#fail(this.#run, "Pointer release failed; session closed for safety"); return;
      }
      if (!mask && this.#pointer !== null) {
        const pointer = this.#pointer; this.#pointer = null;
        if (canvas.hasPointerCapture(pointer)) canvas.releasePointerCapture(pointer);
      }
      event.preventDefault();
    });
    on("pointerleave", event => { this.#nativePointer(event,"leave"); });
    on("pointercancel", event => { if (!this.#nativePointer(event,"cancel")) this.#releaseInputs(); });
    on("lostpointercapture", event => {
      const d=this.#run?.digitizer;
      const b=d?.find(event.pointerId);
      if (b) { if (b.local.get(event.pointerId)?.down) d.cancel(event.pointerId); }
      else if (this.#pointer !== null && (!d || !["touch","pen"].includes(event.pointerType))) this.#releaseInputs();
    });
    on("contextmenu", event => { if (this.#input && this.#focused()) event.preventDefault(); });
    on("wheel", event => {
      if (!this.#input || !this.#focused()) return;
      const p = this.#position(event); if (!p) return;
      const bit = Math.abs(event.deltaY) >= Math.abs(event.deltaX)
        ? (event.deltaY < 0 ? 8 : event.deltaY > 0 ? 16 : 0)
        : (event.deltaX < 0 ? 32 : event.deltaX > 0 ? 64 : 0);
      if (!bit) return;
      const base = this.#lastPosition.mask & 7;
      if (this.#sendPointer(p.x, p.y, base | bit)) {
        if (!this.#sendPointer(p.x, p.y, base) && this.#run) this.#fail(this.#run, "Wheel release failed; session closed for safety");
        event.preventDefault();
      }
    }, { passive: false });
  }
  // 以当前画面坐标发送按钮状态或一格滚轮事件。
  sendPointer(x, y, buttons = 0, wheel = 0) {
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
    const held = new Set(this.#keys.values());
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
  /** PNG of the last decoded framebuffer (cursor overlay excluded). */
  capturePNG() {
    if (!this.#stats.sequence) return Promise.reject(new Error("No decoded framebuffer"));
    return new Promise((resolve, reject) => this.#canvas.toBlob(b => b ? resolve(b) : reject(new Error("PNG capture failed")), "image/png"));
  }
  #fail(run, message) { this.#finish(run, "error", message); }
  #finish(run, phase, error = "") {
    if (this.#run !== run || run.finishing) return;
    run.finishing=true;
    this.#releaseInputs(false);
    this.#run = null; this.#input = false; this.#restoreTouchAction();
    clearTimeout(run.timer); clearTimeout(run.deadlineTimer);
    run.cancelStart?.(error ? new Error(error) : abortError()); run.cancelStart = null;
    if (run.socket) {
      run.socket.onopen = run.socket.onmessage = run.socket.onerror = run.socket.onclose = null;
      try { run.socket.close(); } catch { /* already closed */ }
    }
    try { if (run.id) run.api.close(run.id); } catch { /* runtime might have failed */ }
    run.packets.length = run.queued = 0;
    run.reject?.(error ? new Error(error) : abortError());
    run.resolve = run.reject = null;
    if (this.#cursorCtx) this.#cursorCtx.clearRect(0, 0, this.#cursor.width, this.#cursor.height);
    this.#phase(phase, error);
  }
  /** Stop the current transport/session, leave the last decoded frame available. */
  stop() { if (this.#run) this.#finish(this.#run, "disconnected"); }
  /** Final cleanup for framework unmount. Create a new instance to mount again. */
  destroy() {
    if (this.#destroyed) return;
    this.stop(); this.#destroyed = true; this.#listeners.abort();
  }
}
