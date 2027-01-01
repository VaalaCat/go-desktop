import { bindDesktopInput } from "./input.js";
import { DesktopError, DesktopViewer, desktopError } from "./desktop-viewer.js";

const template = document.createElement("template");
template.innerHTML = `
  <link rel="stylesheet" href="${new URL("./viewer.css", import.meta.url)}">
  <svg class="symbols" xmlns="http://www.w3.org/2000/svg" aria-hidden="true">
    <symbol id="i-info" viewBox="0 0 24 24"><circle cx="12" cy="12" r="9"/><path d="M12 11v5m0-9v.01"/></symbol>
    <symbol id="i-display" viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="13" rx="2"/><path d="M8 21h8m-4-4v4"/></symbol>
    <symbol id="i-eye" viewBox="0 0 24 24"><path d="M2 12s3.5-6 10-6 10 6 10 6-3.5 6-10 6-10-6-10-6Z"/><circle cx="12" cy="12" r="2.5"/></symbol>
    <symbol id="i-pointer" viewBox="0 0 24 24"><path d="m5 3 14 10-6 .8-2.5 5.7L5 3Z"/></symbol>
    <symbol id="i-trackpad" viewBox="0 0 24 24"><rect x="3" y="5" width="18" height="14" rx="3"/><path d="M3 15h18m-9 0v4"/></symbol>
    <symbol id="i-touch" viewBox="0 0 24 24"><path d="M9 13V5a2 2 0 0 1 4 0v5l5 1a2 2 0 0 1 1.6 2.4l-.9 5a3 3 0 0 1-3 2.6h-3.8a3 3 0 0 1-2.4-1.2L5 14a2 2 0 0 1 3-2l1 1Z"/></symbol>
    <symbol id="i-keyboard" viewBox="0 0 24 24"><rect x="2" y="5" width="20" height="14" rx="2"/><path d="M6 9h1m4 0h1m4 0h2M6 13h1m3 0h7m-8 3h6"/></symbol>
    <symbol id="i-view" viewBox="0 0 24 24"><path d="M8 4H4v4m12-4h4v4M4 16v4h4m12-4v4h-4"/><rect x="8" y="8" width="8" height="8" rx="1"/></symbol>
    <symbol id="i-keys" viewBox="0 0 24 24"><path d="M9 7a2 2 0 1 0-2 2h10a2 2 0 1 0-2-2v10a2 2 0 1 0 2-2H7a2 2 0 1 0 2 2Z"/></symbol>
    <symbol id="i-clipboard" viewBox="0 0 24 24"><rect x="8" y="3" width="8" height="4" rx="1"/><path d="M8 5H6a2 2 0 0 0-2 2v12a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7a2 2 0 0 0-2-2h-2m-8 7h8m-8 4h6"/></symbol>
    <symbol id="i-clients" viewBox="0 0 24 24"><rect x="3" y="4" width="13" height="10" rx="2"/><rect x="14" y="11" width="7" height="10" rx="1.5"/><path d="M6 18h6m-3-4v4"/></symbol>
    <symbol id="i-fullscreen" viewBox="0 0 24 24"><path d="M9 4H4v5m11-5h5v5M4 15v5h5m11-5v5h-5"/></symbol>
    <symbol id="i-exit" viewBox="0 0 24 24"><path d="M4 9h5V4m11 5h-5V4M4 15h5v5m11-5h-5v5"/></symbol>
    <symbol id="i-more" viewBox="0 0 24 24"><path d="M5 12h.01m7 0h.01m7 0h.01" stroke-width="3.5"/></symbol>
    <symbol id="i-chevron" viewBox="0 0 24 24"><path d="m7 10 5 5 5-5"/></symbol>
    <symbol id="i-plus" viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></symbol>
    <symbol id="i-minus" viewBox="0 0 24 24"><path d="M5 12h14"/></symbol>
    <symbol id="i-lock" viewBox="0 0 24 24"><rect x="5" y="10" width="14" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3m-4 5v2"/></symbol>
    <symbol id="i-back" viewBox="0 0 24 24"><path d="m14 6-6 6 6 6"/></symbol>
    <symbol id="i-close" viewBox="0 0 24 24"><path d="m6 6 12 12M18 6 6 18"/></symbol>
  </svg>
  <div id="root" part="root" class="viewer-root">
  <header class="topbar" part="toolbar">
    <div class="identity">
      <slot name="toolbar-start"></slot>
      <div class="brand" aria-label="go-desktop"><svg aria-hidden="true"><use href="#i-display"/></svg><span>go-desktop</span></div>
      <span id="status" class="status" data-phase="loading" role="status">Loading</span>
    </div>
    <div class="controls" role="group" aria-label="Remote desktop controls">
      <button id="input-mode" class="tool mode-tool" type="button" aria-label="Read only" aria-pressed="true" title="Toggle keyboard and pointer control" disabled><svg aria-hidden="true"><use data-icon href="#i-eye"/></svg><span>Read only</span></button>
      <button id="touch-mode" class="tool mode-tool" type="button" aria-label="Trackpad" aria-pressed="false" title="Switch Trackpad / Direct touch"><svg aria-hidden="true"><use data-icon href="#i-trackpad"/></svg><span>Trackpad</span></button>
      <button id="keyboard" class="tool" type="button" aria-label="Keyboard" aria-pressed="false" aria-controls="soft-keys" title="Keyboard" disabled><svg aria-hidden="true"><use href="#i-keyboard"/></svg><span class="wide-label">Keyboard</span></button>
      <div class="control-divider desktop-only" aria-hidden="true"></div>
      <button class="tool desktop-only" type="button" data-control="stats" data-action="stats" aria-label="Stream info" aria-pressed="false" title="Stream info"><svg aria-hidden="true"><use href="#i-info"/></svg></button>
      <button class="tool desktop-only" type="button" data-panel="displays" aria-expanded="false" aria-controls="popover" hidden><svg aria-hidden="true"><use href="#i-display"/></svg>Displays<svg class="chevron" aria-hidden="true"><use href="#i-chevron"/></svg></button>
      <button class="tool desktop-only" type="button" data-panel="view" aria-expanded="false" aria-controls="popover"><svg aria-hidden="true"><use href="#i-view"/></svg>View<svg class="chevron" aria-hidden="true"><use href="#i-chevron"/></svg></button>
      <button class="tool desktop-only" type="button" data-panel="keys" aria-expanded="false" aria-controls="popover"><svg aria-hidden="true"><use href="#i-keys"/></svg>Keys<svg class="chevron" aria-hidden="true"><use href="#i-chevron"/></svg></button>
      <button class="tool desktop-only" type="button" data-panel="clipboard" aria-expanded="false" aria-controls="popover"><svg aria-hidden="true"><use href="#i-clipboard"/></svg>Clipboard</button>
      <button class="tool desktop-only" type="button" data-panel="clients" aria-expanded="false" aria-controls="popover"><svg aria-hidden="true"><use href="#i-clients"/></svg>Clients<svg class="chevron" aria-hidden="true"><use href="#i-chevron"/></svg></button>
      <button class="tool desktop-only" type="button" data-action="fullscreen" aria-label="Fullscreen" title="Fullscreen"><svg aria-hidden="true"><use data-icon href="#i-fullscreen"/></svg></button>
      <button class="tool mobile-only" type="button" data-panel="more" data-more aria-label="More" aria-expanded="false" aria-controls="popover" title="More"><svg aria-hidden="true"><use href="#i-more"/></svg></button>
      <slot name="toolbar-end"></slot>
    </div>
  </header>
  <main id="stage" class="stage" part="canvas-stage" aria-label="Remote display">
    <div id="canvas-stack" class="canvas-stack" hidden>
      <canvas id="screen" part="canvas" width="1" height="1" aria-label="Remote desktop framebuffer" tabindex="0"></canvas>
      <canvas id="preview" width="1" height="1" aria-hidden="true"></canvas>
      <canvas id="cursor" width="1" height="1" aria-hidden="true"></canvas>
    </div>
    <svg id="local-cursor" class="local-cursor" viewBox="0 0 22 24" aria-hidden="true" hidden><path d="M2 2v17l4.5-4 3.7 7 3-1.4-3.5-7h6.6Z"/></svg>
    <slot name="overlay"></slot>
    <slot name="auth">
    <form id="connect-card" class="connection-card" part="auth-card" autocomplete="off" aria-labelledby="card-title">
      <div class="card-icon"><svg aria-hidden="true"><use data-icon href="#i-display"/></svg></div>
      <h1 id="card-title">Opening remote desktop</h1>
      <p id="card-description">Checking connection settings…</p>
      <dl id="rdp-details" class="client-rows" hidden></dl>
      <p id="rdp-feedback" class="hint" role="status" hidden></p>
      <div id="login-field" class="field login-field" hidden>
        <label for="login-password">Password</label>
        <input id="login-password" type="password" maxlength="8" disabled autocomplete="off" aria-describedby="card-error">
      </div>
      <p id="card-error" class="error" role="alert" hidden></p>
      <div id="card-actions" class="card-actions" hidden>
        <button id="connect" class="primary" type="submit">Connect</button>
        <button id="card-settings" class="secondary" type="button" data-panel="clients" aria-expanded="false" aria-controls="popover">Connection settings</button>
      </div>
    </form>
    </slot>
    <aside id="stats" class="stats" part="stats-hud" aria-label="Stream info" hidden>
      <h2><i aria-hidden="true"></i>Stream info</h2>
      <dl>
        <dt>Protocol</dt><dd id="stats-protocol">RFB / WebSocket</dd>
        <dt>Mode</dt><dd id="stats-mode">—</dd>
        <dt>Resolution</dt><dd id="stats-size">—</dd>
        <dt>FPS</dt><dd id="stats-fps">—</dd>
        <dt>Frames</dt><dd id="stats-frames">—</dd>
        <dt>Encoding</dt><dd id="stats-encoding">—</dd>
        <dt>Quality</dt><dd id="stats-quality">—</dd>
        <dt>Download</dt><dd id="stats-download">—</dd>
        <dt>Upload</dt><dd id="stats-upload">—</dd>
        <dt>Received</dt><dd id="stats-received">—</dd>
        <dt>Zoom</dt><dd id="stats-zoom">—</dd>
        <dt>Input</dt><dd id="stats-input">Read only</dd>
        <dt>Touch mode</dt><dd id="stats-touch">—</dd>
      </dl>
    </aside>
    <p id="operation-error" class="operation-error error" role="status" hidden></p>
  </main>
  <div id="soft-keys" class="soft-keys" part="keyboard-bar" role="group" aria-label="Remote keyboard shortcuts" hidden>
    <button type="button" data-modifier="Control" aria-pressed="false">Ctrl</button>
    <button type="button" data-modifier="Alt" aria-pressed="false">Alt</button>
    <button type="button" data-modifier="Shift" aria-pressed="false">Shift</button>
    <button type="button" data-key="Escape">Esc</button>
    <button type="button" data-key="Tab">Tab</button>
    <button type="button" data-key="ArrowLeft" aria-label="Left arrow">←</button>
    <button type="button" data-key="ArrowUp" aria-label="Up arrow">↑</button>
    <button type="button" data-key="ArrowDown" aria-label="Down arrow">↓</button>
    <button type="button" data-key="ArrowRight" aria-label="Right arrow">→</button>
  </div>
  <textarea id="soft-input" class="soft-input" tabindex="-1" rows="1" aria-label="Type on the remote desktop" autocapitalize="off" autocomplete="off" spellcheck="false" enterkeyhint="enter" hidden></textarea>

  <div id="popover" class="popover" part="popover" popover="auto" aria-label="Desktop options">
    <div class="popover-heading">
      <button id="popover-back" class="tool" type="button" aria-label="Back to More" hidden><svg aria-hidden="true"><use href="#i-back"/></svg></button>
      <h2 id="popover-title">View</h2>
      <button id="popover-close" class="tool" type="button" aria-label="Close"><svg aria-hidden="true"><use href="#i-close"/></svg></button>
    </div>
    <section id="panel-more" class="popover-body menu" hidden>
      <button type="button" data-control="stats" data-action="stats" aria-pressed="false"><svg aria-hidden="true"><use href="#i-info"/></svg>Stream info</button>
      <button type="button" data-subpanel="displays" hidden><svg aria-hidden="true"><use href="#i-display"/></svg>Displays</button>
      <button type="button" data-subpanel="view"><svg aria-hidden="true"><use href="#i-view"/></svg>View</button>
      <button type="button" data-subpanel="keys"><svg aria-hidden="true"><use href="#i-keys"/></svg>Keys</button>
      <button type="button" data-subpanel="clipboard"><svg aria-hidden="true"><use href="#i-clipboard"/></svg>Clipboard</button>
      <button type="button" data-subpanel="clients"><svg aria-hidden="true"><use href="#i-clients"/></svg>Clients</button>
      <button type="button" data-action="fullscreen"><svg aria-hidden="true"><use data-icon href="#i-fullscreen"/></svg><span>Fullscreen</span></button>
    </section>
    <section id="panel-view" class="popover-body" hidden>
      <div class="menu-group">
        <div class="group-label"><span>Zoom</span><output id="zoom-value">—</output></div>
        <div class="zoom-controls">
          <button type="button" data-frame-action data-zoom="out" aria-label="Zoom out"><svg aria-hidden="true"><use href="#i-minus"/></svg></button>
          <button type="button" data-frame-action data-zoom="fit" aria-pressed="true">Fit</button>
          <button type="button" data-frame-action data-zoom="actual" aria-pressed="false">1:1</button>
          <button type="button" data-frame-action data-zoom="in" aria-label="Zoom in"><svg aria-hidden="true"><use href="#i-plus"/></svg></button>
        </div>
        <p class="hint" id="pan-hint">Alt-drag or Alt-scroll to pan when zoomed.</p>
      </div>
      <div class="menu-group field">
        <label for="quality">Picture quality</label>
        <select id="quality" aria-describedby="quality-hint">
          <option value="auto">Auto</option><option value="exact">Exact (Lossless)</option><option value="balanced">Balanced</option><option value="fast">Fast</option>
        </select>
        <p class="hint" id="quality-hint">Changes reconnect. JPEG requires server support.</p>
      </div>
      <div id="native-quality-field" class="menu-group field" hidden>
        <label for="native-quality">Picture quality</label>
        <select id="native-quality"><option value="balanced">Balanced · 120 ms</option><option value="smooth">Smooth · 60 ms</option><option value="sharp">Sharp · 0 ms</option></select>
      </div>
      <div id="transfer-field" class="menu-group field" hidden>
        <label for="transfer-size">Transfer size</label>
        <select id="transfer-size"><option value="auto">Auto</option><option value="original">Original</option><option value="75%">75%</option><option value="50%">50%</option></select>
      </div>
      <div id="codecs-field" class="menu-group field" hidden>
        <label for="video-codecs">Video encoding</label>
        <select id="video-codecs"><option value="auto">Auto</option><option value="h264">H.264</option><option value="h265">H.265</option><option value="av1">AV1</option><option value="vp8">VP8</option><option value="vp9">VP9</option><option value="none">Off</option></select>
      </div>
      <div class="menu-group">
        <label class="switch-row">Follow cursor<input id="follow" type="checkbox" checked></label>
      </div>
      <div class="menu-group menu">
        <button id="save" type="button" data-frame-action>Save screenshot</button>
        <button id="reconnect" type="button">Reconnect</button>
        <button id="disconnect" class="danger" type="button" disabled>Disconnect</button>
      </div>
    </section>
    <section id="panel-displays" class="popover-body" hidden>
      <div class="field"><label for="display-list">Display</label><select id="display-list"></select></div>
      <div class="field"><label for="display-resolution">Resolution</label><select id="display-resolution"></select></div>
    </section>
    <section id="panel-keys" class="popover-body menu" hidden>
    </section>
    <section id="panel-clipboard" class="popover-body" hidden>
      <div class="field">
        <label for="clip-text">Text to send</label>
        <textarea id="clip-text" rows="4" placeholder="Paste or type here" spellcheck="false"></textarea>
      </div>
      <div class="button-row"><button id="paste-local" class="secondary" type="button">Paste from device</button><button id="send-clip" class="primary" type="button" disabled>Send text</button></div>
      <div class="menu-group field">
        <label for="clip-remote">From remote desktop</label>
        <textarea id="clip-remote" rows="2" readonly placeholder="No text received" spellcheck="false"></textarea>
        <div class="button-row"><button id="copy-remote" class="secondary" type="button" disabled>Copy remote text</button></div>
      </div>
      <p id="clip-feedback" class="hint" role="status" hidden></p>
    </section>
    <section id="panel-clients" class="popover-body" hidden>
      <dl id="client-rows" class="client-rows"></dl>
      <p id="client-feedback" class="hint" role="status" hidden></p>
      <details id="connection-settings" class="settings">
        <summary>Connection settings</summary>
        <form id="settings-form" autocomplete="off">
          <div class="field"><label for="endpoint">Endpoint</label><input id="endpoint" value="/vnc" required spellcheck="false" autocapitalize="none"></div>
          <div class="field"><label for="password">Password</label><input id="password" type="password" maxlength="8" autocomplete="off" placeholder="Optional"></div>
          <div class="field"><label for="encoding">Encoding</label><select id="encoding"><option value="auto">Auto</option><option value="exact">Exact (Lossless)</option><option value="balanced">Balanced</option><option value="fast">Fast</option></select></div>
          <p class="hint">Use a WebSocket URL or a path on this server.</p>
          <button id="settings-connect" class="primary" type="submit">Connect</button>
          <p id="settings-error" class="error" role="alert" hidden></p>
        </form>
      </details>
    </section>
  </div>
  </div>
`;

