// Exercise the public DesktopViewer and its real Worker queue in Node with a fixture WASM ABI.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { once } from "node:events";
import { setTimeout as tick } from "node:timers/promises";
import vm from "node:vm";
import { DesktopError, DesktopViewer } from "./desktop-viewer.js";

const source = await readFile(new URL("./desktop-worker.js", import.meta.url), "utf8");
const probed = [], received = [], drained = [], ended = [], touches = [], pens = [], extensions = [], clipboardWrites = [];
const png = Uint8Array.of(137, 80, 78, 71);
const geometry = { Generation: "1", Revision: "2", Size: { X: 64, Y: 64 } };
const capabilities = { MaxTouches: 2, TouchPressure: true, Pen: true, PenPressure: true, PenTilt: true, PenHover: true };
const mask = [1, 2, 3, 4, 5, 6, 7, 25, 31, 32, 36, 39, 40, 46, 48, 49].reduce((sum, bit) => sum + 2 ** bit, 0);
let creation, postedClipboard = false, nextVisual = { sequence: "42", width: 64, height: 64 }, extension, pictureFirst = true;
const geometryQueries = [], pendingVisuals = [], painted = [];
let finishVideo, finishRaster, acknowledgeFrame;
class VideoDecoderFixture {
  static isConfigSupported(config) { probed.push(config.codec); return { supported: true }; }
  constructor({ output }) { this.output = output; }
  configure() {}
  close() { this.state = "closed"; }
  decode({ timestamp }) { finishVideo = () => this.output({ timestamp, kind: "video", close() {} }); }
}
const digitizerRPC = new EventTarget();
let workers = 0;
let blockPointer = true, blockDigitizer = false;
const hardwareInputs = [];
const output = new Set([0, 1, 2]);
let changed;
const sdk = {
  onChange(_, callback) { changed = callback; },
  abiVersion: 1, sessionVersion: () => 7,
  createNativeClient: () => 1,
  feed: (_, bytes) => bytes.length,
  drain: () => 0,
  frameInfo: () => ({ sequence: 1, width: 64, height: 64, stride: 256 }),
  copyFrameSnapshot: () => ({ sequence: 1, width: 64, height: 64, stride: 256, bytes: 16384 }),
  createNativeLaneClient(...args) { creation = args; return 1; },
  status: () => ({ status: 2 }), desktopCapabilities: () => mask, nativeExtensionFeatures: () => 31,
  nativeLaneState: () => ({ closed: false }),
  feedNativeLane(_, lane, bytes) {
    received.push([lane, [...bytes]]);
    if (lane === 1 && pictureFirst) { pictureFirst = false; return 1; }
    return bytes.length;
  },
  drainNativeLane(_, lane, bytes) {
    if (!output.delete(lane)) return 0;
    bytes[0] = lane;
    return 1;
  },
  endNativeLane(_, lane) { ended.push(lane); return 0; },
  close() {},
  nextVisual() {
    if (pendingVisuals.length) return pendingVisuals.shift();
    if (!nextVisual) return null;
    const visual = nextVisual;
    nextVisual = undefined;
    return { ...visual, rects: [], isFullFrame: true };
  },
  cursorInfo: () => null,
  takeOperationError: () => null,
  nativeClipboardSnapshot() {
    if (postedClipboard) return null;
    postedClipboard = true;
    return { sequence: 3, text: "PNG from peer", png };
  },
  sendClipboardContent(_, text, png) { clipboardWrites.push({ text, png }); return 0; },
  setClipboardContent(_, text, png) {
    clipboardWrites.push({ text, png });
    if (text === "reject") return Promise.reject(Object.assign(new Error("Remote refused the clipboard"), { code: "denied" }));
    if (text === "disconnect") return new Promise(() => {});
    return Promise.resolve();
  },
  nativeDigitizer(_, sequence) {
    geometryQueries.push(sequence);
    digitizerRPC.dispatchEvent(new Event("query"));
    return Promise.resolve({ Geometry: geometry, Capabilities: capabilities });
  },
  sendPointer(_, ...args) { if (blockPointer) return -3; hardwareInputs.push(["pointer", ...args.slice(0, 3)]); return 0; },
  sendKey(_, ...args) { hardwareInputs.push(["key", ...args]); return 0; },
  sendPhysicalKey(_, ...args) { hardwareInputs.push(["physical", ...args]); return 0; },
  typeText(_, text) { hardwareInputs.push(["text", text]); return 0; },
  sendTouchFrame(_, json) { if (blockDigitizer) return -3; touches.push(JSON.parse(json)); return 0; },
  sendPenEvent(_, json) { if (blockDigitizer) return -3; pens.push(JSON.parse(json)); return 0; },
  beginNativeExtension(_, metadata, data) {
    const request = JSON.parse(metadata);
    extensions.push(request.operation);
    queueMicrotask(() => changed?.());
    extension = { metadata: JSON.stringify({ ok: true, value: request.operation }), data };
    return 0;
  },
  takeNativeExtension() { const result = extension; extension = undefined; return result; },
};

