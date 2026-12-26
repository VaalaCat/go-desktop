// Exercise the shipped connection and quality controls without a browser install.
import { readFile } from "node:fs/promises";
import vm from "node:vm";
import assert from "node:assert/strict";

const html = await readFile(new URL("index.html", import.meta.url), "utf8");
const source = (await readFile(new URL("viewer.js", import.meta.url), "utf8"))
  .replace('import { DesktopViewer } from "./desktop-viewer.js";', "");
const qualityProfiles = [["auto", 90], ["exact", 0], ["balanced", 70], ["fast", 50]];
const ids = [...html.matchAll(/\bid="([^"]+)"/g)].map(([, id]) => id);
for (const id of ["quality", "encoding"]) {
  const select = html.match(new RegExp(`<select id="${id}"[^>]*>(.*?)</select>`, "s"));
  assert(select, `No ${id} select`);
  const values = [...select[1].matchAll(/<option value="([^"]+)"/g)].map(([, value]) => value);
  assert.deepEqual(values, qualityProfiles.map(([profile]) => profile));
}

// 运行真实的 UI 事件处理，记录传给 DesktopViewer 的启动选项。
async function openViewer(info) {
  // 1. 提供初始化和连接表单需要的 DOM 与浏览器方法。
  const elements = new Map();
  const element = () => ({
    set id(value) { elements.set(value, this); },
    value: "", textContent: "", dataset: {}, handlers: new Map(),
    addEventListener(type, handler) { this.handlers.set(type, handler); },
    querySelector: () => ({ setAttribute() {} }), querySelectorAll: () => [],
    append() {}, replaceChildren() {}, setAttribute() {}, matches: () => false,
    focus() {},
  });
  for (const id of ids) elements.set(id, element());
  elements.get("soft-input").hidden = true;
  const get = id => {
    assert(elements.has(id), `Unknown element ${id}`);
    return elements.get(id);
  };
  const started = [];
  class Viewer {
    state = { phase: "idle", inputEnabled: false };
    handlers = new Map();
    addEventListener(type, handler) { this.handlers.set(type, handler); }
    async start(options) {
      started.push(options);
      this.state = { phase: "ready", inputEnabled: false };
      this.handlers.get("state")({ detail: this.state });
    }
    setInputEnabled(inputEnabled) { this.state.inputEnabled = inputEnabled; }
  }
  // 2. 加载页面，等待部署信息请求和可能的自动连接。
  vm.runInNewContext(source, {
    DesktopViewer: Viewer,
    document: { getElementById: get, querySelectorAll: () => [], createElement: () => element(), addEventListener() {} },
    window: { addEventListener() {} }, location: new URL("http://localhost/"),
    ResizeObserver: class { observe() {} }, matchMedia: () => ({ matches: false, addEventListener() {} }),
    AbortSignal, performance, clearTimeout, cancelAnimationFrame() {},
    fetch: async () => ({ ok: !!info, json: async () => info }),
  });
  await new Promise(resolve => setImmediate(resolve));
  return { get, started, fire: (id, type, event = {}) => get(id).handlers.get(type)({ preventDefault() {}, ...event }) };
}

const standalone = await openViewer(null);
assert.equal(standalone.started.length, 0, "Standalone should wait for the manual Connect button");
standalone.fire("connect-card", "submit");
assert.equal(standalone.started.at(-1).jpegQuality, 90, "Auto is the default connection profile");
for (const [profile, quality] of qualityProfiles) {
  standalone.get("endpoint").value = "/custom-vnc";
  standalone.get("password").value = "testpass";
  standalone.get("encoding").value = profile;
  standalone.fire("settings-form", "submit");
  assert.equal(standalone.started.at(-1).jpegQuality, quality);
  assert.equal(standalone.started.at(-1).url, "/custom-vnc");
  assert.equal(standalone.started.at(-1).password, "testpass");
  assert.equal(standalone.get("quality").value, profile);
}
standalone.fire("quality", "change", { target: { value: "balanced" } });
assert.equal(standalone.started.at(-1).jpegQuality, 70);
assert.equal(standalone.get("encoding").value, "balanced");

const rdpOnly = await openViewer({ ws_path: "", password_required: false, rdp_port: 3389 });
rdpOnly.fire("connect-card", "submit");
rdpOnly.fire("reconnect", "click");
assert.equal(rdpOnly.started.length, 0, "RDP-only should not open a WebSocket");
assert.equal(rdpOnly.get("card-title").textContent, "RDP-only server");
console.log("PASS quickstart controls: Auto default, all four quality profiles, manual settings, and RDP-only without a WebSocket");
