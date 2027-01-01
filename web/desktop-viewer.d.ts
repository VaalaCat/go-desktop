export type { DesktopErrorInfo, DesktopColorDepth } from "./go-desktop.js";
export class DesktopError extends Error {
  readonly code: string;
  constructor(code: string, message: string);
}
export function desktopError(error: unknown, code?: string, message?: string): DesktopError;
import type { DesktopErrorInfo, DesktopColorDepth, DigitizerInfo, Display, DisplayMode, GoDesktopAPI, NativeExtensionMetadata, NativeExtensionRequest, PenEvent, PenPhase, SessionState, TouchFrame, VideoCodec } from "./go-desktop.js";
export type TransportLane = "control" | "picture" | "preview";
export interface DesktopTransport {
  readonly lanes: readonly TransportLane[];
  send(lane: TransportLane, data: Uint8Array): void;
  onData(handler: (lane: TransportLane, data: Uint8Array) => void): void;
  onClose(handler: (reason?: string, lane?: TransportLane) => void): void;
  /** Stops only the optional Preview lane, including any reconnect attempts. */
  closePreview?(): void;
  close(): void;
}
export interface DesktopTransportContext {
  readonly sessionVersion: number;
  readonly abiVersion: GoDesktopAPI["abiVersion"];
  readonly protocol: "native" | "rfb";
  /** Requested lanes (control plus any configured Native endpoints); the returned transport supplies its actual lanes. */
  readonly lanes: readonly TransportLane[];
  /** Aborted when the connection is stopped, replaced, or fails. */
  readonly signal: AbortSignal;
}
export type DesktopWasmClientAPI = Readonly<Omit<GoDesktopAPI,
  "createServer" | "createServerWithOptions" | "createNativeServer" | "createNativeLaneServer" |
  "publishClipboardContent" | "publishCursor" | "publishClipboard" | "publishFrame" | "nextInput"
