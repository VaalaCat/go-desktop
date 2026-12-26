import { DesktopViewer } from "./desktop-viewer.js";

const $ = id => document.getElementById(id);
const stage = $("stage"), screen = $("screen"), stack = $("canvas-stack"), cursor = $("local-cursor");
const viewer = new DesktopViewer({ canvas: screen, cursorCanvas: $("cursor"), bindPointer: false });
const coarsePointer = matchMedia("(pointer: coarse)");
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)");
const qualityProfiles = { auto: 90, exact: 0, balanced: 70, fast: 50 };
const phaseLabels = { idle: "Disconnected", loading: "Loading", connecting: "Connecting", ready: "Connected", disconnected: "Disconnected", error: "Failed" };
const panelTitles = { more: "More", view: "View", keys: "Keys", clipboard: "Clipboard", clients: "Clients" };
const frameActions = [...document.querySelectorAll("[data-frame-action]")];
const chords = [...document.querySelectorAll("[data-chord]")];
const zoomButtons = [...document.querySelectorAll("[data-zoom]")];
const fullscreenButtons = [...document.querySelectorAll('[data-action="fullscreen"]')];
const modifiers = [...document.querySelectorAll("[data-modifier]")];
const popover = $("popover"), keyboard = $("soft-input");
const clamp = (value, min, max) => Math.max(min, Math.min(max, value));
const distance = (a, b) => Math.hypot(b.x - a.x, b.y - a.y);
const midpoint = (a, b) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });
const touchName = () => touchMode === "trackpad" ? "Trackpad" : "Direct";
const isConnected = () => viewer.state.phase === "ready";
const canInput = () => viewer.state.inputEnabled;
const isConnecting = () => ["loading", "connecting"].includes(viewer.state.phase);
const isLocked = () => info?.view_only === true;
const isRDPOnly = () => info?.ws_path === "" && !connection.url;
const pointOf = event => ({ x: event.clientX, y: event.clientY });
const mouseButtons = buttons => (buttons & 1) | ((buttons & 2) << 1) | ((buttons & 4) >> 1);

let info, discovering = true, passwordPrompt = false, connectionError = "";
let connection = { url: "/vnc", password: "", quality: "auto" };
let connectionAttempt = 0, wantsControl = true;
let touchMode = coarsePointer.matches ? "trackpad" : "direct";
let panel, panelTrigger, panelFromMore = false;
let width = 0, height = 0, viewWidth = 0, viewHeight = 0;
let scale = 1, viewX = 0, viewY = 0, zoomMode = "fit";
let pointer = null, pointerSentAt = 0, lastInputType = "", following = 0;
let mouseDrag, touchGesture, virtualKeyboardInset = 0;
const touches = new Map();
const pendingModifiers = new Set();
let composing = false, compositionCommit = "";
let renderedFrames = 0, fps = 0, statsTime = performance.now(), operationTimer;

function setMessage(element, message) {
  element.textContent = message;
  element.hidden = !message;
}

function reportOperation(message) {
  clearTimeout(operationTimer);
  setMessage($("operation-error"), message);
  if (message) operationTimer = setTimeout(() => setMessage($("operation-error"), ""), 5000);
}

function updateInterface() {
  const { phase, inputEnabled } = viewer.state;
  const connecting = isConnecting(), ready = phase === "ready", locked = isLocked();
  $("status").dataset.phase = discovering ? "loading" : phase;
  const label = discovering ? "Loading" : isRDPOnly() ? "RDP only" : phaseLabels[phase];
  if ($("status").textContent !== label) $("status").textContent = label;
  stage.dataset.input = inputEnabled;
  const inputLabel = inputEnabled ? "Control" : "Read only";
  const inputButton = $("input-mode");
  inputButton.disabled = !ready || locked;
  inputButton.setAttribute("aria-pressed", String(!inputEnabled));
  inputButton.setAttribute("aria-label", inputLabel);
  inputButton.title = locked ? "This server allows viewing only" : "Toggle keyboard and pointer control";
  inputButton.querySelector("span").textContent = inputLabel;
  inputButton.querySelector("use").setAttribute("href", inputEnabled ? "#i-pointer" : "#i-eye");
  $("keyboard").disabled = !inputEnabled;
  if (!inputEnabled && !keyboard.hidden) closeKeyboard();
  for (const button of chords) button.disabled = !inputEnabled;
  $("send-clip").disabled = !ready || !inputEnabled;
  $("copy-remote").disabled = !$("clip-remote").value;
  $("reconnect").disabled = !connection.url || discovering || connecting;
  $("disconnect").disabled = !ready && !connecting;
  $("settings-connect").disabled = discovering || connecting;
  $("settings-connect").textContent = connecting ? "Connecting…" : ready ? "Reconnect" : "Connect";
  $("settings-form").querySelectorAll("input, select").forEach(field => { field.disabled = connecting || discovering; });
  $("quality").disabled = !connection.url || connecting || discovering;
  for (const button of frameActions) button.disabled = !width;
  $("stats-input").textContent = inputLabel;
  $("stats-touch").textContent = touchName();
  $("stats-mode").textContent = info?.mode === "native" ? "Native desktop" : info?.mode === "synthetic" ? "Synthetic desktop" : "Standalone";
  $("stats-protocol").textContent = location.protocol === "https:" ? "RFB / WSS" : "RFB / WebSocket";
  if (panel === "clients") updateClientStatus();
  renderConnectionCard(ready, connecting, phase);
  renderView();
}