const allControls = ["input", "displays", "view", "keys", "clipboard", "stats", "clients", "fullscreen", "keyboard", "touch"];
const defaultShortcuts = [
  { label: "Ctrl+Alt+Del", keys: ["Control", "Alt", "Delete"] },
  { label: "Alt+Tab", keys: ["Alt", "Tab"] },
  { label: "Alt+F4", keys: ["Alt", "F4"] },
  { label: "Super", keys: ["Meta"] },
  { label: "Ctrl+Esc", keys: ["Control", "Escape"] },
];
const latencyProfiles = { balanced: 120, smooth: 60, sharp: 0 };
const hasCapability = (bits, bit) => Math.floor(bits / 2 ** bit) % 2 === 1;

// 捕获静态英文词条和属性；替换时始终从英文原文取值。
function bindStaticLabels(root) {
  // 1. 收集 HTML 中需要本地化的文字，不修改图标和布局。
  const bindings = [];
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node; (node = walker.nextNode());) {
    const text = node.data.trim();
    if (text) {
      const original = node.data;
      bindings.push(label => { node.data = original.replace(text, () => label(text)); });
    }
  }
  // 2. 将可访问名称、提示和占位符一并本地化。
  for (const element of root.querySelectorAll("[aria-label], [title], [placeholder]")) {
    for (const attr of ["aria-label", "title", "placeholder"]) {
      if (element.hasAttribute(attr)) {
        const text = element.getAttribute(attr);
        bindings.push(label => element.setAttribute(attr, label(text)));
      }
    }
  }
  return label => bindings.forEach(update => update(label));
}

