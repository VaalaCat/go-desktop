// Run the shipped viewer with Chromium and the real Cobra serve command.
// Usage: node quickstart-live.mjs /path/go-desktop /path/web [/path/go-desktop-v0.2.2]
// Set CHROMIUM_BIN, PLAYWRIGHT_PACKAGE, SCREENSHOT or SCREENSHOT_SLOW as needed.
import { createRequire } from "node:module";
import { spawn } from "node:child_process";
import assert from "node:assert/strict";
import { join, resolve } from "node:path";
import { mkdtemp, readFile, readdir, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { gzipSync } from "node:zlib";
const require = createRequire(import.meta.url);
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE || "playwright");
const [cli, web, legacyCLI] = process.argv.slice(2);
assert(cli && web, "CLI binary + web directory required");
const testPassword = "Q7d!2mXe"; // test fixture only, never a user's credential
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const children = [];
const fixture = await mkdtemp(join(tmpdir(), "go-desktop-live-"));

// 启动本地合成桌面并从 CLI 输出读取 Web 地址。
async function peer(protocol, password = "", binary = cli) {
  // 1. 用临时回环端口启动各个监听器。
  const child = spawn(binary, ["serve", "--synthetic", "--protocol", protocol,
    "--http", "127.0.0.1:0", "--vnc-listen", "127.0.0.1:0", "--rdp-listen", "127.0.0.1:0",
    "--web-dir", fixture, "--width", "640", "--height", "360", "--fps", "6", "--password", password],
  { stdio: ["ignore", "pipe", "pipe"] });
  children.push(child);
  let log = "", error;
  child.on("error", e => { error = e; });
  for (const stream of [child.stdout, child.stderr]) stream.on("data", b => { log += b; });
  // 2. 读取实际端口；进程退出时保留 CLI 错误。
  const deadline = Date.now() + 15000;
  while (!error && child.exitCode === null && Date.now() < deadline) {
    const match = log.match(/^Web listening: (http:\/\/127\.0\.0\.1:\d+)/m);
    if (match) return `${match[1]}/`;
    await sleep(25);
  }
  throw Error(`CLI did not start: ${error ?? log}`);
}

const phase = (page, value) => page.waitForFunction(p => document.querySelector("go-desktop-viewer").shadowRoot.querySelector("#status").dataset.phase === p, value);
const openPanel = (page, panel) => page.locator(`.topbar [data-panel="${panel}"]`).click();
const pixels = (canvas, rect) => canvas.evaluate((c, r) => Array.from(c.getContext("2d").getImageData(...r).data), rect);
const ready = async page => {
  await phase(page, "ready");
  await page.locator("#screen").waitFor({ state: "visible" });
  await page.waitForFunction(() => {
    const { width, height, frames } = document.querySelector("go-desktop-viewer").getStats();
    return width === 640 && height === 360 && frames > 0;
  });
};
const login = async (page, password) => {
  await page.locator("#login-password").fill(password);
  await page.locator("#login-password").press("Enter");
};