class Canvas extends EventTarget {
  width = 1; height = 1;
  getContext() { return { clearRect() {}, createImageData: (width, height) => ({ width, height, data: new Uint8ClampedArray(width * height * 4) }),
    drawImage(image, x, y, w, h) { painted.push([image.kind, x, y, w, h]); },
    putImageData(image, x, y) { painted.push(["rgba", x, y, image.width, image.height]); } }; }
}
class WorkerFixture {
  constructor() {
    workers++;
    const self = { GoDesktop: sdk, VideoDecoder: VideoDecoderFixture };
    this.receive = self;
    this.timers = new Set();
    vm.runInNewContext(source, {
      self, Uint8Array, queueMicrotask, Blob, VideoDecoder: VideoDecoderFixture,
      EncodedVideoChunk: class { constructor(data) { Object.assign(this, data); } },
      createImageBitmap: () => new Promise(resolve => { finishRaster = () => resolve({ kind: "jpeg", close() {} }); }),
      setTimeout: (fn, ms) => { const id = setTimeout(() => { this.timers.delete(id); fn(); }, ms); this.timers.add(id); return id; },
      clearTimeout,
      postMessage: data => queueMicrotask(() => this.onmessage?.({ data })),
    });
  }
  postMessage(data) {
    const deliver = () => queueMicrotask(() => this.receive.onmessage({ data }));
    if (data.kind === "frame-drawn" && finishVideo && !acknowledgeFrame) acknowledgeFrame = deliver;
    else deliver();
  }
  terminate() { this.onmessage = null; for (const timer of this.timers) clearTimeout(timer); }
}
Object.assign(globalThis, {
  HTMLCanvasElement: Canvas, Worker: WorkerFixture, window: new EventTarget(), location: new URL("http://localhost/"),
  ImageData: class { constructor(data, width, height) { Object.assign(this, { data, width, height }); } },
  document: Object.assign(new EventTarget(), { createElement: () => new Canvas() }),
});
const viewer = new DesktopViewer({ canvas: new Canvas(), bindPointer: false });
let deliver, closeLane;
const transport = {
  lanes: ["control", "picture", "preview"],
  onData(handler) { deliver = handler; }, onClose(handler) { closeLane = handler; }, close() {},
  send(lane, data) { drained.push([lane, [...data]]); },
};
try {
  const clipboard = once(viewer, "clipboard"), frame = once(viewer, "frame");
  const firstPrefetch = once(digitizerRPC, "query", { signal: AbortSignal.timeout(2000) });
  await viewer.start({ protocol: "native", allowTrustedNone: true, enableInput: true, clipboard: true,
    transportFactory(context) {
      assert.equal(viewer.sessionVersion, 7);
      assert.equal(context.sessionVersion, 7);
      assert.equal(context.abiVersion, 1);
      assert.equal(context.protocol, "native");
      assert.deepEqual(context.lanes, ["control"]);
      return transport;
    },
  });
  viewer.setInputEnabled(true);
  await frame;
  await firstPrefetch;
  assert.deepEqual(geometryQueries, ["42"], "The displayed first frame triggers prefetch before any input or API lookup");
  assert.deepEqual(probed, ["avc1.640028", "hev1.1.6.L120.B0", "av01.0.08M.08", "vp8", "vp09.00.10.08"]);
  assert.deepEqual([...creation[5]], ["h264", "h265", "av1", "vp8", "vp9"]);
  assert.equal(creation[6], 31);
  assert(creation[3] & 256, "ordered Worker viewer opts into raster after video");
  assert(creation[8] > 0 && creation[9] === 8192);
  assert.deepEqual(drained.map(([lane]) => lane), ["control", "picture", "preview"]);
  assert.equal(viewer.getExtensionFeatures(), 31);
  for (const name of ["input", "physicalKeys", "textInput", "clipboard", "cursor", "displays", "displayManagement", "jpeg", "resize", "outputSize", "pictureLatency", "picture", "preview", "touch", "pen", "vp9"]) {
    assert(viewer.getCapabilities()[name], name);
  }
  assert.equal(viewer.getCapabilities().vp8, false);
  for (const [lane, bytes] of [["control", [1]], ["picture", [2, 3]], ["preview", [4]]]) deliver(lane, Uint8Array.from(bytes));
  assert.deepEqual((await clipboard)[0].detail, { sequence: 3, text: "PNG from peer", png });
  assert(viewer.sendClipboardContent({ text: "PNG to peer", png }));
  assert.deepEqual(await viewer.getDigitizerInfo(), { Geometry: geometry, Capabilities: capabilities });
  await verifyClipboardReply(viewer);
  const touch = { ID: 1, Phase: 1, Position: { X: 2, Y: 3 } };
  assert(viewer.sendTouchFrame({ Geometry: geometry, Contacts: [touch] }));
  const pen = { Geometry: geometry, ID: 2, Phase: 1, Position: { X: 2, Y: 3 }, HasPressure: true, Pressure: 100, Barrel: true };
  assert(viewer.sendPenEvent(pen));
  assert(viewer.sendDigitizerPointer({ pointerType: "pen", pointerId: 2, pressure: 0.5, tiltX: -20, tiltY: 40, button: 5, buttons: 34 }, 2, 5, 6));
  const completed = once(viewer, "extension");
  const first = await viewer.callExtension({ operation: "file-read", generation: "1", index: 0, offset: "0", length: 4 }, png);
  assert.deepEqual({ ...first, metadata: { ...first.metadata } }, { metadata: { ok: true, value: "file-read" }, data: png });
  assert.equal((await completed)[0].detail.operation, "file-read");
  const second = once(viewer, "extension");
  await viewer.beginExtension({ operation: "semantic-snapshot" });
  assert.equal((await second)[0].detail.operation, "semantic-snapshot");
  assert.deepEqual(extensions, ["file-read", "semantic-snapshot"]);
  assert.deepEqual(clipboardWrites.slice(0, 1), [{ text: "PNG to peer", png }]);
  assert.deepEqual(touches[0].Contacts, [touch]);
  assert.deepEqual(pens[0], pen);
  assert.deepEqual([pens[1].Pressure, pens[1].TiltX, pens[1].TiltY, pens[1].Eraser, pens[1].Barrel], [32768, -20, 40, true, true]);
  assert.deepEqual(received, [[0, [1]], [1, [2, 3]], [1, [3]], [2, [4]]]);
  assert(viewer.sendTouchFrame({ Geometry: geometry, Contacts: [{ ...touch, Phase: 3 }] }));
  assert(viewer.sendPenEvent({ ...pen, Phase: 4 }));
  for (const id of [8, 9]) {
    assert(viewer.sendTouch(id, 1, 4, 5));
    assert(viewer.sendTouch(id, 3, 4, 5));
  }
  await viewer.getDigitizerInfo();
  assert.deepEqual(touches.filter(f => f.Contacts[0].ID >= 8).map(f => f.Contacts[0].Phase), [1, 3, 1, 3]);
  assert.deepEqual(geometryQueries, ["42"], "Both taps use the prefetched geometry");
  assert.equal((await viewer.getStatus()).status, 2);
  await verifyInputBurst(viewer, true);
  await verifyDigitizerBurst(viewer, true);
  await verifyAlternatingTouch(viewer, true);
  const resized = once(viewer, "frame");
  const resizedPrefetch = once(digitizerRPC, "query", { signal: AbortSignal.timeout(2000) });
  nextVisual = { sequence: "43", width: 96, height: 64 };
  changed();
  await resized;
  await resizedPrefetch;
  await viewer.getDigitizerInfo();
  assert.deepEqual(geometryQueries, ["42", "43"]);
  await verifyVideoRasterOrder(viewer);
  viewer.stop();
  await viewer.start({ protocol: "native", allowTrustedNone: true, clipboard: true, transport });
  ended.length = 0;
  assert.equal(workers, 1, "Reconnect reuses the viewer Worker");
  const disconnected = once(viewer, "state");
  const pendingClipboard = assert.rejects(viewer.setClipboardContent({ text: "disconnect", png }), { code: "aborted" });
  closeLane();
  await pendingClipboard;
  assert.equal((await disconnected)[0].detail.phase, "disconnected");
  assert.deepEqual(ended, [0, 1, 2]);
} finally {
  viewer.destroy();
}
const directViewer = new DesktopViewer({ canvas: new Canvas(), bindPointer: false });
const withCode = code => error => error instanceof DesktopError && error.code === code;
for (const [call, code] of [
  [() => directViewer.start({ protocol: "unknown" }), "invalid-argument"],
  [() => directViewer.listDisplays(), "not-ready"],
  [() => directViewer.getDigitizerInfo(), "not-ready"],
  [() => directViewer.capturePNG(), "not-ready"],
]) await assert.rejects(call, withCode(code));
const realPerformance = globalThis.performance;
let now = 100;
try {
  globalThis.performance = { now: () => now };
  directViewer.setStatsEnabled(true);
  const frame = once(directViewer, "frame");
  await directViewer.start({ api: sdk, protocol: "native", allowTrustedNone: true, enableInput: true, clipboard: true, transportFactory(context) {
    assert.equal(context.sessionVersion, 7);
    return { ...transport, lanes: ["control"] };
  } });
  await frame;
  const nativeDigitizer = sdk.nativeDigitizer;
  sdk.nativeDigitizer = async () => { throw Object.assign(new Error("Fixture geometry changed"), { code: "digitizer-stale" }); };
  try {
    await assert.rejects(directViewer.getDigitizerInfo(), withCode("digitizer-stale"));
    directViewer.setInputEnabled(true);
    const failure = once(directViewer, "operationerror", { signal: AbortSignal.timeout(2000) });
    assert(directViewer.sendTouch(1, 1, 10, 10));
    assert.deepEqual((await failure)[0].detail, { code: "digitizer-stale", message: "Fixture geometry changed" });
  } finally { sdk.nativeDigitizer = nativeDigitizer; }
  const firstSample = new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error("Missing first stats sample")), 2000);
    directViewer.addEventListener("stats", function sampled(event) {
      if (!event.detail.downloadBps) return;
      clearTimeout(timer);
      directViewer.removeEventListener("stats", sampled);
      resolve([event]);
    });
  });
  deliver("control", new Uint8Array(100_000));
  now += 1000;
  const [{ detail }] = await firstSample;
  assert.equal(detail.downloadBps, 800_000);
  assert.equal(detail.fps, 1);
  globalThis.performance = realPerformance;
  directViewer.setInputEnabled(true);
  await verifyInputBurst(directViewer, false);
  await verifyDigitizerBurst(directViewer, false);
  await verifyAlternatingTouch(directViewer, false);
  await verifyClipboardReply(directViewer);
  const pendingClipboard = assert.rejects(directViewer.setClipboardContent({ text: "disconnect", png }), { code: "aborted" });
  await tick(0);
  directViewer.stop();
  await pendingClipboard;
} finally {
  globalThis.performance = realPerformance;
  directViewer.destroy();
}