>>;
export type DesktopWasmOptions = { wasmURL?: string | URL; runtimeURL?: string | URL; api?: GoDesktopAPI };
export interface WebSocketTransportOptions {
  url?: string | URL;
  pictureUrl?: string | URL;
  previewUrl?: string | URL;
  token?: string;
  allowCrossOrigin?: boolean;
  allowPlaintext?: boolean;
  maxBufferedBytes?: number;
  socketFactory?: (url: string) => WebSocket;
}
export class WebSocketTransport implements DesktopTransport {
  constructor(options?: WebSocketTransportOptions);
  readonly lanes: readonly TransportLane[];
  /** Bytes the open socket can send before reaching its configured buffer limit. */
  availableSendBytes(lane: TransportLane): number;
  isOpen(lane: TransportLane): boolean;
  onOpen(handler: (lane: TransportLane) => void): void;
  send(lane: TransportLane, data: Uint8Array): void;
  onData(handler: (lane: TransportLane, data: Uint8Array) => void): void;
  onClose(handler: (reason?: string, lane?: TransportLane) => void): void;
  closePreview(): void;
  close(reason?: string): void;
}
export type DesktopCodecs = "auto" | "none" | VideoCodec | `${string},${string}` | readonly VideoCodec[];
export interface DesktopCapabilities {
  bits: number;
  input: boolean; physicalKeys: boolean; textInput: boolean; clipboard: boolean; cursor: boolean;
  displays: boolean; displayManagement: boolean; jpeg: boolean; resize: boolean; outputSize: boolean;
  pictureLatency: boolean; colorDepth: boolean; scrollPixels:boolean; scrollWheel120:boolean; picture: boolean; preview: boolean; visualPause: boolean; touch: boolean; pen: boolean;
  h264: boolean; h265: boolean; av1: boolean; vp8: boolean; vp9: boolean;
  files: boolean; semantic: boolean; semanticActions: boolean; virtualOutputs: boolean; virtualOutputManagement: boolean;
}
export interface DesktopClipboardContent { text?: string; png?: Uint8Array | null }
export interface DesktopClipboardEvent { sequence: number; text: string; png: Uint8Array | null }
export interface DesktopExtensionResult<T = unknown> { metadata: NativeExtensionMetadata<T>; data: Uint8Array }
export interface DesktopExtensionEvent extends DesktopExtensionResult { operation: NativeExtensionRequest["operation"]; error?: DesktopErrorInfo }
export type DesktopQuality = "auto" | "exact" | "balanced" | "fast" | "smooth" | "sharp";
export interface ViewerState { phase: "idle"|"loading"|"connecting"|"ready"|"disconnected"|"error"; error: DesktopErrorInfo | null; inputEnabled: boolean; digitizerMode:"native"|"mouse"; nativeTouch:boolean; nativePen:boolean }
export interface ViewerStats { width: number; height: number; sequence: number; receivedBytes: number; sentBytes: number; inputEvents: number; /** Packed framebuffer bytes copied from WASM, not wire traffic. */ pixelBytes: number; pixelRects: number; fullFrames: number;
  protocol: "rfb" | "native"; encoding: string; videoMode: "none" | "full" | "region";
  quality: string; outputWidth: number; outputHeight: number; fps: number;
  /** Bits per second measured on the desktop transport. */
  downloadBps: number; uploadBps: number; frames: number;
  zoom: number; inputMode: "control" | "read-only"; touchMode: "trackpad" | "direct";
}
export interface ViewerStartOptions {
  api?: GoDesktopAPI;
  /** Raw or gzip-compressed WASM URL. The first Worker-backed start selects the runtime for this viewer. */
  wasmURL?: string|URL;
  runtimeURL?: string|URL;
  /** Same-origin /vnc by default (native mode: /session). */
  url?: string|URL;
  protocol?: "rfb"|"native";
  previewUrl?: string | URL;
  pictureUrl?: string | URL;
  token?: string;
  transport?: DesktopTransport;
  /** Open a fresh transport after the WASM API reports its versions; called again on reconnect/fallback. */
  transportFactory?: (context: DesktopTransportContext) => DesktopTransport | Promise<DesktopTransport>;
  /** Set false to keep execution on the main thread. Choose before transferring the canvas. */
  worker?: boolean;
  /** Transfer the canvases to the Worker when supported. Defaults to true; choose before the first start. */
  offscreenRender?: boolean;
  /** Worker script and type are selected on the first Worker-backed start. */
  workerURL?: string | URL;
  workerType?: WorkerType;
  keepPicture?: boolean;
  keepLastFrameOnDisconnect?: boolean;
  /** Native extension request bits: files, semantic, actions, virtual outputs, virtual management. Default: 31. */
  extensions?: number;
  codecs?: DesktopCodecs;
  quality?: DesktopQuality;
  /** Native Session only; set before requesting the first picture if supported. Defaults to 32. */
  initialColorDepth?: DesktopColorDepth;
  pictureCapacity?: number;
  password?: string;
  /** Explicitly trusted local stream only; default false. */
  allowTrustedNone?: boolean;
  /** Native Session input negotiation only; local input remains off until setInputEnabled. */
  enableInput?: boolean;
  /** Native Session defaults to true digitizer input when negotiated; RFB
   * defaults to mouse compatibility. Set "mouse" explicitly for Native
   * Session touch/pen-to-mouse compatibility, including old ABI runtimes. */
  digitizerMode?: "native"|"mouse";
  /** Forward browser-reported touch pressure only when negotiated. Default false
   * because generic browsers may supply synthetic pressure values. */
  forwardTouchPressure?: boolean;
  clipboard?: boolean;
  continuousUpdates?: boolean;
  /** RFB only; explicit optional Tight JPEG quality, 0 remains lossless. */
  jpegQuality?: number;
  capacity?: number;
  maxPixels?: number;
  maxQueuedBytes?: number;
  maxBufferedBytes?: number;
  timeoutMs?: number;
  /** Video decoder output deadline in ms; defaults to 5000. */
  videoDecodeTimeoutMs?: number;
  allowCrossOrigin?: boolean;
  /** Permit same-origin plaintext WebSocket and opt-in passwordless RFB on non-loopback hosts. */
  allowSameOriginPlaintext?: boolean;
  socketFactory?: (url: string) => WebSocket;
}
export function loadGoDesktop(options?: { wasmURL?: string|URL; runtimeURL?: string|URL }): Promise<GoDesktopAPI>;
export class DesktopViewer extends EventTarget {
  /** Set bindPointer to false when the host handles pointer events with sendPointer. */
  constructor(options: { canvas: HTMLCanvasElement; cursorCanvas?: HTMLCanvasElement|null; previewCanvas?: HTMLCanvasElement|null; bindPointer?: boolean });
  readonly state: ViewerState;
  /** Native Session wire version reported by WASM; undefined before initialization. */
  readonly sessionVersion: number | undefined;
  getStatus(): Promise<SessionState | null>;
  getStats(): ViewerStats;
  /** Enable periodic stats samples without waking the renderer. */
  setStatsEnabled(enabled: boolean): void;
  /** Client-only ABI on the main thread. Raw handles are independent of the Viewer and must be closed by the caller. */
  getWasmClientAPI(options?: DesktopWasmOptions): Promise<DesktopWasmClientAPI>;
  readonly capabilities: number;
  /** Bit 1: pixel units, bit 2: 120 wheel units per detent. */
  readonly scrollCapabilities: number;
  sendScroll(x:number,y:number,unit:1|2,dx:number,dy:number,end?:boolean):boolean;
  readonly inputAvailable: boolean;
  start(options?: ViewerStartOptions): Promise<void>;
  setInputEnabled(enabled: boolean): void;
  /** Framebuffer position, RFB button mask, and an optional RFB wheel pulse. */
  sendPointer(x: number, y: number, buttons?: number, wheel?: 0|8|16|32|64): boolean;
  /** Send one key phase using a DOM key name or numeric X11 keysym. */
  sendKey(keyOrKeysym: string | number, down: boolean): boolean;
  /** Press DOM key names in order and release them in reverse order. */
  sendKeys(keys: readonly string[]): boolean;
  sendClipboard(text: string): boolean;
  sendClipboardContent(content: DesktopClipboardContent): boolean;
  /** Await the Native Session peer's clipboard reply. Rejects on failure or disconnect. */
  setClipboardContent(content: DesktopClipboardContent): Promise<void>;
  getCapabilities(): DesktopCapabilities;
  getExtensionFeatures(): number;
  /** Resolve when the extension request is accepted; its result is emitted as an extension event. */
  beginExtension(request: NativeExtensionRequest, data?: Uint8Array): Promise<void>;
  /** Resolve with the corresponding completed extension result. Protocol errors are represented in metadata. */
  callExtension<T = unknown>(request: NativeExtensionRequest, data?: Uint8Array): Promise<DesktopExtensionResult<T>>;
  getDigitizerInfo(): Promise<DigitizerInfo>;
  sendTouchFrame(frame: TouchFrame): boolean;
  sendPenEvent(event: PenEvent): boolean;
  sendPhysicalKey(hidUsage: number, down: boolean): boolean;
  sendDigitizerPointer(event: PointerEvent, phase: PenPhase, x: number, y: number): boolean;
  typeText(text: string): boolean;
  sendTouch(id: number, phase: 1 | 2 | 3 | 4, x: number, y: number): boolean;
  setQualityLabel(quality: DesktopQuality): void;
  listDisplays(): Promise<Display[]>;
  switchDisplay(id: string): Promise<void>;
  displayModes(id: string): Promise<DisplayMode[]>;
  setDisplayMode(id: string, modeID: string): Promise<void>;
  resizeDesktop(width: number, height: number): Promise<void>;
  setOutputSize(percent: number, maxWidth?: number, maxHeight?: number): Promise<void>;
  setLatencyTarget(ms: number): Promise<void>;
  setVisualPaused(paused: boolean): Promise<number>;
  setPictureLatency(ms: number): Promise<void>;
  setColorDepth(depth: DesktopColorDepth): Promise<void>;
  capturePNG(): Promise<Blob>;
  stop(): void;
  destroy(): void;
  addEventListener(type: "canvaschange", listener: (event: CustomEvent<{canvas: HTMLCanvasElement; previewCanvas: HTMLCanvasElement | null}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "state", listener: (event: CustomEvent<ViewerState>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "stats", listener: (event: CustomEvent<ViewerStats>) => void, options?: boolean|AddEventListenerOptions): void;
  /** First complete Native visual received, before browser decoding and drawing. Timestamp in the page's performance clock. */
  addEventListener(type: "firstvisual", listener: (event: CustomEvent<{receivedAt: number}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "visualconfirmed", listener: (event: CustomEvent<{resumeID: number}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "frame", listener: (event: CustomEvent<{width:number;height:number;sequence:number;resumeID:number}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "cursor", listener: (event: CustomEvent<{x:number;y:number;visible:boolean;hotspotX?:number;hotspotY?:number;shapeChanged?:boolean;pixels?:Uint8Array}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "clipboard", listener: (event: CustomEvent<DesktopClipboardEvent>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "extension", listener: (event: CustomEvent<DesktopExtensionEvent>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "codecs", listener: (event: CustomEvent<{codecs: string[]}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "operationerror" | "videoerror", listener: (event: CustomEvent<DesktopErrorInfo>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: string, listener: EventListenerOrEventListenerObject|null, options?: boolean|AddEventListenerOptions): void;
}