let browser;
try {
  for (const name of await readdir(web)) {
    if (name !== "go-desktop-browser.wasm.gz") await symlink(resolve(web, name), join(fixture, name));
  }
  const wasm = await readFile(resolve(web, "go-desktop-browser.wasm"));
  await writeFile(join(fixture, "go-desktop-browser.wasm.gz"), gzipSync(wasm));
  await writeFile(join(fixture, "instrumented-worker.js"), `
    const fetchWasm = globalThis.fetch;
    globalThis.fetch = async (...args) => {
      const response = await fetchWasm(...args);
      if (String(args[0]).includes("go-desktop-browser.wasm")) {
        postMessage({ kind: "test-wasm-fetch", encoding: response.headers.get("content-encoding") });
      }
      return response;
    };
    const instantiate = WebAssembly.instantiate;
    WebAssembly.instantiate = (...args) => {
      postMessage({ kind: "test-wasm-instantiate" });
      return instantiate(...args);
    };
    const Decompress = globalThis.DecompressionStream;
    globalThis.DecompressionStream = class extends Decompress {
      constructor(format) { super(format); postMessage({ kind: "test-wasm-decompress", format }); }
    };
    const Socket = globalThis.WebSocket;
    globalThis.WebSocket = class extends Socket {
      constructor(url, ...args) {
        super(url, ...args);
        const endpoint = new URL(url);
        postMessage({ kind: "test-websocket", path: endpoint.pathname, hasToken: endpoint.searchParams.has("token") });
      }
    };
    const post = globalThis.postMessage;
    globalThis.postMessage = (data, transfer) => {
      if (data.kind === "frame") post({ kind: "test-frame-time", time: performance.timeOrigin + performance.now() });
      post(data, transfer ?? []);
    };
    import "./desktop-worker.js";
  `);
  const auth = await peer("vnc", testPassword);
  browser = await chromium.launch({
    executablePath: process.env.CHROMIUM_BIN || undefined,
    headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, permissions: ["clipboard-read", "clipboard-write"] });
  // Preserve the main-thread pixel readback regression on the explicitly disabled path.
  await context.addInitScript(() => {
    if (location.search !== "?main-canvas") return;
    customElements.whenDefined("go-desktop-viewer").then(() => { document.querySelector("go-desktop-viewer").offscreenRender = false; });
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  let connections = 0;
  const errors = [];
  page.on("websocket", () => { connections++; });
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(auth + "?main-canvas");
  await page.locator("#login-password").waitFor({ state: "visible" });
  assert.equal(connections, 0, "A protected viewer must wait for a password");

  await login(page, "Wrong123");
  await page.locator("#card-error").filter({ hasText: "Incorrect password" }).waitFor({ state: "visible" });
  assert.equal(await page.locator("#login-password").inputValue(), "");
  await login(page, testPassword);
  await ready(page);
  assert.equal(await page.locator("#login-password").inputValue(), "");
  await page.locator('#input-mode[aria-pressed="false"]').waitFor();
  const canvas = page.locator("#screen");
  assert(await canvas.evaluate(c => {
    const pixels = c.getContext("2d").getImageData(0, 0, c.width, c.height).data;
    for (let i = 0; i < pixels.length; i += 4) {
      if (pixels[i + 3] === 255 && (pixels[i] !== pixels[0] || pixels[i + 1] !== pixels[1] || pixels[i + 2] !== pixels[2])) return true;
    }
    return false;
  }), "Canvas did not receive an actual desktop frame");

  // RFB 输入必须改变合成桌面真正的像素，而不是只更新本地 UI。
  const drawingRect = [130, 110, 20, 20], inputRect = [28, 298, 60, 16];
  const beforeDrawing = await pixels(canvas, drawingRect);
  const beforeTyping = await pixels(canvas, inputRect);
  const box = await canvas.boundingBox();
  const px = box.x + 140 * box.width / 640, py = box.y + 120 * box.height / 360;
  await page.mouse.click(px, py);
  await page.keyboard.press("a");
  await page.waitForFunction(({ drawingRect, inputRect, beforeDrawing, beforeTyping }) => {
    const ctx = document.querySelector("go-desktop-viewer").shadowRoot.querySelector("#screen").getContext("2d");
    return ctx.getImageData(...drawingRect).data.some((v, i) => v !== beforeDrawing[i]) &&
      ctx.getImageData(...inputRect).data.some((v, i) => v !== beforeTyping[i]);
  }, { drawingRect, inputRect, beforeDrawing, beforeTyping });
  await page.locator("#input-mode").click();
  const readOnlyPixels = await pixels(canvas, inputRect);
  await page.mouse.click(px, py);
  await page.keyboard.press("b");
  await sleep(500);
  assert.deepEqual(await pixels(canvas, inputRect), readOnlyPixels, "Read-only mode forwarded keyboard input");
  await page.locator("#input-mode").click();

  // 两个真实客户端发送和接收 Unicode 剪贴板文本，不访问系统剪贴板。
  const second = await context.newPage();
  second.setDefaultTimeout(10000);
  await second.goto(auth);
  await login(second, testPassword);
  await ready(second);
  await openPanel(second, "clipboard");
  await openPanel(page, "clipboard");
  const text = "浏览器 → 远程 🐈";
  await page.locator("#clip-text").fill(text);
  await page.locator("#send-clip").click();
  await second.waitForFunction(value => document.querySelector("go-desktop-viewer").shadowRoot.querySelector("#clip-remote").value === value, text);
  await second.close();
  await page.keyboard.press("Escape");

  await openPanel(page, "view");
  assert.equal(await page.locator("#quality").inputValue(), "auto");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Stream info", exact: true }).click();
  const stats = page.getByRole("complementary", { name: "Stream info" });
  await stats.getByRole("heading", { name: "Stream info" }).waitFor({ state: "visible" });
  await stats.getByText("Received", { exact: true }).waitFor();
  await openPanel(page, "clients");
  await page.locator("#stats").waitFor({ state: "hidden" });
  await page.keyboard.press("Escape");
  await page.locator("#stats").waitFor({ state: "visible" });
  if (process.env.SCREENSHOT) await page.screenshot({ path: resolve(process.env.SCREENSHOT) });
  await openPanel(page, "view");
  const beforeReconnect = connections;
  await page.locator("#quality").selectOption("fast");
  await ready(page);
  assert.equal(connections, beforeReconnect + 1);
  assert.equal(await page.locator("#encoding").inputValue(), "fast");
  if (process.env.SCREENSHOT_SLOW) await page.screenshot({ path: resolve(process.env.SCREENSHOT_SLOW) });
  await openPanel(page, "view");
  await page.locator("#disconnect").click();
  await phase(page, "disconnected");
  console.log("PASS authenticated browser: wrong and correct password, real canvas and input, view-only, clipboard, HUD and quality reconnect");

  const n = await peer("all", testPassword);
  await context.addInitScript(() => {
    const ActualWorker = window.Worker;
    window.desktopWorkers = [];
    window.Worker = class extends ActualWorker {
      constructor(url, options) {
        const workerURL = window.failNextWorker ? new URL("./missing-worker.js", location.href)
          : options.type === "module" ? new URL("./instrumented-worker.js", url) : url;
        window.failNextWorker = false;
        super(workerURL, options);
        window.desktopWorkers.push(this);
        this.starts = [];
        this.fetches = [];
        this.instantiations = 0;
        this.decompressions = [];
        this.sockets = [];
        this.socketTokens = [];
        this.frameTimes = [];
        this.addEventListener("message", ({ data }) => {
          if (data.kind === "test-wasm-fetch") this.fetches.push(data.encoding);
          if (data.kind === "test-wasm-instantiate") this.instantiations++;
          if (data.kind === "test-wasm-decompress") this.decompressions.push(data.format);
          if (data.kind === "test-websocket") { this.sockets.push(data.path); this.socketTokens.push(data.hasToken); }
          if (data.kind === "test-frame-time") this.frameTimes.push(data.time);
        });
      }
      postMessage(data, ...args) {
        if (data.kind === "startSession") this.starts.push(data);
        if ((data.kind === "prepare" || data.kind === "startSession") && !data.options.wasmURL)
          data.options.wasmURL = new URL("./go-desktop-browser.wasm.gz", location.href).href;
        return super.postMessage(data, ...args);
      }
    };
  });
  await page.goto(n);
  await login(page, "Wrong123");
  await page.locator("#card-error").filter({ hasText: "Incorrect password" }).waitFor({ state: "visible" });
  await login(page, testPassword);
  await ready(page);
  assert.equal(await page.locator("go-desktop-viewer").evaluate(el => el.getStats().protocol), "native");
  assert.equal(await page.locator("go-desktop-viewer").evaluate(el => el.getCapabilities().preview), true,
    "A new Native Session peer must report the negotiated Preview capability");
  console.log("PASS Native Session public capabilities: current peer reports Preview");
  const offscreen = await page.locator("go-desktop-viewer").evaluate(async el => {
    const root = el.shadowRoot, unavailable = canvas => {
      try { return canvas.getContext("2d") === null; } catch (error) { return error.name === "InvalidStateError"; }
    };
    const png = await el.capturePNG(), bitmap = await createImageBitmap(png);
    const sample = new OffscreenCanvas(640, 360).getContext("2d");
    sample.drawImage(bitmap, 0, 0);
    bitmap.close();
    const pixels = sample.getImageData(0, 0, 640, 360).data;
    let picture = false;
    for (let i = 0; i < pixels.length && !picture; i += 4) picture = pixels[i] !== pixels[0] || pixels[i + 1] !== pixels[1] || pixels[i + 2] !== pixels[2];
    return { main: unavailable(root.getElementById("screen")), preview: unavailable(root.getElementById("preview")), type: png.type, picture };
  });
  assert.deepEqual(offscreen, { main: true, preview: true, type: "image/png", picture: true });
  const busyWindow = await page.evaluate(() => {
    const started = performance.now();
    while (performance.now() - started < 900) { /* Keep the main thread busy across several server frames. */ }
    return [performance.timeOrigin + started, performance.timeOrigin + performance.now()];
  });
  await page.waitForFunction(([start, end]) => window.desktopWorkers[0].frameTimes.filter(time => time > start && time < end).length >= 2, busyWindow);
  console.log("PASS Worker WebSockets and OffscreenCanvas: multiple new frames rendered while the main thread was blocked");
  const retainedPicture = await page.evaluate(async () => {
    const viewer = document.querySelector("go-desktop-viewer");
    const canvas = viewer.shadowRoot.querySelector("#screen");
    const worker = window.desktopWorkers[0];
    worker.dispatchEvent(new MessageEvent("message", { data: { kind: "videoerror", generation: worker.starts.at(-1).generation, error: {code: "video-decode-timeout", message: "Fixture: decoder interrupted"} } }));
    return (await viewer.capturePNG()).size > 0 && !canvas.parentNode.hidden;
  });
  assert(retainedPicture, "Video fallback blanked the last reliable frame");
  await page.waitForFunction(() => window.desktopWorkers[0].starts.at(-1).options.codecs === "none");
  await ready(page);
  assert.deepEqual(await page.evaluate(() => window.desktopWorkers.map(worker => ({ starts: worker.starts.length, fetches: worker.fetches,
    instantiations: worker.instantiations, decompressions: worker.decompressions }))),
    [{ starts: 2, fetches: [null], instantiations: 1, decompressions: ["gzip"] }]);
  assert.deepEqual(await page.evaluate(() => window.desktopWorkers[0].sockets), ["/session", "/session/preview", "/session", "/session/preview"],
    "Fallback reconnects independent control and preview sockets inside the same Worker");
  assert((await context.cookies(n)).some(cookie => cookie.name === "gd_session" && cookie.httpOnly));
  assert.deepEqual(await page.evaluate(() => window.desktopWorkers[0].socketTokens), [false, false, false, false],
    "Built-in auth sends no token in either lane's WebSocket URL, including on video fallback");
  console.log("PASS built-in auth: HttpOnly cookie connects main and preview sockets without query tokens");
  console.log("PASS Native Session browser: both OffscreenCanvas transfers, nonblank PNG capture, raw .wasm.gz, fallback reuses one Worker and one WASM instantiation");

  if (legacyCLI) {
    const legacy = await peer("all", "", legacyCLI);
    await page.route(`${legacy}preview-interop`, route => route.fulfill({ contentType: "text/html", body: "<canvas></canvas>" }));
    await page.goto(`${legacy}preview-interop`);
    const result = await page.evaluate(async holdMs => {
      const { DesktopViewer } = await import("./desktop-viewer.js");
      const viewer = new DesktopViewer({ canvas: document.querySelector("canvas"), bindPointer: false });
      let frames = 0, ready = false;
      const unexpected = [];
      viewer.addEventListener("state", ({ detail }) => {
        if (detail.phase === "ready") ready = true;
        else if (ready) unexpected.push(detail.error?.message ?? detail.phase);
      });
      viewer.addEventListener("frame", () => frames++);
      const waitFor = async predicate => {
        const deadline = performance.now() + 5000;
        while (!predicate() && !unexpected.length && performance.now() < deadline)
          await new Promise(resolve => setTimeout(resolve, 20));
        if (unexpected.length) throw Error(unexpected.join("; "));
        if (!predicate()) throw Error("Native Session did not produce enough frames");
      };
      const results = [];
      try {
        for (let attempt = 0; attempt < 2; attempt++) {
          ready = false;
          frames = 0;
          const sid = `preview-interop-${attempt}`;
          await viewer.start({ protocol: "native", url: `/session?preview=1&sid=${sid}`,
            previewUrl: `/session/preview?sid=${sid}`, allowTrustedNone: true, allowSameOriginPlaintext: true,
            codecs: "none", timeoutMs: 5000, enableInput: true });
          await waitFor(() => frames >= 2);
          viewer.setInputEnabled(true);
          if (!viewer.sendPointer(140, 120, 1) || !viewer.sendPointer(140, 120, 0) || !viewer.typeText("a"))
            throw Error("Native Session rejected click or typing");
          if (holdMs) await new Promise(resolve => setTimeout(resolve, holdMs));
          await waitFor(() => frames >= 3);
          results.push([viewer.getStats().protocol, viewer.getCapabilities().preview, viewer.state.phase]);
          ready = false;
          viewer.stop();
        }
        return results;
      } finally {
        viewer.destroy();
      }
    }, Number(process.env.LEGACY_HOLD_MS) || 0);
    assert.deepEqual(result, [["native", false, "ready"], ["native", false, "ready"]],
      "The v0.2.2 peer must keep Native Session ready without Preview after reconnecting");
    console.log("PASS Native Session public capabilities: v0.2.2 stays ready without Preview");
  }

  const none = await peer("all");
  await page.goto(none);
  await ready(page);
  assert.equal(await page.locator("#login-password").isVisible(), false);
  console.log("PASS passwordless browser: automatic connection");
  const nativeSecond = await context.newPage();
  nativeSecond.setDefaultTimeout(10000);
  await nativeSecond.goto(none);
  await ready(nativeSecond);
  await nativeSecond.evaluate(() => {
    document.querySelector("go-desktop-viewer").addEventListener("gd-clipboard", ({ detail }) => { window.clipboardFromPeer = detail; });
  });
  const pngLength = await page.locator("go-desktop-viewer").evaluate(async el => {
    const image = document.createElement("canvas");
    image.width = image.height = 2;
    const ctx = image.getContext("2d");
    ctx.fillStyle = "red";
    ctx.fillRect(0, 0, 2, 2);
    const blob = await new Promise(resolve => image.toBlob(resolve, "image/png"));
    const png = new Uint8Array(await blob.arrayBuffer());
    if (!el.sendClipboardContent({ text: "PNG roundtrip", png })) throw new Error("PNG clipboard send not accepted");
    return png.length;
  });
  await nativeSecond.waitForFunction(length => window.clipboardFromPeer?.text === "PNG roundtrip" && window.clipboardFromPeer?.png?.length === length, pngLength);
  await nativeSecond.close();
  console.log("PASS Native clipboard: text and PNG crossed the real server between two browsers");

  await page.locator("go-desktop-viewer").evaluate(async el => {
    el.labels = { Connected: "Conectado", Paused: "Pausado", Keys: "Teclas" };
    el.shortcuts = [{ label: "Abrir", keys: ["Control", "o"] }];
    el.keepLastFrameOnDisconnect = true;
    el.pause();
    if (el.shadowRoot.getElementById("status").textContent !== "Pausado") throw new Error("Pause not localized");
    if ((await el.capturePNG()).type !== "image/png") throw new Error("Paused picture missing");
    await el.resume();
  });
  await ready(page);
  assert.deepEqual(await page.evaluate(() => window.desktopWorkers.map(worker => [worker.starts.length, worker.fetches.length, worker.instantiations])), [[2, 1, 1]]);
  await page.getByRole("button", { name: "Teclas", exact: true }).click();
  await page.getByRole("button", { name: "Abrir", exact: true }).waitFor();
  await page.keyboard.press("Escape");
  assert.equal(await page.locator("#status").textContent(), "Conectado");
  console.log("PASS localized component: labels, custom shortcuts, pause and resume");
  await page.locator("go-desktop-viewer").evaluate(async el => {
    el.disconnect();
    await el.connect({ protocol: "rfb", url: "/vnc" });
  });
  await ready(page);
  const rfb = await page.locator("go-desktop-viewer").evaluate(async el => {
    const capture = await el.capturePNG();
    const worker = window.desktopWorkers[0];
    return { protocol: el.getStats().protocol, bytes: capture.size, workers: window.desktopWorkers.length, loads: worker.fetches.length,
      instantiations: worker.instantiations, starts: worker.starts.length };
  });
  assert.equal(rfb.protocol, "rfb");
  assert(rfb.bytes > 1000, "RFB did not render into the same OffscreenCanvas");
  assert.deepEqual([rfb.workers, rfb.loads, rfb.instantiations, rfb.starts], [1, 1, 1, 3]);
  console.log("PASS same viewer: stop/start switches Native to RFB without another canvas transfer, Worker, WASM download or compilation");
  const mainLoader = await page.evaluate(async () => {
    const { loadGoDesktop } = await import("./desktop-viewer.js");
    const sdk = await loadGoDesktop({ wasmURL: "./go-desktop-browser.wasm.gz" });
    return sdk.abiVersion;
  });
  assert.equal(mainLoader, 1);
  console.log("PASS raw .wasm.gz also loads on the main thread");
  const recovered = await page.evaluate(async () => {
    const { WebSocketTransport } = await import("./desktop-viewer.js");
    const el = document.createElement("go-desktop-viewer");
    el.setAttribute("controls", "");
    el.setAttribute("protocol", "native");
    el.style.cssText = "display:block;width:640px;height:400px";
    document.querySelector("go-desktop-viewer").remove();
    document.body.append(el);
    const root = el.shadowRoot, stale = root.getElementById("screen"), stalePreview = root.getElementById("preview");
    const before = window.desktopWorkers.length;
    window.failNextWorker = true;
    const attempts = [];
    const options = { protocol: "native", codecs: "none", async transportFactory(context) {
      attempts.push({ abi: context.abiVersion, version: context.sessionVersion, protocol: context.protocol, lanes: context.lanes,
        sameVersion: el.sessionVersion === context.sessionVersion,
        loaded: window.desktopWorkers.at(-1).instantiations === 1, aborted: context.signal.aborted });
      return new WebSocketTransport({ url: "/session" });
    } };
    let failed = false;
    try { await el.connect(options); } catch (error) { failed = /Worker failed to load/.test(error.message); }
    const replacement = root.getElementById("screen") !== stale && root.getElementById("preview") !== stalePreview;
    const connected = new Promise(resolve => el.addEventListener("gd-state", function listener({ detail }) {
      if (detail.phase === "ready") { el.removeEventListener("gd-state", listener); resolve(); }
    }));
    root.getElementById("reconnect").click();
    await connected;
    const api = await el.getWasmClientAPI();
    const excluded = /^(create.*Server(?:WithOptions)?|publish.*|nextInput)$/;
    const all = Object.keys(globalThis.GoDesktop).filter(name => !excluded.test(name)).sort();
    const exposed = Object.keys(api).sort();
    const raw = api.createClient(65536, 640 * 360, true);
    const rawStatus = api.status(raw)?.status;
    api.close(raw);
    const status = await el.getStatus();
    const worker = window.desktopWorkers.at(-1);
    const uiErrors = [];
    el.addEventListener("gd-error", ({ detail }) => uiErrors.push(detail.message));
    const error = message => worker.dispatchEvent(new MessageEvent("message", { data: { kind: "operationerror", generation: worker.starts.at(-1).generation, error: {code: message.includes("cursor") ? "cursor-unavailable" : "failed", message} } }));
    error("session: remote cursor: desktop: independent cursor unavailable");
    const quiet = root.getElementById("operation-error").hidden && uiErrors.length === 0;
    error("Test: another recoverable error");
    const otherErrorVisible = !root.getElementById("operation-error").hidden && uiErrors.length === 1;
    return { attempts, failed, replacement, workers: window.desktopWorkers.length - before, all, exposed,
      callable: exposed.every(name => name === "abiVersion" ? api[name] === 1 : typeof api[name] === "function"),
      version: api.sessionVersion(), rawStatus, status: status?.status, quiet, otherErrorVisible };
  });
  assert(recovered.failed && recovered.replacement && recovered.quiet && recovered.otherErrorVisible);
  assert.equal(recovered.workers, 2);
  assert.deepEqual(recovered.attempts, [{ abi: 1, version: recovered.version, protocol: "native", lanes: ["control"], sameVersion: true, loaded: true, aborted: false }]);
  assert(recovered.version > 0 && recovered.rawStatus === 1 && recovered.status === 2);
  assert.deepEqual(recovered.exposed, recovered.all);
  assert.equal(recovered.exposed.length, 58);
  assert(recovered.exposed.includes("setColorDepth"));
  assert(recovered.callable);
  await ready(page);
  console.log("PASS failed Worker: real script load error, new canvases, Reconnect, factory receives actual WASM versions; all 58 client exports present; cursor notice is quiet");
  const embedded = await page.evaluate(async () => {
    const { WebSocketTransport } = await import("./desktop-viewer.js");
    const element = document.createElement("go-desktop-viewer");
    element.style.cssText = "display:block;width:390px;height:500px;--gd-bg:rgb(45, 54, 64)";
    element.setAttribute("protocol", "native");
    element.setAttribute("theme", "light");
    element.setAttribute("touch-mode", "trackpad");
    const slot = document.createElement("div");
    slot.slot = "toolbar-start";
    slot.textContent = "Demo slot";
    element.append(slot);
    document.querySelector("go-desktop-viewer").remove();
    document.body.append(element);
    const root = element.shadowRoot, toolbar = root.querySelector('[part="toolbar"]');
    const headless = toolbar.hidden;
    element.setAttribute("controls", "input,touch,stats,clients");
    element.setAttribute("hide-controls", "clients");
    const slots = root.querySelector('slot[name="toolbar-start"]').assignedElements()[0] === slot;
    slot.remove();
    const transport = new WebSocketTransport({ url: "/session" });
    let sent = 0, received = 0;
    element.transport = {
      lanes: transport.lanes,
      send(lane, bytes) { sent += bytes.length; transport.send(lane, bytes); },
      onData(handler) { transport.onData((lane, bytes) => { received += bytes.length; handler(lane, bytes); }); },
      onClose(handler) { transport.onClose(handler); },
      close() { transport.close(); },
    };
    const reusedContext = root.getElementById("screen").getContext("2d");
    await element.connect({ codecs: "none", workerType: "classic" });
    element.setStatsVisible(true);
    await new Promise(resolve => element.addEventListener("gd-stats", resolve, { once: true }));
    const style = getComputedStyle(toolbar);
    const toggle = root.getElementById("touch-mode");
    const results = { sent, received, headless, reusedContext: root.getElementById("screen").getContext("2d") === reusedContext, slots, toolbar: style.backgroundColor, theme: style.colorScheme,
      pill: getComputedStyle(toggle, "::before").height, target: toggle.getBoundingClientRect().height,
      clientsHidden: root.querySelector('.topbar [data-panel="clients"]').hidden,
      frames: element.getStats().frames, encoding: element.getStats().encoding };
    element.disconnect();
    return results;
  });
  assert(embedded.headless && embedded.slots && embedded.clientsHidden && embedded.reusedContext);
  assert.equal(embedded.toolbar, "rgb(45, 54, 64)");
  assert.equal(embedded.theme, "light");
  assert.equal(embedded.pill, "32px");
  assert.equal(embedded.target, 40);
  assert(embedded.sent > 0 && embedded.received > 0 && embedded.frames > 0);
  assert.equal(embedded.encoding, "Exact");
  console.log("PASS embedded component: classic Worker, injected transport, shadow parts, slots, light theme, CSS variables, controls and mobile targets");


  const rdp = await peer("rdp");
  const beforeRDP = connections;
  await page.goto(rdp);
  await page.getByRole("heading", { name: "RDP-only server" }).waitFor();
  const info = await (await fetch(`${rdp}api/info`)).json();
  const rdpCard = page.locator("#rdp-details");
  for (const [label, value] of [
    ["RDP address", `127.0.0.1:${info.rdp_port}`],
    ["RDP username", info.rdp_username],
    ["RDP TLS SHA-256 fingerprint", info.rdp_fingerprint],
  ]) {
    const copy = rdpCard.getByRole("button", { name: `Copy ${label}`, exact: true });
    await copy.click();
    await copy.filter({ hasText: "Copied" }).waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), value);
  }
  assert.equal(connections, beforeRDP, "RDP-only must not open a WebSocket");
  assert.deepEqual(errors, []);
  console.log("PASS RDP-only browser: connection details can be copied without a WebSocket");
} finally {
  if (browser) await browser.close();
  for (const child of children) child.kill();
  await rm(fixture, { recursive: true, force: true });
}