async function verifyVideoRasterOrder(viewer) {
  const frame = { width: 96, height: 64, rects: [] };
  const whole = { x: 0, y: 0, width: 96, height: 64 };
  pendingVisuals.push(
    { ...frame, sequence: "44", video: { codec: "h264", pts: "0", timeScale: 90000, keyframe: true,
      needsDecoderReset: true, config: new Uint8Array(), data: Uint8Array.of(1), region: whole } },
    { ...frame, sequence: "45", rects: [{ x: 12, y: 8, width: 8, height: 8, kind: "jpeg", data: Uint8Array.of(1) }] },
    { ...frame, sequence: "45", isFullFrame: true, rects: [{ ...whole, kind: "rgba", data: new Uint8Array(96 * 64 * 4) }] },
  );
  const waitFor = async predicate => {
    for (let i = 0; i < 100 && !predicate(); i++) await tick(5);
    assert(predicate(), viewer.state.error?.message);
  };
  painted.length = 0;
  changed();
  await waitFor(() => finishVideo);
  assert.equal(pendingVisuals.length, 2);
  assert.deepEqual(painted, []);
  finishVideo();
  await waitFor(() => acknowledgeFrame);
  changed();
  await tick(0);
  assert.deepEqual(painted, [["video", 0, 0, 96, 64]]);
  assert.equal(pendingVisuals.length, 2, "wait for the main thread to acknowledge the video draw");
  acknowledgeFrame();
  await waitFor(() => finishRaster);
  assert.equal(pendingVisuals.length, 1);
  finishRaster();
  await waitFor(() => painted.length === 3);
  assert.deepEqual(painted, [["video", 0, 0, 96, 64], ["jpeg", 12, 8, 8, 8], ["rgba", 0, 0, 96, 64]]);
  console.log("PASS worker waits for video decode and draw acknowledgement before raster, followed by exact repair");
}