function renderConnectionCard(ready, connecting, phase) {
  const card = $("connect-card");
  card.hidden = ready && !!width;
  if (card.hidden) return;
  const rdpOnly = isRDPOnly();
  const login = passwordPrompt && !ready;
  const busy = discovering || connecting || ready;
  $("login-field").hidden = !login;
  $("login-password").disabled = busy || !login;
  $("login-password").required = login;
  $("login-password").setAttribute("aria-invalid", String(login && !!connectionError));
  $("card-actions").hidden = busy && !login;
  $("connect").hidden = rdpOnly;
  $("connect").disabled = busy || rdpOnly;
  $("rdp-details").hidden = !rdpOnly;
  if (!rdpOnly) setMessage($("rdp-feedback"), "");
  $("connect").textContent = connecting ? "Connecting…" : "Connect";
  $("card-settings").hidden = login;
  card.querySelector(".card-icon use").setAttribute("href", login ? "#i-lock" : "#i-display");
  $("card-title").textContent = rdpOnly ? "RDP-only server" : login ? "Unlock remote desktop" : busy ? "Opening remote desktop" : phase === "error" ? "Couldn’t connect" : "Remote desktop";
  $("card-description").textContent = rdpOnly ? "Connect with an external RDP client." : login ? "Enter the desktop password to connect." : discovering ? "Checking connection settings…" : ready ? "Waiting for the first frame…" : connecting ? "Connecting to the remote display…" : "Connect to view and control the remote display.";
  setMessage($("card-error"), connectionError);
}

// 应用连接配置并进入 RFB 会话。
async function connectDesktop(options, fromSettings = false) {
  // 1. 清理上一个会话的交互和反馈。
  const attempt = ++connectionAttempt;
  cancelPointers();
  connection = options;
  $("quality").value = $("encoding").value = options.quality;
  connectionError = "";
  setMessage($("settings-error"), "");
  setMessage($("clip-feedback"), "");
  $("clip-remote").value = "";
  reportOperation("");
  if (!fromSettings) closePanel();
  // 2. 连接并按服务端权限启用控制。
  try {
    await viewer.start({
      url: options.url, password: options.password, allowTrustedNone: !options.password,
      allowSameOriginPlaintext: true, allowCrossOrigin: true,
      clipboard: true, jpegQuality: qualityProfiles[options.quality],
    });
    if (attempt !== connectionAttempt || !isConnected()) return;
    passwordPrompt = false;
    if (wantsControl && !isLocked()) viewer.setInputEnabled(true);
    $("login-password").value = $("password").value = "";
    if (fromSettings && panel === "clients") closePanel();
  } catch (error) {
    if (attempt !== connectionAttempt || error.name === "AbortError") return;
    const authFailed = /authentication failed|security type|VNCAuth/i.test(error.message);
    if (authFailed) {
      passwordPrompt = true;
      connection = { ...options, password: "" };
      $("login-password").value = $("password").value = "";
    }
    connectionError = authFailed ? (options.password ? "Incorrect password. Try again." : "This desktop requires a password.") : error.message;
    if (fromSettings && panel === "clients") setMessage($("settings-error"), connectionError);
    updateInterface();
    if (authFailed && !fromSettings) $("login-password").focus({ preventScroll: true });
  }
}

viewer.addEventListener("state", ({ detail }) => {
  if (detail.error && !connectionError) connectionError = detail.error;
  if (!detail.inputEnabled) cancelPointers();
  updateInterface();
});
viewer.addEventListener("operationerror", ({ detail }) => reportOperation(detail.message));
viewer.addEventListener("clipboard", ({ detail }) => {
  $("clip-remote").value = detail.text;
  $("copy-remote").disabled = !detail.text;
});
viewer.addEventListener("cursor", ({ detail }) => {
  if (!detail.visible || performance.now() - pointerSentAt < 160) return;
  pointer = { x: detail.x, y: detail.y };
  positionCursor();
  followPointer();
});
viewer.addEventListener("frame", ({ detail }) => {
  renderedFrames++;
  if (width === detail.width && height === detail.height) return;
  const previousWidth = width, previousHeight = height;
  width = detail.width;
  height = detail.height;
  if (pointer && previousWidth) pointer = { x: pointer.x * width / previousWidth, y: pointer.y * height / previousHeight };
  else if (touchMode === "trackpad") pointer = { x: width / 2, y: height / 2 };
  resizeView();
  updateInterface();
});
viewer.addEventListener("stats", ({ detail }) => {
  if (!detail.sequence && width) {
    width = height = 0;
    pointer = null;
    lastInputType = "";
    zoomMode = "fit";
    renderedFrames = fps = 0;
    statsTime = performance.now();
    cancelAnimationFrame(following);
    following = 0;
    updateInterface();
  }
  const elapsed = performance.now() - statsTime;
  if (elapsed < 1000) return;
  fps = renderedFrames * 1000 / elapsed;
  renderedFrames = 0;
  statsTime += elapsed;
  if (!$("stats").hidden) updateStats();
});

function updateStats() {
  const stats = viewer.stats;
  $("stats-size").textContent = width ? `${width} × ${height}` : "—";
  $("stats-fps").textContent = width ? fps.toFixed(1) : "—";
  $("stats-frames").textContent = width ? stats.sequence.toLocaleString("en") : "—";
}

// 从浏览器获取部署信息；独立部署保留手动连接。
async function discoverDesktop() {
  // 1. 读取同源元数据。
  try {
    const response = await fetch("/api/info", { signal: AbortSignal.timeout(3500), cache: "no-store" });
    if (response.ok) {
      const result = await response.json();
      if (typeof result?.password_required === "boolean" && typeof result.ws_path === "string") info = result;
    }
  } catch { /* 独立部署没有元数据。 */ }
  // 2. 显示登录卡片或直接连接。
  discovering = false;
  if (info) {
    connection.url = info.ws_path;
    $("endpoint").value = connection.url;
    passwordPrompt = !!connection.url && info.password_required;
  }
  renderClients();
  updateInterface();
  if (info?.ws_path && !passwordPrompt) void connectDesktop(connection);
}

