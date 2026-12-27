import "./go-desktop-element.js";

const desktop = document.querySelector("go-desktop-viewer");

// 读取 CLI 提供的连接信息；静态页面保留手动连接。
async function discoverDesktop() {
  // 1. 读取同源元数据并选择已启用的协议。
  let info;
  try {
    const response = await fetch("/api/info", { signal: AbortSignal.timeout(3500), cache: "no-store" });
    if (response.ok) {
      const data = await response.json();
      if (typeof data?.password_required === "boolean") info = data;
    }
  } catch { /* There is no discovery endpoint on a standalone static host. */ }
  desktop.removeAttribute("data-discovering");
  desktop.clientInfo = info;
  if (!info || info.protocol === "rdp" || (!info.ws_path && !info.session_path)) return;
  // 2. Native 模式启用自动传输尺寸；受保护服务等待卡片提交。
  if (info.protocol === "native") desktop.setAttribute("dynamic-size", "");
  if (!info.password_required) await desktop.connect().catch(() => {});
}

void discoverDesktop();
