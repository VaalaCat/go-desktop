import { bindDesktopInput } from "./input.js";
import { DesktopError, desktopError } from "./desktop-viewer.js";
// Exercise the shipped connection and quality controls without a browser install.
import { readFile } from "node:fs/promises";
import vm from "node:vm";
import assert from "node:assert/strict";

// The host can deny input even while the viewer itself accepts text.
{
  const target = new EventTarget();
  target.setSelectionRange = () => {};
  const viewer = new EventTarget();
  const textSent = [];
  viewer.state = { inputEnabled: true };
  viewer.typeText = text => { textSent.push(text); return true; };
  let allowed = false;
  const lifetime = new AbortController();
  bindDesktopInput({ viewer, surface: Object.assign(new EventTarget(), { dataset: {} }), imeTarget: target, canInput: () => allowed,
    getViewport: () => ({ width: 0 }), signal: lifetime.signal,
    environment: { window: new EventTarget(), document: new EventTarget() } });
  for (const canInput of [false, true]) {
    allowed = canInput;
    for (const [type, props] of [["input", { data: "typed" }], ["compositionend", { data: "组合" }],
      ["paste", { clipboardData: { getData: () => "pasted" } }]]) {
      target.dispatchEvent(Object.assign(new Event(type), props));
    }
    assert.deepEqual(textSent, canInput ? ["typed", "组合", "pasted"] : []);
  }
  lifetime.abort();
}

const html = await readFile(new URL("go-desktop-element.js", import.meta.url), "utf8");
const source = html.slice(html.indexOf("const allControls"), html.indexOf("// 提供可独立挂载"));
const bootstrap = (await readFile(new URL("viewer.js", import.meta.url), "utf8"))
  .replace('import "./go-desktop-element.js";', "");
const qualityProfiles = [["auto", 90], ["exact", 0], ["balanced", 70], ["fast", 50]];
const ids = [...html.matchAll(/\bid="([^"]+)"/g)].map(([, id]) => id);
for (const id of ["quality", "encoding"]) {
  const select = html.match(new RegExp(`<select id="${id}"[^>]*>(.*?)</select>`, "s"));
  assert(select, `No ${id} select`);
  const values = [...select[1].matchAll(/<option value="([^"]+)"/g)].map(([, value]) => value);
  assert.deepEqual(values, qualityProfiles.map(([profile]) => profile));
}

// 运行真实的 UI 事件处理，记录传给 DesktopViewer 的启动选项。
async function openViewer(info, customizations = {}, fetch) {
  // 1. 提供初始化和连接表单需要的 DOM 与浏览器方法。
  const elements = new Map();
  const element = () => ({
    set id(value) { elements.set(value, this); },
    value: "", textContent: "", dataset: {}, handlers: new Map(),
    addEventListener(type, handler) { this.handlers.set(type, handler); },
    querySelector: () => ({ setAttribute() {} }), querySelectorAll: () => [],
    get options() { return this.children ?? []; },
    append() {}, replaceChildren(...children) { this.children = children; }, setAttribute() {}, matches: () => false,
    focus() {}, closest: () => ({}),
  });
  for (const id of ids) elements.set(id, element());
  elements.get("soft-input").hidden = true;
  const get = id => {
    assert(elements.has(id), `Unknown element ${id}`);
    return elements.get(id);
  };
  const started = [];
  let viewer;
  class Viewer {
    constructor() { viewer = this; }
    inputAvailable = true;
    capabilities = 0;
    state = { phase: "idle", inputEnabled: false };
    handlers = new Map();
    addEventListener(type, handler) { const first = this.handlers.get(type); this.handlers.set(type, first ? event => { first(event); handler(event); } : handler); }
    async start(options) {
      started.push(options);
      this.state = { phase: "ready", inputEnabled: false };
      this.handlers.get("state")({ detail: this.state });
    }
    setStatsEnabled() {}
    getStats() { return this.stats ?? {}; }
    setInputEnabled(inputEnabled) { this.state.inputEnabled = inputEnabled; this.handlers.get("state")({ detail: this.state }); }
    stop() {
      this.state = { phase: "disconnected", inputEnabled: false };
      this.handlers.get("state")({ detail: this.state });
    }
  }
  // 2. 加载页面，等待部署信息请求和可能的自动连接。
  const host = {
    hasAttribute: name => name === "controls" || name === "allow-plaintext",
    getAttribute: name => name === "controls" ? "" : null,
    dispatchEvent() {}, clientInfo: info, ...customizations,
  };
  const root = { getElementById: get, querySelectorAll: () => [], querySelector: () => ({}), activeElement: null };
  const ui = vm.runInNewContext(source + "\nmountViewer(host, root, new AbortController().signal, () => {});", {
    DesktopError, DesktopViewer: Viewer, bindDesktopInput: params => bindDesktopInput({ ...params, environment: { window: { addEventListener() {} }, document: {addEventListener() {}} } }), desktopError, host, root, fetch, AbortController, CustomEvent, queueMicrotask, URL, crypto,
    document: { getElementById: get, querySelectorAll: () => [], createElement: () => element(), addEventListener() {} },
    window: { addEventListener() {} }, location: new URL("http://localhost/"),
    ResizeObserver: class { observe() {} }, matchMedia: () => ({ matches: false, addEventListener() {} }),
    AbortSignal, performance, clearTimeout, cancelAnimationFrame() {},
    Option: class { constructor(text, value) { Object.assign(this, { text, value }); } },

  });
  await new Promise(resolve => setImmediate(resolve));
  return { get, started, ui, viewer, fire: (id, type, event = {}) => get(id).handlers.get(type)({ preventDefault() {}, ...event }) };
}