$("connect-card").addEventListener("submit", event => {
  event.preventDefault();
  if (!connection.url || discovering || isConnecting() || isConnected()) return;
  const password = passwordPrompt ? $("login-password").value : connection.password;
  void connectDesktop({ ...connection, password });
});
$("settings-form").addEventListener("submit", event => {
  event.preventDefault();
  const url = $("endpoint").value.trim();
  if (!url || discovering || isConnecting()) return;
  const password = $("password").value || (url === connection.url ? connection.password : "");
  void connectDesktop({ url, password, quality: $("encoding").value }, true);
});
$("reconnect").addEventListener("click", () => {
  if (!connection.url) return;
  if (passwordPrompt && !connection.password) {
    closePanel();
    $("login-password").focus({ preventScroll: true });
  } else void connectDesktop(connection);
});
$("disconnect").addEventListener("click", () => {
  ++connectionAttempt;
  cancelPointers();
  closePanel();
  connectionError = "";
  viewer.stop();
});
$("quality").addEventListener("change", event => {
  connection.quality = $("encoding").value = event.target.value;
  if (isConnected()) void connectDesktop(connection);
});
$("input-mode").addEventListener("click", () => {
  wantsControl = !canInput();
  if (!wantsControl) cancelPointers();
  viewer.setInputEnabled(wantsControl);
});

function renderTouchMode() {
  const button = $("touch-mode"), trackpad = touchMode === "trackpad";
  button.setAttribute("aria-label", touchName());
  button.setAttribute("aria-pressed", String(trackpad));
  button.querySelector("span").textContent = touchName();
  button.querySelector("use").setAttribute("href", trackpad ? "#i-trackpad" : "#i-touch");
  $("pan-hint").textContent = coarsePointer.matches ? (trackpad ? "Pinch to zoom and pan. Slide two fingers to scroll remotely." : "Pinch to zoom or slide two fingers to pan.") : "Alt-drag or Alt-scroll to pan. Ctrl-scroll to zoom.";
  $("stats-touch").textContent = touchName();
  positionCursor();
}
$("touch-mode").addEventListener("click", () => {
  cancelPointers();
  touchMode = touchMode === "trackpad" ? "direct" : "trackpad";
  renderTouchMode();
});
coarsePointer.addEventListener("change", () => {
  cancelPointers();
  touchMode = coarsePointer.matches ? "trackpad" : "direct";
  renderTouchMode();
});

// 在单个原生弹层中切换工具面板。
function showPanel(name, trigger, fromMore = false, focus = true) {
  // 1. 更新面板内容和工具栏展开状态。
  panelTrigger?.setAttribute("aria-expanded", "false");
  panel = name;
  panelTrigger = trigger;
  panelFromMore = fromMore;
  trigger.setAttribute("aria-expanded", "true");
  for (const key of Object.keys(panelTitles)) $("panel-" + key).hidden = key !== name;
  $("popover-title").textContent = panelTitles[name];
  $("popover-back").hidden = !fromMore || name === "more";
  if (name === "clients") updateClientStatus();
  // 2. 按触发按钮位置展开，设置弹层内的焦点。
  positionPanel();
  if (!popover.matches(":popover-open")) popover.showPopover({ source: trigger });
  popover.scrollTop = 0;
  if (focus) (fromMore && name !== "more" ? $("popover-back") : $("popover-close")).focus({ preventScroll: true });
}

function positionPanel() {
  if (!panelTrigger) return;
  const rect = panelTrigger.getBoundingClientRect();
  const panelWidth = panel === "clients" ? 384 : panel === "clipboard" ? 344 : panel === "more" || panel === "keys" ? 220 : 292;
  const heightLimit = visualViewport ? visualViewport.height + visualViewport.offsetTop : innerHeight;
  const top = Math.min(rect.bottom + 5, Math.max(52, heightLimit - 260));
  const maxRight = Math.max(8, innerWidth - Math.min(panelWidth, innerWidth - 16) - 8);
  popover.style.setProperty("--popover-top", `${top}px`);
  popover.style.setProperty("--popover-right", `${clamp(innerWidth - rect.right, 8, maxRight)}px`);
  popover.style.setProperty("--popover-width", `${panelWidth}px`);
  popover.style.setProperty("--popover-bottom", `${heightLimit}px`);
}
function closePanel(restoreFocus = false) {
  const trigger = panelTrigger;
  if (popover.matches(":popover-open")) popover.hidePopover();
  if (restoreFocus) trigger?.focus({ preventScroll: true });
}
popover.addEventListener("beforetoggle", event => {
  if (event.newState !== "closed") return;
  panelTrigger?.setAttribute("aria-expanded", "false");
  panel = panelTrigger = null;
  panelFromMore = false;
});
for (const trigger of document.querySelectorAll("[data-panel]")) {
  trigger.addEventListener("click", () => {
    if (popover.matches(":popover-open") && panelTrigger === trigger && !panelFromMore) {
      closePanel();
      return;
    }
    showPanel(trigger.dataset.panel, trigger);
    if (trigger === $("card-settings")) $("connection-settings").open = true;
  });
}
for (const button of document.querySelectorAll("[data-subpanel]")) {
  button.addEventListener("click", () => showPanel(button.dataset.subpanel, panelTrigger, true));
}
$("popover-back").addEventListener("click", () => showPanel("more", panelTrigger));
$("popover-close").addEventListener("click", () => closePanel(true));
popover.addEventListener("keydown", event => {
  if (event.key !== "Escape") return;
  event.preventDefault();
  closePanel(true);
});
window.addEventListener("resize", () => {
  if (panelTrigger && !panelTrigger.getClientRects().length) closePanel();
  else positionPanel();
});

