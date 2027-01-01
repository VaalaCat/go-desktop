import type { DesktopColorDepth } from "./go-desktop.js";
import type { DesktopCapabilities, DesktopClipboardContent, DesktopClipboardEvent, DesktopExtensionEvent, DesktopExtensionResult, DesktopCodecs, DesktopQuality, DesktopTransport, DesktopWasmClientAPI, DesktopWasmOptions, ViewerStartOptions, ViewerState, ViewerStats } from "./desktop-viewer.js";
import type { DesktopErrorInfo, DigitizerInfo, Display, DisplayMode, NativeExtensionRequest, PenEvent, SessionState, TouchFrame } from "./go-desktop.js";

export interface DesktopClientInfo {
  mode?: "native" | "synthetic";
  protocol?: "native" | "rfb" | "rdp";
  view_only?: boolean;
  password_required?: boolean;
  ws_path?: string;
  session_path?: string;
  preview_path?: string;
  auth_path?: string;
  vnc_port?: number;
  rdp_port?: number;
  rdp_username?: string;
  rdp_fingerprint?: string;
}

export type DesktopLabels = Readonly<Record<string, string>>;
export interface DesktopShortcut { label: string; keys: readonly string[] }
export interface DesktopAuthResult { token?: string; url?: string | URL; previewUrl?: string | URL }
export interface GoDesktopViewerEvents {
  "gd-state": CustomEvent<ViewerState & { protocol: "rfb" | "native" }>;
  "gd-stats": CustomEvent<ViewerStats>;
  "gd-displays": CustomEvent<{ displays: Display[]; displayID?: string; modes?: DisplayMode[] }>;
  "gd-clipboard": CustomEvent<DesktopClipboardEvent>;
  "gd-extension": CustomEvent<DesktopExtensionEvent>;
  "gd-error": CustomEvent<DesktopErrorInfo & { recovering?: boolean }>;
  "gd-auth-required": CustomEvent<{ message?: string }>;
}

export class GoDesktopViewerElement extends HTMLElement {
  transport?: DesktopTransport;
  clientInfo?: DesktopClientInfo;
  /** A partial map keyed by the default English text, e.g. { View: "Ansicht", Connected: "Verbunden" }. */
  labels?: DesktopLabels;
  /** Replace the Keys menu; set undefined to restore the default list. */
  shortcuts?: readonly DesktopShortcut[];
  /** Called with the entered password. The result supplies Native session credentials and optional endpoints. */
  onAuth?: (password: string) => Promise<DesktopAuthResult>;
  keepLastFrameOnDisconnect?: boolean;
  /** Set false before connecting to keep the canvas drawable on the main thread. Default: true. */
  offscreenRender?: boolean;
  readonly sessionVersion: number | undefined;
  getStatus(): Promise<SessionState | null>;
  /** Client-only ABI on the main thread. Raw handles are independent of this element's connection. */
  getWasmClientAPI(options?: DesktopWasmOptions): Promise<DesktopWasmClientAPI>;
  /** Pass initialColorDepth to choose Native Session colors before the first picture. */
  connect(options?: ViewerStartOptions): Promise<void>;
  disconnect(): void;
  pause(): void;
  /** For an injected transport use transportFactory on connect to obtain a fresh transport. */
  resume(): Promise<void>;
  setQuality(quality: DesktopQuality): Promise<void>;
  setLatencyTarget(milliseconds: number): Promise<void>;
  setPictureLatency(milliseconds: number): Promise<void>;
  setColorDepth(depth: DesktopColorDepth): Promise<void>;
  setOutputSize(percent: number, maxWidth?: number, maxHeight?: number): Promise<void>;
  setCodecs(codecs: DesktopCodecs): Promise<void>;
  setZoom(zoom: "fit" | "1:1" | `${number}%` | number): void;
  setInputEnabled(enabled: boolean): void;
  setTouchMode(mode: "auto" | "trackpad" | "direct"): void;
  setStatsVisible(visible: boolean): void;
  listDisplays(): Promise<Display[]>;
  switchDisplay(id: string): Promise<void>;
  displayModes(id: string): Promise<DisplayMode[]>;
  setDisplayMode(id: string, mode: string): Promise<void>;
  resizeDesktop(width: number, height: number): Promise<void>;
  sendKey(keyOrKeysym: string | number, down: boolean): boolean;
  sendKeys(keys: readonly string[]): boolean;
  sendClipboard(text: string): boolean;
  sendClipboardContent(content: DesktopClipboardContent): boolean;
  getCapabilities(): DesktopCapabilities;
  getExtensionFeatures(): number;
  beginExtension(request: NativeExtensionRequest, data?: Uint8Array): Promise<void>;
  callExtension<T = unknown>(request: NativeExtensionRequest, data?: Uint8Array): Promise<DesktopExtensionResult<T>>;
  getDigitizerInfo(): Promise<DigitizerInfo>;
  sendTouchFrame(frame: TouchFrame): boolean;
  sendPenEvent(event: PenEvent): boolean;
  sendPhysicalKey(hidUsage: number, down: boolean): boolean;
  typeText(text: string): boolean;
  sendPointer(x: number, y: number, buttons?: number, wheel?: 0|8|16|32|64): boolean;
  sendScroll(x:number,y:number,unit:1|2,dx:number,dy:number,end?:boolean):boolean;
  capturePNG(): Promise<Blob>;
  getStats(): ViewerStats;
  addEventListener<K extends keyof GoDesktopViewerEvents>(type: K, listener: (event: GoDesktopViewerEvents[K]) => void, options?: boolean | AddEventListenerOptions): void;
  addEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions): void;
}

declare global {
  interface HTMLElementTagNameMap { "go-desktop-viewer": GoDesktopViewerElement }
}