function mountViewer(host, root, signal, translateStatic = bindStaticLabels(root)) {
  const $ = id => root.getElementById(id);
  let screen = $("screen");
  const stage = $("stage"), stack = $("canvas-stack"), cursor = $("local-cursor");
  const viewer = new DesktopViewer({ canvas: screen, cursorCanvas: $("cursor"), previewCanvas: $("preview"), bindPointer: false });
  const coarsePointer = matchMedia("(pointer: coarse)");
  const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)");
  const qualityProfiles = { auto: 90, exact: 0, balanced: 70, fast: 50 };
  const phaseLabels = { idle: "Disconnected", loading: "Loading", connecting: "Connecting", ready: "Connected", disconnected: "Disconnected", error: "Failed" };
  const panelTitles = { more: "More", displays: "Displays", view: "View", keys: "Keys", clipboard: "Clipboard", clients: "Clients" };
  const frameActions = [...root.querySelectorAll("[data-frame-action]")];
  let chords = [];
  const zoomButtons = [...root.querySelectorAll("[data-zoom]")];
  const fullscreenButtons = [...root.querySelectorAll('[data-action="fullscreen"]')];
  const modifiers = [...root.querySelectorAll("[data-modifier]")];
  const popover = $("popover"), keyboard = $("soft-input");
  const clamp = (value, min, max) => Math.max(min, Math.min(max, value));
  const touchName = () => label(touchMode === "trackpad" ? "Trackpad" : "Direct");
  const isConnected = () => viewer.state.phase === "ready";
  const canInput = () => viewer.state.inputEnabled;
  const isConnecting = () => authenticating || ["loading", "connecting"].includes(viewer.state.phase);
  const isLocked = () => info?.view_only === true || host.hasAttribute("view-only") || (isConnected() && !viewer.inputAvailable);
  const canManageDisplays = () => isConnected() && canInput() && !isLocked() && hasCapability(viewer.capabilities, 7);
  const isRDPOnly = () => !connection.url && (info?.protocol === "rdp" || info?.ws_path === "");

  let cookieSignIn = false;
  let info = host.clientInfo, discovering = host.hasAttribute("data-discovering"), passwordPrompt = false, connectionError = "";
  let connection = { url: host.getAttribute("url") ?? (host.getAttribute("protocol") === "native" ? "/session" : "/vnc"), password: "", quality: "auto" };
  let displays = [], supportedCodecs = [], displayRequest = 0;
  let transferChoice = "auto", lastOutput, outputTimer, authenticating = false;
  const native = () => (connection.protocol ?? host.getAttribute("protocol") ?? info?.protocol) === "native";
  const allowsPreview = () => host.hasAttribute("preview") || !!host.getAttribute("preview-url") || !!info?.preview_path;
  const enabledControls = new Set();
  const dispatch = (name, detail) => host.dispatchEvent(new CustomEvent(`gd-${name}`, { detail, bubbles: true, composed: true }));
  let connectionAttempt = 0, wantsControl = true, paused = false;
  const label = text => host.labels?.[text] ?? text;
  let touchMode = coarsePointer.matches ? "trackpad" : "direct";
  let panel, panelTrigger, panelFromMore = false;
  let width = 0, height = 0, viewWidth = 0, viewHeight = 0;
  let scale = 1, viewX = 0, viewY = 0, zoomMode = "fit";
  let pointer = null, pointerSentAt = 0, lastInputType = "", following = 0;
  let virtualKeyboardInset = 0;
  let operationTimer;

  function setMessage(element, message) {
    element.textContent = label(message);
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
    const n = native(), capabilities = viewer.capabilities;
    updateDisplayPermissions();
    $("native-quality-field").hidden = !n || !hasCapability(capabilities, 40);
    $("transfer-field").hidden = !n || !hasCapability(capabilities, 39);
    $("codecs-field").hidden = !n || !supportedCodecs.length;
    $("quality").closest(".field").hidden = n;
    $("encoding").closest(".field").hidden = n;
    for (const button of root.querySelectorAll('[data-panel="displays"], [data-subpanel="displays"]')) {
      button.hidden = !enabledControls.has("displays") || !displays.length;
    }
    $("status").dataset.phase = discovering ? "loading" : phase;
    const statusText = label(paused ? "Paused" : discovering ? "Loading" : isRDPOnly() ? "RDP only" : authenticating ? "Signing in" : phaseLabels[phase]);
    if ($("status").textContent !== statusText) $("status").textContent = statusText;
    stage.dataset.input = inputEnabled;
    const inputLabel = label(inputEnabled ? "Control" : "Read only");
    const inputButton = $("input-mode");
    inputButton.disabled = !ready || locked;
    inputButton.setAttribute("aria-pressed", String(!inputEnabled));
    inputButton.setAttribute("aria-label", inputLabel);
    inputButton.title = label(locked ? "This server allows viewing only" : "Toggle keyboard and pointer control");
    inputButton.querySelector("span").textContent = inputLabel;
    inputButton.querySelector("use").setAttribute("href", inputEnabled ? "#i-pointer" : "#i-eye");
    $("keyboard").disabled = !inputEnabled;
    if (!inputEnabled && !keyboard.hidden) closeKeyboard();
    for (const button of chords) button.disabled = !inputEnabled;
    $("send-clip").disabled = !ready || !inputEnabled;
    $("copy-remote").disabled = !$("clip-remote").value;
    $("reconnect").disabled = (!connection.url && !host.transport) || discovering || connecting;
    $("disconnect").disabled = !ready && !connecting;
    $("settings-connect").disabled = discovering || connecting;
    $("settings-connect").textContent = label(connecting ? "Connecting…" : ready ? "Reconnect" : "Connect");
    $("settings-form").querySelectorAll("input, select").forEach(field => { field.disabled = connecting || discovering; });
    $("quality").disabled = !connection.url || connecting || discovering;
    for (const button of frameActions) button.disabled = !width;
    $("stats-input").textContent = inputLabel;
    $("stats-touch").textContent = touchName();
    $("stats-mode").textContent = label(info?.mode === "native" ? "Native desktop" : info?.mode === "synthetic" ? "Synthetic desktop" : "Standalone");
    $("stats-protocol").textContent = label(n ? "Native Session" : "RFB");
    if (panel === "clients") updateClientStatus();
    renderConnectionCard(ready, connecting, phase);
    renderView();
  }

  function renderConnectionCard(ready, connecting, phase) {
    const card = $("connect-card");
    card.hidden = (!host.hasAttribute("controls") || host.getAttribute("controls") === "none") || (!!width && (ready || connecting || paused || host.keepLastFrameOnDisconnect === true || connection.keepLastFrameOnDisconnect === true) && !passwordPrompt);
    if (card.hidden) return;
    const rdpOnly = isRDPOnly();
    const login = passwordPrompt && !ready;
    const busy = discovering || connecting || ready;
    $("login-field").hidden = !login;
    $("login-password").disabled = busy || !login;
    $("login-password").required = login;
    $("login-password").maxLength = native() ? 1024 : 8;
    $("login-password").setAttribute("aria-invalid", String(login && !!connectionError));
    $("card-actions").hidden = busy && !login;
    $("connect").hidden = rdpOnly;
    $("connect").disabled = busy || rdpOnly;
    $("rdp-details").hidden = !rdpOnly;
    if (!rdpOnly) setMessage($("rdp-feedback"), "");
    $("connect").textContent = label(connecting ? "Connecting…" : "Connect");
    $("card-settings").hidden = login;
    card.querySelector(".card-icon use").setAttribute("href", login ? "#i-lock" : "#i-display");
    $("card-title").textContent = label(rdpOnly ? "RDP-only server" : login ? "Unlock remote desktop" : busy ? "Opening remote desktop" : phase === "error" ? "Couldn’t connect" : "Remote desktop");
    $("card-description").textContent = label(rdpOnly ? "Connect with an external RDP client." : login ? "Enter the desktop password to connect." : discovering ? "Checking connection settings…" : ready ? "Waiting for the first frame…" : connecting ? "Connecting to the remote display…" : "Connect to view and control the remote display.");
    setMessage($("card-error"), connectionError);
  }

  // 应用连接配置并进入 Native Session 或 RFB 会话。
  async function connectDesktop(options, fromSettings = false) {
    // 1. 清理上一个会话的交互和反馈。
    const attempt = ++connectionAttempt;
    paused = false;
    cancelPointers();
    const protocol = options.protocol ?? (native() ? "native" : "rfb");
    const n = protocol === "native";
    if (n && !(options.quality in latencyProfiles)) options = { ...options, quality: "balanced" };
    connection = options;
    if (n) $("native-quality").value = options.quality;
    else $("quality").value = $("encoding").value = options.quality;
    connectionError = "";
    setMessage($("settings-error"), "");
    setMessage($("clip-feedback"), "");
    $("clip-remote").value = "";
    reportOperation("");
    if (!fromSettings) closePanel();
    // 2. 连接并按服务端权限启用控制。
    try {
      let token = options.token;
      let auth, signedInWithCookie = false;
      const builtInSignIn = n && options.password && !token && !host.onAuth && info?.auth_path;
      if (n && !token && !host.onAuth && (builtInSignIn || cookieSignIn) && !options.transportFactory && !options.transport && !host.transport) {
        // Cookie 按主机而非端口发送；内置登录不能连接另一来源的 WebSocket。
        const endpoints = [options.url, options.pictureUrl, options.previewUrl ?? host.getAttribute("preview-url") ?? info?.preview_path];
        if (endpoints.some(value => value && new URL(value, location.href).origin.replace(/^ws/, "http") !== location.origin))
          throw new DesktopError("security-policy", "Built-in desktop sign-in requires same-origin WebSockets");
      }
      if (options.password && !token && host.onAuth) {
        authenticating = true;
        updateInterface();
        try { auth = await host.onAuth(options.password); }
        catch (error) { passwordPrompt = true; throw desktopError(error, "auth-request-failed"); }
        token = auth?.token;
      } else if (builtInSignIn) {
        authenticating = true;
        updateInterface();
        const authURL = new URL(info.auth_path, location.href);
        if (authURL.origin !== location.origin) throw new DesktopError("security-policy", "Built-in desktop sign-in requires a same-origin endpoint");
        const response = await fetch(authURL, {
          method: "POST", mode: "same-origin", credentials: "same-origin", redirect: "error", headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ password: options.password }),
        });
        if (!response.ok) throw desktopError(await response.json().catch(() => null), "auth-request-failed", `Desktop sign-in failed (HTTP ${response.status})`);
        // 内置登录只用服务端设置的 HttpOnly Cookie，不读取响应中的令牌。
        signedInWithCookie = cookieSignIn = true;
      }
      if (attempt !== connectionAttempt) return;
      authenticating = false;
      const transport = options.transportFactory ? undefined : options.transport ?? host.transport;
      let url = auth?.url ?? options.url, previewUrl = auth?.previewUrl ?? options.previewUrl ?? host.getAttribute("preview-url") ?? info?.preview_path;
      const reconnectURL = url, reconnectPreviewURL = previewUrl;
      if (n && !transport && !options.transportFactory && (allowsPreview() || previewUrl)) {
        const main = new URL(url, location.href);
        const sid = main.searchParams.get("sid") || crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint32Array(4)), value => value.toString(16)).join("");
        main.searchParams.set("sid", sid);
        main.searchParams.set("preview", "1");
        const preview = new URL(previewUrl || "/session/preview", location.href);
        preview.searchParams.set("sid", sid);
        url = main.href;
        previewUrl = preview.href;
      }
      lastOutput = undefined;
      await viewer.start({
        ...options, protocol, transport, url, previewUrl: n ? previewUrl || undefined : undefined, token,
        wasmURL: options.wasmURL ?? host.getAttribute("wasm-url") ?? undefined,
        runtimeURL: options.runtimeURL ?? host.getAttribute("runtime-url") ?? undefined,
        password: n ? "" : options.password, allowTrustedNone: n || !options.password,
        allowSameOriginPlaintext: options.allowSameOriginPlaintext ?? host.hasAttribute("allow-plaintext"), allowCrossOrigin: options.allowCrossOrigin ?? true,
        clipboard: options.clipboard ?? host.hasAttribute("clipboard"), jpegQuality: n ? 0 : qualityProfiles[options.quality],
        enableInput: options.enableInput ?? (!host.hasAttribute("view-only") && !info?.view_only),
        keepLastFrameOnDisconnect: options.keepLastFrameOnDisconnect ?? host.keepLastFrameOnDisconnect,
        offscreenRender: options.offscreenRender ?? host.offscreenRender,
        videoDecodeTimeoutMs: options.videoDecodeTimeoutMs ?? (host.hasAttribute("video-decode-timeout") ? Number(host.getAttribute("video-decode-timeout")) : undefined),
        codecs: options.codecs ?? host.getAttribute("codecs") ?? "auto",
      });
      if (attempt !== connectionAttempt || !isConnected()) return;
      passwordPrompt = false;
      if (token || auth || signedInWithCookie) connection = { ...connection, url: reconnectURL, previewUrl: reconnectPreviewURL, token, password: "" };
      if (wantsControl && !isLocked()) viewer.setInputEnabled(true);
      $("login-password").value = $("password").value = "";
      if (fromSettings && panel === "clients") closePanel();
      if (n) {
        if (hasCapability(viewer.capabilities, 6)) void listDisplays().catch(error => reportOperation(error.message));
        const latency = latencyProfiles[connection.quality];
        if (latency !== undefined && hasCapability(viewer.capabilities, 40)) void viewer.setLatencyTarget(latency).catch(error => reportOperation(error.message));
        scheduleOutputSize();
      }
    } catch (cause) {
      const error = desktopError(cause);
      if (attempt !== connectionAttempt || error.code === "aborted") return;
      authenticating = false;
      const authFailed = error.code === "auth-failed";
      if (authFailed) {
        passwordPrompt = true;
        connection = { ...options, password: "" };
        $("login-password").value = $("password").value = "";
      }
      connectionError = authFailed ? (options.password ? "Incorrect password. Try again." : "This desktop requires a password.") : error.message;
      if (fromSettings && panel === "clients") setMessage($("settings-error"), connectionError);
      updateInterface();
      if (passwordPrompt) dispatch("auth-required", { message: label(connectionError) });
      if (viewer.state.phase !== "error") dispatch("error", { code: error.code ?? "failed", message: connectionError });
      if (authFailed && !fromSettings && !$("connect-card").hidden) $("login-password").focus({ preventScroll: true });
      throw error;
    }
  }

  viewer.addEventListener("canvaschange", ({ detail }) => { screen = detail.canvas; });
  viewer.addEventListener("state", ({ detail }) => {
    if (detail.error && !connectionError) connectionError = detail.error.message;
    if (detail.phase !== "ready") { displays = []; ++displayRequest; }
    if (detail.phase === "error") dispatch("error", detail.error);
    updateInterface();
    dispatch("state", { ...detail, protocol: native() ? "native" : "rfb" });
  });
  viewer.addEventListener("operationerror", ({ detail }) => { reportOperation(detail.message); dispatch("error", detail); });
  viewer.addEventListener("videoerror", ({ detail }) => { $("video-codecs").value = "none"; dispatch("error", { ...detail, recovering: true }); });
  viewer.addEventListener("extension", ({ detail }) => dispatch("extension", detail));
  viewer.addEventListener("codecs", ({ detail }) => {
    supportedCodecs = detail.codecs;
    for (const option of $("video-codecs").options) option.disabled = !["auto", "none", ...supportedCodecs].includes(option.value);
    updateInterface();
  });
  viewer.addEventListener("clipboard", ({ detail }) => {
    $("clip-remote").value = detail.text;
    $("copy-remote").disabled = !detail.text;
    dispatch("clipboard", detail);
  });
  viewer.addEventListener("cursor", ({ detail }) => {
    if (!detail.visible || performance.now() - pointerSentAt < 160) return;
    pointer = { x: detail.x, y: detail.y };
    positionCursor();
    followPointer();
  });
  viewer.addEventListener("frame", ({ detail }) => {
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
      cancelAnimationFrame(following);
      following = 0;
      updateInterface();
    }
    if (!$("stats").hidden) updateStats();
    dispatch("stats", getStats());
  });

  function updateStats() {
    const stats = getStats();
    const formatRate = bits => bits >= 1000000 ? `${(bits / 1000000).toFixed(1)} Mb/s` : `${(bits / 1000).toFixed(1)} kb/s`;
    $("stats-encoding").textContent = stats.encoding;
    $("stats-quality").textContent = stats.quality ? label(stats.quality[0].toUpperCase() + stats.quality.slice(1)) : "—";
    $("stats-download").textContent = formatRate(stats.downloadBps);
    $("stats-upload").textContent = formatRate(stats.uploadBps);
    $("stats-received").textContent = `${(stats.receivedBytes / 1048576).toFixed(2)} MiB`;
    $("stats-size").textContent = width ? `${width} × ${height}` : "—";
    $("stats-fps").textContent = width ? stats.fps.toFixed(1) : "—";
    $("stats-frames").textContent = width ? stats.frames.toLocaleString("en") : "—";
  }

  function setClientInfo(result) {
    info = result;
    discovering = host.hasAttribute("data-discovering");
    if (info) {
      connection.protocol = info.protocol;
      connection.url = info.protocol === "native" ? info.session_path ?? "/session" : info.protocol === "rdp" ? "" : info.ws_path ?? connection.url;
      $("endpoint").value = connection.url;
      passwordPrompt = !!connection.url && info.password_required;
    }
    renderClients();
    updateInterface();
    if (!info && host.hasAttribute("url")) connection.url = host.getAttribute("url");
    if (passwordPrompt && !discovering) queueMicrotask(() => { if (passwordPrompt && !signal.aborted) dispatch("auth-required", {}); });
  }

  $("connect-card").addEventListener("submit", event => {
    event.preventDefault();
    if (!connection.url || discovering || isConnecting() || isConnected()) return;
    const password = passwordPrompt ? $("login-password").value : connection.password;
    void connectDesktop({ ...connection, password }).catch(() => {});
  });
  $("settings-form").addEventListener("submit", event => {
    event.preventDefault();
    const url = $("endpoint").value.trim();
    if (!url || discovering || isConnecting()) return;
    const password = $("password").value || (url === connection.url ? connection.password : "");
    void connectDesktop({ url, password, quality: native() ? connection.quality : $("encoding").value }, true).catch(() => {});
  });
  $("reconnect").addEventListener("click", () => {
    if (!connection.url && !host.transport) return;
    if (passwordPrompt && !connection.password) {
      closePanel();
      $("login-password").focus({ preventScroll: true });
    } else void connectDesktop(connection).catch(() => {});
  });
  function disconnect() {
    paused = false;
    stopConnection();
  }
  function stopConnection() {
    ++connectionAttempt;
    authenticating = false;
    cancelPointers();
    closePanel();
    connectionError = "";
    viewer.stop();
    updateInterface();
  }
  $("disconnect").addEventListener("click", disconnect);
  function pause() {
    if (paused || (!isConnected() && !isConnecting())) return;
    paused = true;
    stopConnection();
  }
  function resume() {
    if (!paused) return Promise.resolve();
    if ((connection.transport || host.transport) && !connection.transportFactory) {
      return Promise.reject(new DesktopError("unsupported", label("Resuming an injected transport requires transportFactory.")));
    }
    return connectDesktop({ ...connection, keepPicture: (connection.keepLastFrameOnDisconnect ?? host.keepLastFrameOnDisconnect) !== false });
  }
  $("quality").addEventListener("change", event => {
    connection.quality = $("encoding").value = event.target.value;
    if (isConnected()) void connectDesktop(connection).catch(() => {});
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
    $("pan-hint").textContent = label(coarsePointer.matches ? (trackpad ? "Pinch to zoom and pan. Slide two fingers to scroll remotely." : "Pinch to zoom or slide two fingers to pan.") : "Alt-drag or Alt-scroll to pan. Ctrl-scroll to zoom.");
    $("stats-touch").textContent = touchName();
    positionCursor();
  }
  $("touch-mode").addEventListener("click", () => {
    cancelPointers();
    touchMode = touchMode === "trackpad" ? "direct" : "trackpad";
    renderTouchMode();
  });
  coarsePointer.addEventListener("change", () => {
    if (!["direct", "trackpad"].includes(host.getAttribute("touch-mode"))) setTouchMode("auto");
  }, { signal });

  // 在单个原生弹层中切换工具面板。
  function showPanel(name, trigger, fromMore = false, focus = true) {
    // 1. 更新面板内容和工具栏展开状态。
    panelTrigger?.setAttribute("aria-expanded", "false");
    panel = name;
    panelTrigger = trigger;
    panelFromMore = fromMore;
    trigger.setAttribute("aria-expanded", "true");
    for (const key of Object.keys(panelTitles)) $("panel-" + key).hidden = key !== name;
    $("popover-title").textContent = label(panelTitles[name]);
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
  for (const trigger of root.querySelectorAll("[data-panel]")) {
    trigger.addEventListener("click", () => {
      if (popover.matches(":popover-open") && panelTrigger === trigger && !panelFromMore) {
        closePanel();
        return;
      }
      showPanel(trigger.dataset.panel, trigger);
      if (trigger === $("card-settings")) $("connection-settings").open = true;
    });
  }
  for (const button of root.querySelectorAll("[data-subpanel]")) {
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
  }, { signal });

  function updateClientStatus() {
    $("client-web-status").textContent = isRDPOnly() ? label("Not available") : $("status").textContent;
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
  function clientRow(field, value, feedback) {
    // 1. 填写字段和值；WebSocket 状态随会话更新。
    const row = document.createElement("div"), name = document.createElement("dt"), data = document.createElement("dd");
    row.className = "client-row";
    name.textContent = label(field);
    const details = document.createElement("div");
    details.append(name, data);
    row.append(details);
    const code = document.createElement("code");
    code.textContent = value || label("Not available");
    if (field === "WebSocket") {
      const status = document.createElement("span");
      status.id = "client-web-status";
      code.id = "client-web-endpoint";
      data.append(status);
    }
    data.append(code);
    // 2. 仅给有值的行提供复制操作。
    if (value) {
      const button = document.createElement("button");
      button.textContent = label("Copy");
      button.type = "button";
      button.className = "secondary";
      button.setAttribute("aria-label", label(`Copy ${field}`));
      button.addEventListener("click", () => void copyText(code.textContent, button, feedback));
      row.append(button);
    }
    return row;
  }

  // 复制用户指定的文本，并在原按钮报告结果。
  async function copyText(text, button, feedback) {
    // 1. 优先调用系统剪贴板，用选区复制兼容局域网 HTTP。
    const originalText = button.dataset.copyLabel ??= button.textContent;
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
    button.textContent = label("Copied");
    clearTimeout(Number(button.dataset.copyTimer));
    button.dataset.copyTimer = setTimeout(() => { button.textContent = originalText; }, 1600);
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
        if (document.fullscreenElement === host) await document.exitFullscreen();
        else await host.requestFullscreen();
      } catch { reportOperation("Fullscreen is not available in this browser."); }
    });
  }
  document.addEventListener("fullscreenchange", () => {
    const fullscreen = document.fullscreenElement === host;
    for (const button of fullscreenButtons) {
      const text = label(fullscreen ? "Exit fullscreen" : "Fullscreen");
      if (button.hasAttribute("aria-label")) button.setAttribute("aria-label", text);
      button.title = text;
      button.querySelector("use").setAttribute("href", fullscreen ? "#i-exit" : "#i-fullscreen");
      if (button.querySelector("span")) button.querySelector("span").textContent = text;
    }
  }, { signal });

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
    scheduleOutputSize();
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
    scheduleOutputSize();
    if (!input?.dragging) followPointer();
  }
  function changeZoom(next, anchor, translateX = 0, translateY = 0) {
    const rect = stage.getBoundingClientRect();
    const x = anchor ? anchor.x - rect.left - viewWidth / 2 : 0;
    const y = anchor ? anchor.y - rect.top - viewHeight / 2 : 0;
    viewX = x - (x - viewX) * next / scale + translateX;
    viewY = y - (y - viewY) * next / scale + translateY;
    scale = next;
    renderView();
    scheduleOutputSize();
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
  const resizeObserver = new ResizeObserver(resizeView);
  resizeObserver.observe(stage);
  signal.addEventListener("abort", () => resizeObserver.disconnect());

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
    if (following || !$("follow").checked || !pointer || !isConnected() || !isZoomed() || input?.panning) return;
    // 2. 按边距计算目标，限制在画面边界内。
    const tick = () => {
      following = 0;
      if (!pointer || !isConnected() || !$("follow").checked || input?.panning) return;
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
  function setStatsVisible(visible) {
    $("stats").hidden = !visible;
    viewer.setStatsEnabled(visible);
    for (const button of root.querySelectorAll('[data-action="stats"]')) button.setAttribute("aria-pressed", String(visible));
    if (visible) updateStats();
  }
  for (const button of root.querySelectorAll('[data-action="stats"]')) {
    button.addEventListener("click", () => { setStatsVisible($("stats").hidden); closePanel(); });
  }

  const input = bindDesktopInput({ viewer, surface: stage, keyboardTarget: () => screen, imeTarget: keyboard, signal,
    getViewport: () => ({ ...imageOrigin(), width, height, viewWidth, viewHeight, scale, minScale: minZoom(), maxScale: maxZoom() }),
    getPointer: () => pointer, touchMode: () => touchMode, canInput,
    changeZoom: (...args) => { zoomMode = "custom"; changeZoom(...args); }, panView,
    onPointer: (point, kind) => { pointer = point; lastInputType = kind; pointerSentAt = performance.now(); positionCursor(); followPointer(); },
    onPointerKind: kind => { lastInputType = kind; positionCursor(); },
    onModifiers: keys => { for (const button of modifiers) button.setAttribute("aria-pressed", String(keys.has(button.dataset.modifier))); },
    onEscape: () => { if (!popover.matches(":popover-open")) return false; closePanel(true); return true; },
    onInputError: reportOperation, scheduleOutputSize,
  });
  function cancelPointers() { input?.cancelPointers(); }
  function sendKeyboardKeys(keys, includeModifiers) { input.sendKeys(keys, includeModifiers); }
  function renderShortcuts() {
    chords = (host.shortcuts ?? defaultShortcuts).map(shortcut => {
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = label(shortcut.label);
      button.disabled = !canInput();
      button.addEventListener("click", () => {
        closePanel();
        if (keyboard.hidden) screen.focus({ preventScroll: true });
        sendKeyboardKeys(shortcut.keys, false);
      });
      return button;
    });
    $("panel-keys").replaceChildren(...chords);
  }
  $("soft-keys").addEventListener("pointerdown", event => {
    if (event.target.closest("button")) event.preventDefault();
  });
  for (const button of modifiers) {
    button.addEventListener("click", () => {
      const key = button.dataset.modifier;
      input.toggleModifier(key);
    });
  }
  for (const button of $("soft-keys").querySelectorAll("[data-key]")) {
    button.addEventListener("click", () => sendKeyboardKeys([button.dataset.key]));
  }

  function closeKeyboard(restoreFocus = false) {
    if (keyboard.hidden) return;
    keyboard.hidden = $("soft-keys").hidden = true;
    keyboard.blur();
    $("keyboard").setAttribute("aria-pressed", "false");
    virtualKeyboardInset = 0;
    bodyKeyboardSize();
    input.resetIME();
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
    input.resetIME();
    keyboard.focus({ preventScroll: true });
  });
  keyboard.addEventListener("blur", () => closeKeyboard());
  // 键盘覆盖画面时用可见视口高度安置快捷键条。
  function bodyKeyboardSize() {
    // 1. 比较布局视口和键盘后的可视视口。
    const viewport = window.visualViewport;
    if (!viewport) return;
    const inset = Math.max(0, innerHeight - viewport.height - viewport.offsetTop);
    if (keyboard.hidden || inset < 80) $("root").style.height = "";
    else $("root").style.height = `${viewport.height}px`;
    // 2. 键盘由系统收起时清除条上的修饰键。
    const previousInset = virtualKeyboardInset;
    virtualKeyboardInset = inset;
    if (previousInset > 80 && inset < 40 && !keyboard.hidden) closeKeyboard();
  }
  window.visualViewport?.addEventListener("resize", () => {
    bodyKeyboardSize();
    positionPanel();
  }, { signal });

  const getStats = () => ({ ...viewer.getStats(), zoom: scale, touchMode });

  function scheduleOutputSize() {
    clearTimeout(outputTimer);
    if (!isConnected() || !hasCapability(viewer.capabilities, 39) || !host.hasAttribute("dynamic-size") || !width || input?.interacting) return;
    const density = devicePixelRatio || 1;
    const multiple = Math.max(1, scale / fitZoom());
    const next = transferChoice === "auto" ? [100, Math.min(65535, Math.max(1, Math.round(viewWidth * density * multiple))), Math.min(65535, Math.max(1, Math.round(viewHeight * density * multiple)))]
      : [transferChoice === "original" ? 100 : parseInt(transferChoice, 10), 0, 0];
    if (lastOutput && !next.some((value, i) => value !== lastOutput[i] && (!i || !value || !lastOutput[i] || Math.abs(value - lastOutput[i]) >= 0.1 * lastOutput[i]))) return;
    outputTimer = setTimeout(() => {
      if (input?.interacting) return;
      lastOutput = next;
      void viewer.setOutputSize(...next).catch(error => reportOperation(error.message));
    }, 300);
  }

  function updateDisplayPermissions() {
    const allowed = canManageDisplays();
    $("display-list").disabled = !allowed || displays.length < 2;
    const resolution = $("display-resolution");
    resolution.disabled = !allowed || !resolution.options.length;
  }

  async function selectDisplay(id) {
    const request = ++displayRequest;
    const modes = await viewer.displayModes(id);
    if (request !== displayRequest) return modes;
    $("display-resolution").replaceChildren(...modes.map(mode => new Option(`${mode.PixelSize.X} × ${mode.PixelSize.Y}`, mode.ID, mode.Current, mode.Current)));
    updateDisplayPermissions();
    dispatch("displays", { displays, displayID: id, modes });
    return modes;
  }
  async function listDisplays() {
    displays = await viewer.listDisplays();
    $("display-list").replaceChildren(...displays.map(display => new Option(display.Name || display.ID, display.ID)));
    updateInterface();
    dispatch("displays", { displays });
    if (displays.length) void selectDisplay(displays[0].ID).catch(error => reportOperation(error.message));
    return displays;
  }
  $("display-list").addEventListener("change", () => {
    if ($("display-list").disabled) return;
    const id = $("display-list").value;
    void viewer.switchDisplay(id).then(() => selectDisplay(id)).catch(error => reportOperation(error.message));
  });
  $("display-resolution").addEventListener("change", () => {
    if ($("display-resolution").disabled) return;
    const id = $("display-list").value;
    void viewer.setDisplayMode(id, $("display-resolution").value).then(() => selectDisplay(id)).catch(error => reportOperation(error.message));
  });
  function setTouchMode(mode) {
    if (!["auto", "trackpad", "direct"].includes(mode)) throw new DesktopError("invalid-argument", "Unknown touch mode");
    cancelPointers();
    touchMode = mode === "auto" ? coarsePointer.matches ? "trackpad" : "direct" : mode;
    renderTouchMode();
  }
  function setZoom(value) {
    const next = value === "fit" ? "fit" : value === "1:1" ? "actual" : "custom";
    zoomMode = next;
    if (next !== "custom") {
      viewX = viewY = 0;
      if (next === "actual") scale = 1;
      resizeView();
    } else {
      const amount = typeof value === "string" && value.endsWith("%") ? Number(value.slice(0, -1)) / 100 : Number(value);
      if (!Number.isFinite(amount) || amount <= 0) throw new DesktopError("invalid-argument", "Invalid zoom");
      if (width) changeZoom(clamp(amount, minZoom(), maxZoom()));
      else scale = amount;
    }
  }
  async function setQuality(quality) {
    if (!(quality in (native() ? latencyProfiles : qualityProfiles))) throw new DesktopError("invalid-argument", "Unknown picture quality");
    connection.quality = quality;
    if (native()) {
      $("native-quality").value = quality;
      viewer.setQualityLabel(quality);
      if (isConnected() && hasCapability(viewer.capabilities, 40)) await viewer.setLatencyTarget(latencyProfiles[quality]);
    } else {
      $("quality").value = $("encoding").value = quality;
      if (isConnected()) await connectDesktop(connection);
    }
  }
  async function setCodecs(codecs) {
    if (!Array.isArray(codecs) && typeof codecs !== "string") throw new DesktopError("invalid-argument", "Invalid video codecs");
    connection.codecs = codecs;
    $("video-codecs").value = Array.isArray(codecs) || codecs.includes(",") ? "auto" : codecs;
    if (native() && isConnected()) await connectDesktop({ ...connection, keepPicture: true });
  }
  $("native-quality").addEventListener("change", event => { void setQuality(event.target.value).catch(error => reportOperation(error.message)); });
  $("transfer-size").addEventListener("change", event => {
    transferChoice = event.target.value;
    host.setAttribute("dynamic-size", "");
    scheduleOutputSize();
  });
  $("video-codecs").addEventListener("change", event => { void setCodecs(event.target.value).catch(error => reportOperation(error.message)); });

  function updateControls() {
    const value = host.getAttribute("controls"), hidden = (host.getAttribute("hide-controls") ?? "").split(",").map(name => name.trim());
    enabledControls.clear();
    for (const name of value === null || value === "none" ? [] : value.trim() ? value.split(",").map(name => name.trim()) : allControls) {
      if (!hidden.includes(name)) enabledControls.add(name);
    }
    const controls = { input: "#input-mode", keyboard: "#keyboard", touch: "#touch-mode", fullscreen: '[data-action="fullscreen"]' };
    for (const name of allControls) {
      for (const button of root.querySelectorAll(controls[name] ?? `[data-panel="${name}"], [data-subpanel="${name}"], [data-control="${name}"]`)) {
        if (button.id !== "card-settings") button.hidden = !enabledControls.has(name);
      }
    }
    $("root").querySelector(".topbar").hidden = !enabledControls.size;
    root.querySelector("[data-more]").hidden = ![...enabledControls].some(name => !["input", "keyboard", "touch"].includes(name));
    updateInterface();
  }
  function applyAttributes(attribute) {
    if (!attribute || attribute === "touch-mode") setTouchMode(host.getAttribute("touch-mode") || "auto");
    if (!attribute || attribute === "zoom") setZoom(host.getAttribute("zoom") || "fit");
    if (!attribute || attribute === "follow-cursor") $("follow").checked = host.getAttribute("follow-cursor") !== "false";
    if (!attribute || attribute === "stats") setStatsVisible(host.hasAttribute("stats"));
    if (!attribute || attribute === "quality") {
      const quality = host.getAttribute("quality");
      if (quality && quality in (native() ? latencyProfiles : qualityProfiles)) void setQuality(quality).catch(error => reportOperation(error.message));
    }
    if (attribute === "codecs" && native()) void setCodecs(host.getAttribute("codecs") || "auto").catch(error => reportOperation(error.message));
    if (attribute === "view-only" && isConnected() && viewer.inputAvailable) viewer.setInputEnabled(!isLocked() && wantsControl);
    if (attribute === "dynamic-size") scheduleOutputSize();
    if (attribute === "data-discovering") discovering = host.hasAttribute("data-discovering");
    updateControls();
  }
  function applyLabels() {
    translateStatic(label);
    if (panel) $("popover-title").textContent = label(panelTitles[panel]);
    renderClients();
    renderShortcuts();
    renderTouchMode();
    updateInterface();
  }
  translateStatic(label);
  setClientInfo(host.clientInfo);
  renderShortcuts();
  renderTouchMode();
  applyAttributes();
  signal.addEventListener("abort", () => { ++connectionAttempt; viewer.destroy(); clearTimeout(operationTimer); clearTimeout(outputTimer); cancelAnimationFrame(following); });
  return {
    setClientInfo, applyAttributes, applyLabels, renderShortcuts, pause, resume, connect: options => {
      const protocol = options?.protocol ?? (native() ? "native" : "rfb");
      const n = protocol === "native";
      const quality = options?.quality ?? host.getAttribute("quality") ?? connection.quality;
      if (isRDPOnly() && !options?.url && !host.transport && !options?.transport && !options?.transportFactory) return Promise.resolve();
      const url = options?.url ?? host.getAttribute("url") ?? (n && !native() ? "/session" : connection.url);
      return connectDesktop({ ...connection, ...options, url, protocol, quality: quality in (n ? latencyProfiles : qualityProfiles) ? quality : n ? "balanced" : "auto" });
    },
    disconnect, getStats, getStatus: () => viewer.getStatus(), getSessionVersion: () => viewer.sessionVersion,
    getWasmClientAPI: options => viewer.getWasmClientAPI(options), setStatsVisible, setZoom, setTouchMode, setQuality, setCodecs, listDisplays,
    setInputEnabled: enabled => {
      if (enabled && isLocked()) throw new DesktopError("permission-denied", "This desktop is view only");
      wantsControl = enabled;
      viewer.setInputEnabled(enabled);
    },
    setLatencyTarget: ms => viewer.setLatencyTarget(ms), setPictureLatency: ms => viewer.setPictureLatency(ms),
    getCapabilities: () => viewer.getCapabilities(), getExtensionFeatures: () => viewer.getExtensionFeatures(),
    beginExtension: (request, data) => viewer.beginExtension(request, data), callExtension: (request, data) => viewer.callExtension(request, data),
    getDigitizerInfo: () => viewer.getDigitizerInfo(), sendTouchFrame: frame => viewer.sendTouchFrame(frame),
    sendPenEvent: event => viewer.sendPenEvent(event), sendPhysicalKey: (usage, down) => viewer.sendPhysicalKey(usage, down),
    sendKey: (key, down) => viewer.sendKey(key, down), typeText: text => viewer.typeText(text),
    sendPointer: (x, y, buttons, wheel) => viewer.sendPointer(x, y, buttons, wheel),
    sendScroll: (...args) => viewer.sendScroll(...args),
    sendClipboardContent: content => canInput() && viewer.sendClipboardContent(content),
    setColorDepth: depth => viewer.setColorDepth(depth),
    setOutputSize: (...args) => viewer.setOutputSize(...args),
    switchDisplay: id => viewer.switchDisplay(id), displayModes: id => viewer.displayModes(id),
    setDisplayMode: (id, mode) => viewer.setDisplayMode(id, mode), resizeDesktop: (w, h) => viewer.resizeDesktop(w, h),
    sendKeys: keys => viewer.sendKeys(keys), sendClipboard: text => canInput() && viewer.sendClipboard(text),
    capturePNG: () => viewer.capturePNG(),
  };
}