function updateClientStatus() {
  $("client-web-status").textContent = isRDPOnly() ? "Not available" : $("status").textContent;
  $("client-web-endpoint").textContent = connection.url;
}

// 在 Clients 和 RDP-only 卡片展示同一份 RDP 连接信息。
function renderClients() {
  const host = location.hostname;
  const rdp = [
    ["RDP address", info?.rdp_port > 0 ? `${host}:${info.rdp_port}` : ""],
    ["RDP username", info?.rdp_port > 0 ? info.rdp_username : ""],
    ["RDP TLS SHA-256 fingerprint", info?.rdp_fingerprint],
  ];
  // 1. 生成 Clients 列表，再更新实时 WebSocket 状态。
  const clients = $("client-rows"), clientFeedback = $("client-feedback");
  clients.replaceChildren(clientRow("WebSocket", connection.url, clientFeedback));
  if (info) {
    const vncAddress = info.vnc_port > 0 ? `${host}:${info.vnc_port}` : "";
    clients.append(clientRow("VNC", vncAddress, clientFeedback));
    for (const [label, value] of rdp) {
      if (value || label === "RDP address") clients.append(clientRow(label, value, clientFeedback));
    }
  }
  updateClientStatus();
  // 2. 仅在 RDP-only 模式填充卡片的连接信息。
  if (isRDPOnly()) {
    $("rdp-details").replaceChildren(...rdp.filter(([, value]) => value)
      .map(([label, value]) => clientRow(label, value, $("rdp-feedback"))));
  }
}

// 创建一条地址或身份信息，附带可用的复制按钮。
function clientRow(label, value, feedback) {
  // 1. 填写字段和值；WebSocket 状态随会话更新。
  const row = document.createElement("div"), name = document.createElement("dt"), data = document.createElement("dd");
  row.className = "client-row";
  name.textContent = label;
  const details = document.createElement("div");
  details.append(name, data);
  row.append(details);
  const code = document.createElement("code");
  code.textContent = value || "Not available";
  if (label === "WebSocket") {
    const status = document.createElement("span");
    status.id = "client-web-status";
    code.id = "client-web-endpoint";
    data.append(status);
  }
  data.append(code);
  // 2. 仅给有值的行提供复制操作。
  if (value) {
    const button = document.createElement("button");
    button.textContent = "Copy";
    button.type = "button";
    button.className = "secondary";
    button.setAttribute("aria-label", `Copy ${label}`);
    button.addEventListener("click", () => void copyText(code.textContent, button, feedback));
    row.append(button);
  }
  return row;
}

// 复制用户指定的文本，并在原按钮报告结果。
async function copyText(text, button, feedback) {
  // 1. 优先调用系统剪贴板，用选区复制兼容局域网 HTTP。
  const label = button.dataset.copyLabel ??= button.textContent;
  let copied = false;
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      copied = true;
    } else {
      const selection = document.createElement("textarea");
      selection.className = "soft-input";
      selection.value = text;
      button.parentElement.append(selection);
      selection.select();
      try { copied = document.execCommand("copy"); }
      finally { selection.remove(); button.focus({ preventScroll: true }); }
    }
  } catch { /* 下方显示复制失败。 */ }
  // 2. 更新复制按钮与反馈区域。
  if (!copied) {
    setMessage(feedback, "Clipboard unavailable. Select and copy the text instead.");
    return;
  }
  setMessage(feedback, "");
  button.textContent = "Copied";
  clearTimeout(Number(button.dataset.copyTimer));
  button.dataset.copyTimer = setTimeout(() => { button.textContent = label; }, 1600);
}
$("paste-local").addEventListener("click", async () => {
  try {
    $("clip-text").value = await navigator.clipboard.readText();
    setMessage($("clip-feedback"), "");
  } catch {
    $("clip-text").focus();
    setMessage($("clip-feedback"), "Paste into the text field using your device’s paste command.");
  }
});
$("copy-remote").addEventListener("click", event => void copyText($("clip-remote").value, event.currentTarget, $("clip-feedback")));
$("send-clip").addEventListener("click", () => {
  const accepted = canInput() && viewer.sendClipboard($("clip-text").value);
  setMessage($("clip-feedback"), accepted ? "Text sent." : "Couldn’t send text to the remote desktop.");
});
$("save").addEventListener("click", async () => {
  closePanel();
  try {
    const href = URL.createObjectURL(await viewer.capturePNG());
    const download = document.createElement("a");
    download.href = href;
    download.download = "remote-desktop.png";
    download.click();
    setTimeout(() => URL.revokeObjectURL(href), 1000);
  } catch (error) { reportOperation(error.message); }
});

for (const button of fullscreenButtons) {
  button.disabled = !document.fullscreenEnabled;
  button.addEventListener("click", async () => {
    closePanel();
    try {
      if (document.fullscreenElement) await document.exitFullscreen();
      else await document.documentElement.requestFullscreen();
    } catch { reportOperation("Fullscreen is not available in this browser."); }
  });
}
document.addEventListener("fullscreenchange", () => {
  const fullscreen = !!document.fullscreenElement;
  for (const button of fullscreenButtons) {
    const label = fullscreen ? "Exit fullscreen" : "Fullscreen";
    if (button.hasAttribute("aria-label")) button.setAttribute("aria-label", label);
    button.title = label;
    button.querySelector("use").setAttribute("href", fullscreen ? "#i-exit" : "#i-fullscreen");
    if (button.querySelector("span")) button.querySelector("span").textContent = label;
  }
});