const standalone = await openViewer(null);
assert.equal(standalone.started.length, 0, "Standalone should wait for the manual Connect button");
standalone.fire("connect-card", "submit");
await new Promise(resolve => setImmediate(resolve));
assert.equal(standalone.started.at(-1).jpegQuality, 90, "Auto is the default connection profile");
for (const [profile, quality] of qualityProfiles) {
  standalone.get("endpoint").value = "/custom-vnc";
  standalone.get("password").value = "testpass";
  standalone.get("encoding").value = profile;
  standalone.fire("settings-form", "submit");
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(standalone.started.at(-1).jpegQuality, quality);
  assert.equal(standalone.started.at(-1).url, "/custom-vnc");
  assert.equal(standalone.started.at(-1).password, "testpass");
  assert.equal(standalone.get("quality").value, profile);
}
standalone.fire("quality", "change", { target: { value: "balanced" } });
assert.equal(standalone.started.at(-1).jpegQuality, 70);
assert.equal(standalone.get("encoding").value, "balanced");

const rdpOnly = await openViewer({ protocol: "rdp", ws_path: "", password_required: false, rdp_port: 3389 });
rdpOnly.fire("connect-card", "submit");
rdpOnly.fire("reconnect", "click");
assert.equal(rdpOnly.started.length, 0, "RDP-only should not open a WebSocket");
assert.equal(rdpOnly.get("card-title").textContent, "RDP-only server");
const authCalls = [];
const customized = await openViewer({ protocol: "native", password_required: true }, {
  labels: { Connected: "Conectado", Paused: "Pausado", Copy: "Copiar" },
  shortcuts: [{ label: "Abrir", keys: ["Control", "o"] }],
  keepLastFrameOnDisconnect: true,
  async onAuth(password) {
    authCalls.push(password);
    return { token: "fixture-token", url: "/special-session", previewUrl: "/special-preview" };
  },
});
assert.equal(customized.get("panel-keys").children.length, 1);
assert.equal(customized.get("panel-keys").children[0].textContent, "Abrir");
await customized.ui.connect({ password: "user-entered" });
assert.equal(customized.get("status").textContent, "Conectado");
assert.equal(customized.started[0].keepLastFrameOnDisconnect, true);
assert.equal(new URL(customized.started[0].url).pathname, "/special-session");
assert.equal(new URL(customized.started[0].previewUrl).pathname, "/special-preview");
customized.ui.pause();
assert.equal(customized.get("status").textContent, "Pausado");
await customized.ui.resume();
assert.equal(customized.get("status").textContent, "Conectado");
assert.equal(customized.started[1].token, "fixture-token");
assert.deepEqual(authCalls, ["user-entered"]);
const nativeInfo = { protocol: "native", auth_path: "/api/auth", session_path: "/session", preview_path: "/session/preview", password_required: true };
const signIns = [];
const cookie = await openViewer(nativeInfo, {}, async (url, request) => {
  signIns.push([url.href, request]);
  return { ok: true, json() { throw new Error("Do not read the token response"); } };
});
await assert.rejects(cookie.ui.connect({ password: "local", url: "ws://localhost:9999/session" }), /requires same-origin WebSockets/);
assert.equal(signIns.length, 0);
await cookie.ui.connect({ password: "local", url: "/session" });
assert.equal(signIns[0][0], "http://localhost/api/auth");
assert.equal(signIns[0][1].credentials, "same-origin");
assert.equal(signIns[0][1].redirect, "error");
assert.equal(cookie.started[0].token, undefined);
assert.equal(new URL(cookie.started[0].url).searchParams.has("token"), false);
assert.equal(new URL(cookie.started[0].previewUrl).searchParams.has("token"), false);
await assert.rejects(cookie.ui.connect({ url: "/session", previewUrl: "ws://localhost:9999/session/preview" }), /requires same-origin WebSockets/);
await cookie.ui.connect({ url: "wss://example.test/session", token: "explicit-token" });
assert.equal(cookie.started.at(-1).token, "explicit-token");
cookie.get("stats").hidden = false;
cookie.viewer.stats = { receivedBytes: 1048576, sentBytes: 2097152 };
cookie.viewer.handlers.get("stats")({ detail: cookie.viewer.getStats() });
assert.equal(cookie.get("stats-received").textContent, "1.00 MiB");
const redirect = await openViewer({ ...nativeInfo, auth_path: "https://example.test/api/auth" }, {}, () => assert.fail("Must not POST password to a cross-origin auth endpoint"));
await assert.rejects(redirect.ui.connect({ password: "local" }), /requires a same-origin endpoint/);
for (const canManage of [false, true]) {
  const menu = await openViewer({ protocol: "native" });
  const mutations = [];
  Object.assign(menu.viewer, {
    capabilities: 2 ** 6 + (canManage ? 2 ** 7 : 0),
    async listDisplays() { return [{ ID: "one" }, { ID: "two" }]; },
    async displayModes() { return [640, 800].map(X => ({ ID: String(X), PixelSize: { X, Y: 480 } })); },
    async switchDisplay(id) { mutations.push(["display", id]); },
    async setDisplayMode(id, mode) { mutations.push(["mode", id, mode]); },
  });
  await menu.ui.connect();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(menu.get("display-list").options.length, 2);
  assert.equal(menu.get("display-resolution").options.length, 2);
  assert.equal(menu.get("display-list").disabled, !canManage);
  assert.equal(menu.get("display-resolution").disabled, !canManage);
  menu.get("display-list").value = "two";
  menu.get("display-resolution").value = "800";
  menu.fire("display-list", "change");
  menu.fire("display-resolution", "change");
  assert.deepEqual(mutations, canManage ? [["display", "two"], ["mode", "two", "800"]] : []);
  menu.ui.setInputEnabled(false);
  assert.equal(menu.get("display-list").disabled, true);
  assert.equal(menu.get("display-resolution").disabled, true);
}
console.log("PASS display and mode selectors honor displayManagement and read-only state");
for (const [info, expected] of [
  [null, 0],
  [{ protocol: "rdp", password_required: false }, 0],
  [{ protocol: "native", session_path: "/session", password_required: true }, 0],
  [{ protocol: "native", session_path: "/session", password_required: false }, 1],
  [{ protocol: "rfb", ws_path: "/vnc", password_required: false }, 1],
]) {
  let connections = 0;
  const desktop = { async connect() { connections++; }, removeAttribute() {}, setAttribute() {} };
  await vm.runInNewContext(bootstrap, {
    document: { querySelector: () => desktop }, AbortSignal,
    fetch: async () => ({ ok: !!info, json: async () => info }),
  });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(connections, expected);
}
console.log("PASS quickstart controls: Auto default, all four quality profiles, manual settings, RDP-only, labels, shortcuts, custom auth, cookie-only built-in sign-in, received bytes, pause and resume");
