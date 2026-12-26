import type { GoDesktopAPI } from "./go-desktop.js";
export interface ViewerState { phase: "idle"|"loading"|"connecting"|"ready"|"disconnected"|"error"; error: string; inputEnabled: boolean; digitizerMode:"native"|"mouse"; nativeTouch:boolean; nativePen:boolean }
export interface ViewerStats { width: number; height: number; sequence: number; receivedBytes: number; sentBytes: number; inputEvents: number; /** Packed framebuffer bytes copied from WASM, not wire traffic. */ pixelBytes: number; pixelRects: number; fullFrames: number }
export interface ViewerStartOptions {
  api?: GoDesktopAPI;
  wasmURL?: string|URL;
  runtimeURL?: string|URL;
  /** Same-origin /vnc by default (native mode: /session). */
  url?: string|URL;
  protocol?: "rfb"|"native";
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
  allowCrossOrigin?: boolean;
  /** Permit same-origin plaintext WebSocket and opt-in passwordless RFB on non-loopback hosts. */
  allowSameOriginPlaintext?: boolean;
  socketFactory?: (url: string) => WebSocket;
}
export function loadGoDesktop(options?: { wasmURL?: string|URL; runtimeURL?: string|URL }): Promise<GoDesktopAPI>;
export class DesktopViewer extends EventTarget {
  /** Set bindPointer to false when the host handles pointer events with sendPointer. */
  constructor(options: { canvas: HTMLCanvasElement; cursorCanvas?: HTMLCanvasElement|null; bindPointer?: boolean });
  readonly state: ViewerState;
  readonly stats: ViewerStats;
  start(options?: ViewerStartOptions): Promise<void>;
  setInputEnabled(enabled: boolean): void;
  /** Framebuffer position, RFB button mask, and an optional RFB wheel pulse. */
  sendPointer(x: number, y: number, buttons?: number, wheel?: 0|8|16|32|64): boolean;
  /** Press DOM key names in order and release them in reverse order. */
  sendKeys(keys: readonly string[]): boolean;
  sendClipboard(text: string): boolean;
  capturePNG(): Promise<Blob>;
  stop(): void;
  destroy(): void;
  addEventListener(type: "state", listener: (event: CustomEvent<ViewerState>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "stats", listener: (event: CustomEvent<ViewerStats>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "frame", listener: (event: CustomEvent<{width:number;height:number;sequence:number}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "cursor", listener: (event: CustomEvent<{x:number;y:number;visible:boolean}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "clipboard", listener: (event: CustomEvent<{sequence:number;text:string}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: "operationerror", listener: (event: CustomEvent<{message:string}>) => void, options?: boolean|AddEventListenerOptions): void;
  addEventListener(type: string, listener: EventListenerOrEventListenerObject|null, options?: boolean|AddEventListenerOptions): void;
}