// 提供可独立挂载的远程桌面元素、事件和宿主 API。
export class GoDesktopViewerElement extends HTMLElement {
  #ui; #lifetime; #clientInfo; #labels; #shortcuts;
  transport;
  onAuth;
  keepLastFrameOnDisconnect;
  offscreenRender;
  static observedAttributes = ["controls", "hide-controls", "view-only", "touch-mode", "zoom", "stats", "follow-cursor", "quality", "codecs", "dynamic-size", "data-discovering"];
  constructor() {
    super();
    this.attachShadow({ mode: "open" });
  }
  connectedCallback() {
    // 1. 每次挂载创建一份独立的画面、UI 和连接。
    this.#lifetime = new AbortController();
    this.shadowRoot.replaceChildren(template.content.cloneNode(true));
    this.#ui = mountViewer(this, this.shadowRoot, this.#lifetime.signal);
    // 2. 自动连接只在宿主明确选择时启动。
    if (this.hasAttribute("autoconnect")) queueMicrotask(() => {
      if (this.isConnected) void this.connect().catch(() => {});
    });
  }
  disconnectedCallback() { this.#lifetime?.abort(); this.#ui = undefined; }
  attributeChangedCallback(attribute) { this.#ui?.applyAttributes(attribute); }
  get labels() { return this.#labels; }
  set labels(labels) { this.#labels = { ...labels }; this.#ui?.applyLabels(); }
  get shortcuts() { return this.#shortcuts; }
  set shortcuts(shortcuts) {
    this.#shortcuts = shortcuts?.map(({ label, keys }) => ({ label, keys: [...keys] }));
    this.#ui?.renderShortcuts();
  }
  get clientInfo() { return this.#clientInfo; }
  set clientInfo(info) { this.#clientInfo = info; this.#ui?.setClientInfo(info); }
  #mountedUI() {
    if (!this.#ui) throw new DesktopError("not-ready", "Mount the desktop viewer first");
    return this.#ui;
  }
  async connect(options) {
    try { await this.#mountedUI().connect(options); }
    catch (error) { throw desktopError(error); }
  }
  disconnect() { this.#ui?.disconnect(); }
  pause() { this.#ui?.pause(); }
  resume() { return this.#ui?.resume() ?? Promise.resolve(); }
  async setQuality(quality) { return this.#mountedUI().setQuality(quality); }
  async setLatencyTarget(ms) { return this.#mountedUI().setLatencyTarget(ms); }
  async setColorDepth(depth) { return this.#mountedUI().setColorDepth(depth); }
  async setPictureLatency(ms) { return this.#mountedUI().setPictureLatency(ms); }
  getCapabilities() { return this.#mountedUI().getCapabilities(); }
  getExtensionFeatures() { return this.#mountedUI().getExtensionFeatures(); }
  async beginExtension(request, data) { return this.#mountedUI().beginExtension(request, data); }
  async callExtension(request, data) { return this.#mountedUI().callExtension(request, data); }
  async getDigitizerInfo() { return this.#mountedUI().getDigitizerInfo(); }
  sendTouchFrame(frame) { return this.#mountedUI().sendTouchFrame(frame); }
  sendPenEvent(event) { return this.#mountedUI().sendPenEvent(event); }
  sendPhysicalKey(usage, down) { return this.#mountedUI().sendPhysicalKey(usage, down); }
  sendKey(key, down) { return this.#mountedUI().sendKey(key, down); }
  typeText(text) { return this.#mountedUI().typeText(text); }
  sendPointer(x, y, buttons, wheel) { return this.#mountedUI().sendPointer(x, y, buttons, wheel); }
  sendScroll(x,y,unit,dx,dy,end=false) {return this.#mountedUI().sendScroll(x,y,unit,dx,dy,end);}
  sendClipboardContent(content) { return this.#mountedUI().sendClipboardContent(content); }
  async setOutputSize(percent, width, height) { return this.#mountedUI().setOutputSize(percent, width, height); }
  async setCodecs(codecs) { return this.#mountedUI().setCodecs(codecs); }
  setZoom(zoom) { this.#mountedUI().setZoom(zoom); }
  setInputEnabled(enabled) { this.#mountedUI().setInputEnabled(enabled); }
  setTouchMode(mode) { this.#mountedUI().setTouchMode(mode); }
  setStatsVisible(visible) { this.#mountedUI().setStatsVisible(visible); }
  async listDisplays() { return this.#mountedUI().listDisplays(); }
  async switchDisplay(id) { return this.#mountedUI().switchDisplay(id); }
  async displayModes(id) { return this.#mountedUI().displayModes(id); }
  async setDisplayMode(id, mode) { return this.#mountedUI().setDisplayMode(id, mode); }
  async resizeDesktop(width, height) { return this.#mountedUI().resizeDesktop(width, height); }
  sendKeys(keys) { return this.#mountedUI().sendKeys(keys); }
  sendClipboard(text) { return this.#mountedUI().sendClipboard(text); }
  async capturePNG() { return this.#mountedUI().capturePNG(); }
  getStats() { return this.#mountedUI().getStats(); }
  getStatus() { return this.#ui?.getStatus() ?? Promise.resolve(null); }
  get sessionVersion() { return this.#ui?.getSessionVersion(); }
  getWasmClientAPI(options) { return this.#ui?.getWasmClientAPI(options) ?? Promise.reject(new DesktopError("not-ready", "Mount the desktop viewer first")); }
}

if (!customElements.get("go-desktop-viewer")) customElements.define("go-desktop-viewer", GoDesktopViewerElement);
