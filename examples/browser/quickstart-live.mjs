// Run the shipped viewer with Chromium and the real Cobra serve command.
// Usage: node quickstart-live.mjs /path/go-desktop /path/web
// Set CHROMIUM_BIN, PLAYWRIGHT_PACKAGE, SCREENSHOT or SCREENSHOT_SLOW as needed.
import { createRequire } from "node:module";
import { spawn } from "node:child_process";
import assert from "node:assert/strict";
import { resolve } from "node:path";
const require = createRequire(import.meta.url);
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE || "playwright");
const [cli, web] = process.argv.slice(2);
assert(cli && web, "CLI binary + web directory required");
const testPassword = "Q7d!2mXe"; // test fixture only, never a user's credential
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const children = [];

// 启动本地合成桌面并从 CLI 输出读取 Web 地址。
async function peer(protocol, password = "") {
  // 1. 用临时回环端口启动各个监听器。
  const child = spawn(cli, ["serve", "--synthetic", "--protocol", protocol,
    "--http", "127.0.0.1:0", "--vnc-listen", "127.0.0.1:0", "--rdp-listen", "127.0.0.1:0",
    "--web-dir", web, "--width", "640", "--height", "360", "--fps", "6", "--password", password],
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

const phase = (page, value) => page.waitForFunction(p => document.querySelector("#status").dataset.phase === p, value);
const openPanel = (page, panel) => page.locator(`.topbar [data-panel="${panel}"]`).click();
const pixels = (canvas, rect) => canvas.evaluate((c, r) => Array.from(c.getContext("2d").getImageData(...r).data), rect);
const ready = async page => {
  await phase(page, "ready");
  await page.locator("#screen").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelector("#screen").width === 640 && document.querySelector("#screen").height === 360);
};
const login = async (page, password) => {
  await page.locator("#login-password").fill(password);
  await page.locator("#login-password").press("Enter");
};

let browser;
try {
  const auth = await peer("vnc", testPassword);
  browser = await chromium.launch({
    executablePath: process.env.CHROMIUM_BIN || undefined,
    headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, permissions: ["clipboard-read", "clipboard-write"] });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  let connections = 0;
  const errors = [];
  page.on("websocket", () => { connections++; });
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(auth);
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
    const ctx = document.querySelector("#screen").getContext("2d");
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
  await second.waitForFunction(value => document.querySelector("#clip-remote").value === value, text);
  await second.close();
  await page.keyboard.press("Escape");

  await openPanel(page, "view");
  assert.equal(await page.locator("#quality").inputValue(), "auto");
  await page.locator("#show-stats").check();
  await page.keyboard.press("Escape");
  await page.locator("#stats").waitFor({ state: "visible" });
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

  const none = await peer("vnc");
  await page.goto(none);
  await ready(page);
  assert.equal(await page.locator("#login-password").isVisible(), false);
  console.log("PASS passwordless browser: automatic connection");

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
}