// 缩放和平移按同一份本地坐标计算，再同步画布和光标。
function renderView() {
  // 1. 约束平移；未溢出的轴居中。
  if (!width || !viewWidth || !viewHeight) {
    stack.hidden = true;
    cursor.hidden = true;
    $("zoom-value").textContent = $("stats-zoom").textContent = "—";
    return;
  }
  const limitX = Math.max(0, (width * scale - viewWidth) / 2);
  const limitY = Math.max(0, (height * scale - viewHeight) / 2);
  viewX = clamp(viewX, -limitX, limitX);
  viewY = clamp(viewY, -limitY, limitY);
  const { x, y } = imageOrigin();
  stack.hidden = false;
  stack.style.transform = `translate(${x}px, ${y}px) scale(${scale})`;
  stage.dataset.pan = String(!canInput() && isZoomed());
  // 2. 同步缩放按钮、信息和光标位置。
  $("zoom-value").textContent = $("stats-zoom").textContent = `${Math.round(scale * 100)}%`;
  for (const button of zoomButtons) {
    const action = button.dataset.zoom;
    if (action === "fit" || action === "actual") button.setAttribute("aria-pressed", String(action === zoomMode));
    else button.disabled = action === "out" ? scale <= minZoom() : scale >= maxZoom();
  }
  positionCursor();
}
function imageOrigin() {
  return { x: (viewWidth - width * scale) / 2 + viewX, y: (viewHeight - height * scale) / 2 + viewY };
}
const fitZoom = () => Math.min(viewWidth / width, viewHeight / height);
const minZoom = () => Math.min(0.25, fitZoom());
const maxZoom = () => Math.max(3, fitZoom());
const isZoomed = () => width > 0 && (width * scale > viewWidth + 1 || height * scale > viewHeight + 1);
function resizeView() {
  viewWidth = stage.clientWidth;
  viewHeight = stage.clientHeight;
  if (width && viewWidth && viewHeight && zoomMode === "fit") scale = fitZoom();
  renderView();
  if (!mouseDrag && !touchGesture) followPointer();
}
function changeZoom(next, anchor, translateX = 0, translateY = 0) {
  const rect = stage.getBoundingClientRect();
  const x = anchor ? anchor.x - rect.left - viewWidth / 2 : 0;
  const y = anchor ? anchor.y - rect.top - viewHeight / 2 : 0;
  viewX = x - (x - viewX) * next / scale + translateX;
  viewY = y - (y - viewY) * next / scale + translateY;
  scale = next;
  renderView();
}
function panView(x, y) {
  viewX += x;
  viewY += y;
  renderView();
}
for (const button of zoomButtons) {
  button.addEventListener("click", () => {
    cancelAnimationFrame(following);
    following = 0;
    const action = button.dataset.zoom;
    switch (action) {
      case "fit":
      case "actual":
        zoomMode = action;
        viewX = viewY = 0;
        scale = action === "fit" ? fitZoom() : 1;
        renderView();
        break;
      default:
        zoomMode = "custom";
        changeZoom(clamp(scale * (action === "in" ? 1.25 : 0.8), minZoom(), maxZoom()));
    }
  });
}
new ResizeObserver(resizeView).observe(stage);

function positionCursor() {
  const showLocal = !!(width && pointer && canInput() && touchMode === "trackpad" && lastInputType !== "mouse");
  cursor.hidden = !showLocal;
  stage.dataset.localCursor = String(showLocal);
  if (!showLocal) return;
  const { x, y } = imageOrigin();
  cursor.style.transform = `translate(${x + pointer.x * scale}px, ${y + pointer.y * scale}px)`;
}

// 逐帧向光标所在边缘平移，直到它回到可视区。
function followPointer() {
  // 1. 手动平移和双指手势期间不接管视口。
  if (following || !$("follow").checked || !pointer || !isConnected() || !isZoomed() || mouseDrag?.pan || touchGesture?.pair) return;
  // 2. 按边距计算目标，限制在画面边界内。
  const tick = () => {
    following = 0;
    if (!pointer || !isConnected() || !$("follow").checked || mouseDrag?.pan || touchGesture?.pair) return;
    const { x, y } = imageOrigin();
    const marginX = Math.min(52, viewWidth * 0.17), marginY = Math.min(52, viewHeight * 0.17);
    const px = x + pointer.x * scale, py = y + pointer.y * scale;
    const dx = clamp(px, marginX, viewWidth - marginX) - px;
    const dy = clamp(py, marginY, viewHeight - marginY) - py;
    const beforeX = viewX, beforeY = viewY;
    const step = reduceMotion.matches || Math.max(Math.abs(dx), Math.abs(dy)) < 1 ? 1 : 0.22;
    if (Math.abs(dx) >= 0.3 || Math.abs(dy) >= 0.3) panView(dx * step, dy * step);
    if (Math.abs(viewX - beforeX) > 0.1 || Math.abs(viewY - beforeY) > 0.1) following = requestAnimationFrame(tick);
  };
  following = requestAnimationFrame(tick);
}
$("follow").addEventListener("change", followPointer);
$("show-stats").addEventListener("change", event => {
  $("stats").hidden = !event.target.checked;
  if (event.target.checked) updateStats();
});