async function verifyClipboardReply(viewer) {
  for (const text of ["accepted", "reject"]) {
    const reply = viewer.setClipboardContent({ text, png });
    if (text === "reject") await assert.rejects(reply, { code: "denied" });
    else await reply;
    assert.deepEqual(clipboardWrites.at(-1), { text, png });
  }
}

async function verifyInputBurst(desktop, worker) {
  hardwareInputs.length = 0;
  blockPointer = true;
  assert(desktop.sendKey("Control", true));
  assert(desktop.sendPointer(7, 8, 1));
  // Across turns the main thread has already sent each move to the Worker.
  // Keep the underlying WASM queue blocked to exercise both retry queues.
  for (let i = 0; i < 1500; i++) {
    assert(desktop.sendPointer(i % 64, i % 61, 1));
    if (worker) await tick(0);
  }
  assert(desktop.sendPointer(3, 4, undefined, 16));
  assert(desktop.sendPointer(9, 10, 0));
  assert(desktop.sendKey(0xffe3, false));
  assert(desktop.sendPhysicalKey(4, true));
  assert(desktop.sendPhysicalKey(4, false));
  assert(desktop.typeText("你好"));
  blockPointer = false;
  changed();
  for (let attempts = 0; hardwareInputs.length < 10 && attempts < 100 && desktop.state.phase === "ready"; attempts++) await tick(5);
  assert.deepEqual(hardwareInputs, [["key", 0xffe3, true], ["pointer", 7, 8, 1], ["pointer", 1499 % 64, 1499 % 61, 1],
    ["pointer", 3, 4, 17], ["pointer", 3, 4, 1], ["pointer", 9, 10, 0], ["key", 0xffe3, false],
    ["physical", 4, true], ["physical", 4, false], ["text", "你好"]]);
  assert.equal(desktop.state.phase, "ready");
}
async function verifyDigitizerBurst(desktop, worker) {
  touches.length = pens.length = 0;
  blockDigitizer = true;
  const point = (ID, Phase, X) => ({ ID, Phase, Position: { X, Y: 5 } });
  const touch = (...Contacts) => assert(desktop.sendTouchFrame({ Geometry: geometry, Contacts }));
  const pen = (Phase, X, Barrel = false, Eraser = false) => assert(desktop.sendPenEvent({
    ...point(5, Phase, X), Geometry: geometry, Barrel, Eraser,
  }));
  touch(point(1, 1, 1));
  for (let i = 0; i < 1101; i++) {
    touch(point(1, 2, i % 64));
    if (worker) await tick(0);
  }
  touch(point(2, 1, 2));
  for (let i = 0; i < 2253; i++) {
    const pair = [point(1, 2, i % 64), point(2, 2, (i + 1) % 64)];
    touch(...(i % 2 ? pair.reverse() : pair));
    if (worker) await tick(0);
  }
  touch(point(1, 3, 12), point(2, 2, 13));
  touch(point(2, 3, 13));
  pen(5, 1);
  pen(5, 2);
  pen(5, 3, true);
  pen(1, 4, true);
  for (let i = 0; i < 1101; i++) {
    pen(2, i % 64, true);
    if (worker) await tick(0);
  }
  pen(2, 28, false);
  pen(2, 29, false, true);
  pen(3, 29, false, true);
  pen(6, 29, false, true);
  blockDigitizer = false;
  changed();
  for (let i = 0; (touches.length < 6 || pens.length < 8) && i < 100 && desktop.state.phase === "ready"; i++) await tick(5);
  assert.equal(desktop.state.phase, "ready");
  assert.deepEqual(touches.map(frame => frame.Contacts), [[point(1, 1, 1)], [point(1, 2, 12)],
    [point(2, 1, 2)], [point(1, 2, 12), point(2, 2, 13)], [point(1, 3, 12), point(2, 2, 13)], [point(2, 3, 13)]]);
  assert.deepEqual(pens.map(({Phase, Position, Barrel, Eraser}) => [Phase, Position.X, Barrel, Eraser]), [
    [5, 2, false, false], [5, 3, true, false], [1, 4, true, false], [2, 12, true, false], [2, 28, false, false],
    [2, 29, false, true], [3, 29, false, true], [6, 29, false, true],
  ]);
}
async function verifyAlternatingTouch(desktop, worker) {
  touches.length = 0;
  blockDigitizer = true;
  const point = (ID, Phase, X) => ({ ID, Phase, Position: { X, Y: 5 } });
  const send = (...Contacts) => assert(desktop.sendTouchFrame({ Geometry: geometry, Contacts }), desktop.state.error?.message);
  send(point(1, 1, 1));
  send(point(2, 1, 2));
  const expected = [[point(1, 1, 1)], [point(2, 1, 2)]];
  for (const [rounds, offset] of [[1101, 0], [2, 30]]) {
    for (let i = 0; i < rounds; i++) {
      send(point(1, 2, (i + offset) % 64));
      send(point(2, 2, (i + offset + 1) % 64));
      // Both messages leave the main-thread batch on every round.
      if (worker) await tick(0);
    }
    expected.push([point(1, 2, (rounds - 1 + offset) % 64)], [point(2, 2, (rounds + offset) % 64)]);
    if (!offset) {
      send(point(1, 3, 12));
      send(point(1, 1, 20));
      expected.push([point(1, 3, 12)], [point(1, 1, 20)]);
    }
  }
  // The most recent copy of a contact set stays after intervening, overlapping sets.
  send(point(2, 2, 40), point(1, 2, 41));
  send(point(1, 2, 42));
  send(point(2, 3, 40));
  send(point(1, 4, 42));
  expected.splice(-2, 1);
  expected.push([point(2, 2, 40), point(1, 2, 41)], [point(1, 2, 42)], [point(2, 3, 40)], [point(1, 4, 42)]);
  blockDigitizer = false;
  changed();
  for (let i = 0; touches.length < expected.length && i < 100 && desktop.state.phase === "ready"; i++) await tick(5);
  assert.equal(desktop.state.phase, "ready");
  assert.deepEqual(touches.map(frame => frame.Contacts), expected);
}
console.log("PASS 1101 backpressured alternating two-finger rounds per path; final coordinates and lifecycle edges preserved");
console.log("PASS first sample uses one second of traffic and frame counters from session start");
console.log("PASS 3354 backpressured touch moves (2253 simultaneous two-finger frames) and 1101 pen moves per path, multi-touch IDs and ordered phases preserved");
console.log("PASS 1500 backpressured pointer moves on each path: latest coordinate delivered, key phases, buttons, wheel and IME kept in order");
console.log("PASS browser SDK: five codecs, three lanes and EOF, rich clipboard, extension APIs, touch/pen, one geometry RPC for two taps, refresh on resize, Worker reuse");