function remotePoint(point, bounded = false) {
  if (!width) return null;
  const rect = stage.getBoundingClientRect(), origin = imageOrigin();
  const x = (point.x - rect.left - origin.x) / scale;
  const y = (point.y - rect.top - origin.y) / scale;
  if (!bounded && (x < 0 || y < 0 || x >= width || y >= height)) return null;
  return { x: clamp(x, 0, width - 1), y: clamp(y, 0, height - 1) };
}
function sendPointer(point, buttons = 0, wheel = 0) {
  if (!point || !canInput()) return false;
  if (!viewer.sendPointer(point.x, point.y, buttons, wheel)) return false;
  pointer = point;
  pointerSentAt = performance.now();
  positionCursor();
  followPointer();
  return true;
}
function clickPointer(point, button) {
  if (sendPointer(point, button)) sendPointer(point);
}
function pointerForTrackpad() {
  return pointer ?? remotePoint({ x: stage.getBoundingClientRect().left + viewWidth / 2, y: stage.getBoundingClientRect().top + viewHeight / 2 }, true);
}

// 处理鼠标的直接坐标和本地画面拖动。
function handleMouse(event) {
  const point = pointOf(event);
  lastInputType = "mouse";
  positionCursor();
  stage.dataset.mouseHover = String(canInput() && !!remotePoint(point));
  // 1. 捕获画面拖动或远端按钮拖动。
  if (event.type === "pointerdown") {
    const pan = isZoomed() && (event.altKey || (!canInput() && event.button === 0) || (event.button === 1 && !canInput()));
    const remote = !pan && remotePoint(point);
    if (!pan && (!remote || !canInput())) return;
    event.preventDefault();
    stage.setPointerCapture(event.pointerId);
    mouseDrag = { id: event.pointerId, pan, point };
    stage.dataset.drag = String(pan);
    if (!pan) {
      if (keyboard.hidden) screen.focus({ preventScroll: true });
      sendPointer(remote, mouseButtons(event.buttons));
    }
    return;
  }
  // 2. 拖动中持续更新；鼠标悬停也同步坐标。
  if (event.type === "pointermove") {
    if (mouseDrag?.pan) {
      panView(point.x - mouseDrag.point.x, point.y - mouseDrag.point.y);
      mouseDrag.point = point;
    } else sendPointer(remotePoint(point, !!mouseDrag), mouseButtons(event.buttons));
    return;
  }
  if (mouseDrag?.id !== event.pointerId) return;
  if (!mouseDrag.pan) sendPointer(remotePoint(point, true), mouseButtons(event.buttons));
  if (event.buttons) return;
  mouseDrag = undefined;
  stage.dataset.drag = "false";
}

const touchSlop = 7, longPressDelay = 460;
function beginTouch(event) {
  if (!width || touches.size >= 2) return;
  const now = performance.now(), point = pointOf(event);
  if (event.target.closest("button, input, select, textarea, form")) return;
  event.preventDefault();
  stage.setPointerCapture(event.pointerId);
  touches.set(event.pointerId, { start: point, point });
  lastInputType = "touch";
  stage.dataset.mouseHover = "false";
  positionCursor();
  if (!touchGesture) {
    const gesture = touchGesture = { startedAt: now, moved: false, down: false, pair: null };
    if (touchMode === "trackpad" && canInput()) {
      gesture.hold = setTimeout(() => {
        if (touchGesture !== gesture || gesture.moved) return;
        gesture.down = sendPointer(pointerForTrackpad(), 1);
      }, longPressDelay);
    }
  }
  if (touches.size !== 2) return;
  clearTimeout(touchGesture.hold);
  if (touchGesture.down) sendPointer(pointer);
  const [a, b] = [...touches.values()].map(touch => touch.point);
  touchGesture.down = false;
  touchGesture.pair = { startCenter: midpoint(a, b), center: midpoint(a, b), initialGap: distance(a, b), gap: distance(a, b), wheel: 0, kind: "" };
}

// 用同一帧里的两个触点区分捏合、滚轮和平移。
function moveTouchPair() {
  // 1. 更新中心点和间距，固定本次手势类型。
  const { pair } = touchGesture;
  pair.frame = 0;
  if (touches.size !== 2) return;
  const [a, b] = [...touches.values()].map(item => item.point);
  const gap = distance(a, b), center = midpoint(a, b);
  const pinchDistance = Math.abs(gap - pair.initialGap);
  const travel = distance(center, pair.startCenter);
  if (!pair.kind && pinchDistance >= 10 && pinchDistance > travel * 0.65) pair.kind = "pinch";
  if (!pair.kind && travel > 12) {
    const horizontal = Math.abs(center.x - pair.startCenter.x) > 1.25 * Math.abs(center.y - pair.startCenter.y);
    pair.kind = touchMode === "trackpad" && canInput() && !(horizontal && isZoomed()) ? "scroll" : "pan";
  }
  if (!pair.kind) return;
  // 2. 应用本地视图变化或发送远端滚轮 tick。
  const dx = center.x - pair.center.x, dy = center.y - pair.center.y;
  if (pair.kind === "pinch" && pair.gap > 0) {
    zoomMode = "custom";
    changeZoom(clamp(scale * gap / pair.gap, minZoom(), maxZoom()), pair.center, dx, dy);
  } else if (pair.kind === "pan") panView(dx, dy);
  else {
    pair.wheel += dy;
    while (Math.abs(pair.wheel) >= 24) {
      const down = pair.wheel > 0;
      sendPointer(pointerForTrackpad(), 0, down ? 8 : 16);
      pair.wheel += down ? -24 : 24;
    }
  }
  pair.center = center;
  pair.gap = gap;
}

// 记录触点，并更新单指或双指手势。
function moveTouch(event) {
  // 1. 记录触点，双指在下一动画帧统一派发。
  const touch = touches.get(event.pointerId);
  if (!touch || !touchGesture) return;
  const gesture = touchGesture, last = touch.point;
  touch.point = pointOf(event);
  if (gesture.pair) {
    if (!gesture.pair.frame && touches.size === 2) gesture.pair.frame = requestAnimationFrame(moveTouchPair);
    return;
  }
  // 2. 单指先越过点击容差，再派发相对坐标或直接拖动。
  const firstMove = !gesture.moved;
  if (firstMove && distance(touch.start, touch.point) < touchSlop && !gesture.down) return;
  gesture.moved = true;
  clearTimeout(gesture.hold);
  const origin = firstMove ? touch.start : last;
  const dx = touch.point.x - origin.x, dy = touch.point.y - origin.y;
  if (!canInput()) {
    if (isZoomed()) panView(dx, dy);
  } else if (touchMode === "trackpad") {
    const current = pointerForTrackpad(), gain = 1.15 / Math.max(scale, 0.28);
    sendPointer({ x: clamp(current.x + dx * gain, 0, width - 1), y: clamp(current.y + dy * gain, 0, height - 1) }, gesture.down ? 1 : 0);
  } else {
    if (firstMove) gesture.down = sendPointer(remotePoint(touch.start), 1);
    if (gesture.down) sendPointer(remotePoint(touch.point, true), 1);
  }
}

function endTouch(event) {
  const touch = touches.get(event.pointerId), gesture = touchGesture;
  if (!touch || !gesture) return;
  if (event.type === "pointercancel" || event.type === "lostpointercapture") {
    cancelPointers();
    return;
  }
  if (gesture.pair?.frame) {
    cancelAnimationFrame(gesture.pair.frame);
    moveTouchPair();
  }
  touches.delete(event.pointerId);
  clearTimeout(gesture.hold);
  if (gesture.pair) {
    if (touches.size) return;
    if (!gesture.pair.kind && !gesture.moved && performance.now() - gesture.startedAt < 330 && touchMode === "trackpad") clickPointer(pointerForTrackpad(), 4);
  } else if (gesture.down) {
    sendPointer(touchMode === "trackpad" ? pointer : remotePoint(pointOf(event), true));
  } else if (!gesture.moved) {
    clickPointer(touchMode === "trackpad" ? pointerForTrackpad() : remotePoint(pointOf(event)), 1);
  }
  touchGesture = undefined;
}
function cancelPointers() {
  clearTimeout(touchGesture?.hold);
  if (touchGesture?.pair?.frame) cancelAnimationFrame(touchGesture.pair.frame);
  if (touchGesture?.down || (mouseDrag && !mouseDrag.pan)) sendPointer(pointer);
  const ids = [...touches.keys(), mouseDrag?.id].filter(id => id !== undefined);
  touchGesture = mouseDrag = undefined;
  touches.clear();
  for (const id of ids) if (stage.hasPointerCapture(id)) stage.releasePointerCapture(id);
  stage.dataset.drag = "false";
  stage.dataset.mouseHover = "false";
}
for (const type of ["pointerdown", "pointermove", "pointerup", "pointercancel", "lostpointercapture"]) {
  stage.addEventListener(type, event => {
    if (event.type === "pointerdown" && event.target.closest("form")) return;
    if (event.pointerType === "touch" || touches.has(event.pointerId)) {
      if (type === "pointerdown") beginTouch(event);
      else if (type === "pointermove") moveTouch(event);
      else endTouch(event);
    } else if (type === "pointercancel" || type === "lostpointercapture") {
      if (mouseDrag?.id === event.pointerId) cancelPointers();
    } else if (event.type !== "pointerdown" || event.isPrimary) handleMouse(event);
  });
}
stage.addEventListener("pointerleave", () => { stage.dataset.mouseHover = "false"; });
stage.addEventListener("contextmenu", event => {
  if (width && event.target === screen) event.preventDefault();
});
let wheelRemainder = 0;
stage.addEventListener("wheel", event => {
  if (!width || event.target.closest("form")) return;
  const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? viewHeight : 1;
  const dx = event.deltaX * unit, dy = event.deltaY * unit;
  if (event.ctrlKey || event.metaKey) {
    event.preventDefault();
    zoomMode = "custom";
    changeZoom(clamp(scale * Math.exp(-dy / 500), minZoom(), maxZoom()), pointOf(event));
  } else if (isZoomed() && (event.altKey || !canInput())) {
    event.preventDefault();
    panView(-dx, -dy);
  } else {
    const remote = remotePoint(pointOf(event));
    if (!remote || !canInput()) return;
    event.preventDefault();
    const horizontal = Math.abs(dx) > Math.abs(dy);
    wheelRemainder += horizontal ? dx : dy;
    if (Math.abs(wheelRemainder) < 32) return;
    const bit = horizontal ? (wheelRemainder < 0 ? 32 : 64) : (wheelRemainder < 0 ? 8 : 16);
    sendPointer(remote, mouseButtons(event.buttons), bit);
    wheelRemainder %= 32;
  }
}, { passive: false });
window.addEventListener("blur", cancelPointers);
document.addEventListener("visibilitychange", () => { if (document.hidden) cancelPointers(); });

// 将待用修饰键与下一次按键一并发送。
function sendKeyboardKeys(keys, includeModifiers = true) {
  // 1. 合并组合键并清空一次性修饰键。
  const combined = includeModifiers ? [...pendingModifiers, ...keys] : keys;
  clearModifiers();
  // 2. 发送并报告未受理的操作。
  if (canInput() && !viewer.sendKeys(combined)) reportOperation("Couldn’t send keys to the remote desktop.");
}
function clearModifiers() {
  pendingModifiers.clear();
  for (const button of modifiers) button.setAttribute("aria-pressed", "false");
}
function sendKeyboardText(text) {
  for (const character of text) {
    const key = character === "\n" ? "Enter" : character === "\t" ? "Tab" : character;
    if (key === "\r") continue;
    sendKeyboardKeys([key]);
  }
}
for (const button of chords) {
  button.addEventListener("click", () => {
    closePanel();
    if (keyboard.hidden) screen.focus({ preventScroll: true });
    sendKeyboardKeys(button.dataset.chord.split(" "), false);
  });
}
$("soft-keys").addEventListener("pointerdown", event => {
  if (event.target.closest("button")) event.preventDefault();
});
for (const button of modifiers) {
  button.addEventListener("click", () => {
    const key = button.dataset.modifier;
    if (pendingModifiers.has(key)) pendingModifiers.delete(key);
    else pendingModifiers.add(key);
    button.setAttribute("aria-pressed", String(pendingModifiers.has(key)));
  });
}
for (const button of $("soft-keys").querySelectorAll("[data-key]")) {
  button.addEventListener("click", () => sendKeyboardKeys([button.dataset.key]));
}

const keyboardSentinel = "\u200B";
function resetKeyboard() {
  keyboard.value = keyboardSentinel;
  keyboard.setSelectionRange(1, 1);
}
function closeKeyboard(restoreFocus = false) {
  if (keyboard.hidden) return;
  keyboard.hidden = $("soft-keys").hidden = true;
  keyboard.blur();
  $("keyboard").setAttribute("aria-pressed", "false");
  virtualKeyboardInset = 0;
  bodyKeyboardSize();
  composing = false;
  compositionCommit = "";
  clearModifiers();
  if (restoreFocus) screen.focus({ preventScroll: true });
}
$("keyboard").addEventListener("pointerdown", event => {
  if (!keyboard.hidden) event.preventDefault();
});
$("keyboard").addEventListener("click", () => {
  if (!keyboard.hidden) {
    closeKeyboard(true);
    return;
  }
  if (!canInput()) return;
  closePanel();
  keyboard.hidden = $("soft-keys").hidden = false;
  $("keyboard").setAttribute("aria-pressed", "true");
  resetKeyboard();
  keyboard.focus({ preventScroll: true });
});
keyboard.addEventListener("blur", () => closeKeyboard());
keyboard.addEventListener("compositionstart", () => { composing = true; });
keyboard.addEventListener("compositionend", event => {
  composing = false;
  compositionCommit = event.data;
  setTimeout(() => { compositionCommit = ""; }, 0);
  sendKeyboardText(event.data);
  resetKeyboard();
});
keyboard.addEventListener("keydown", event => {
  if (composing || event.isComposing || event.keyCode === 229) return;
  const key = event.key;
  if (key === "Escape" && popover.matches(":popover-open")) {
    closePanel(true);
    event.preventDefault();
    return;
  }
  if (["Backspace", "Delete", "Enter", "Tab", "Escape", "ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End", "PageUp", "PageDown"].includes(key) || /^F\d{1,2}$/.test(key)) {
    event.preventDefault();
    sendKeyboardKeys([key]);
  } else if ((event.ctrlKey || event.altKey || event.metaKey) && [...key].length === 1 && !((event.ctrlKey || event.metaKey) && key.toLowerCase() === "v")) {
    event.preventDefault();
    const keys = [];
    if (event.ctrlKey) keys.push("Control");
    if (event.altKey) keys.push("Alt");
    if (event.metaKey) keys.push("Meta");
    if (event.shiftKey) keys.push("Shift");
    sendKeyboardKeys([...keys, key]);
  }
});
keyboard.addEventListener("input", event => {
  if (composing || event.isComposing) return;
  if (event.inputType?.startsWith("delete")) sendKeyboardKeys([event.inputType.includes("Forward") ? "Delete" : "Backspace"]);
  else if (event.inputType === "insertLineBreak" || event.inputType === "insertParagraph") sendKeyboardKeys(["Enter"]);
  else if (event.data !== compositionCommit || !compositionCommit) {
    sendKeyboardText(event.data ?? keyboard.value.replace(keyboardSentinel, ""));
  }
  compositionCommit = "";
  resetKeyboard();
});
keyboard.addEventListener("paste", event => {
  event.preventDefault();
  sendKeyboardText(event.clipboardData.getData("text/plain"));
});

// 键盘覆盖画面时用可见视口高度安置快捷键条。
function bodyKeyboardSize() {
  // 1. 比较布局视口和键盘后的可视视口。
  const viewport = window.visualViewport;
  if (!viewport) return;
  const inset = Math.max(0, innerHeight - viewport.height - viewport.offsetTop);
  if (keyboard.hidden || inset < 80) document.body.style.height = "";
  else document.body.style.height = `${viewport.height}px`;
  // 2. 键盘由系统收起时清除条上的修饰键。
  const previousInset = virtualKeyboardInset;
  virtualKeyboardInset = inset;
  if (previousInset > 80 && inset < 40 && !keyboard.hidden) closeKeyboard();
}
window.visualViewport?.addEventListener("resize", () => {
  bodyKeyboardSize();
  positionPanel();
});

renderClients();
renderTouchMode();
updateInterface();
void discoverDesktop();
