import type { DesktopViewer } from "./desktop-viewer.js";

export interface DesktopPoint { x: number; y: number }
export interface DesktopInputViewport extends DesktopPoint {
  width: number;
  height: number;
  viewWidth: number;
  viewHeight: number;
  scale: number;
  minScale: number;
  maxScale: number;
}
export interface DesktopInputOptions {
  viewer: Pick<DesktopViewer, "state" | "sendKey" | "sendKeys" | "sendPointer" | "sendScroll" | "scrollCapabilities" | "sendDigitizerPointer" | "sendTouch" | "typeText" | "addEventListener">;
  surface: HTMLElement;
  keyboardTarget?: HTMLElement | (() => HTMLElement);
  imeTarget?: HTMLTextAreaElement;
  getViewport(): DesktopInputViewport;
  getPointer?(): DesktopPoint | null;
  touchMode?(): "direct" | "trackpad";
  canInput?(): boolean;
  changeZoom?(scale: number, anchor: DesktopPoint, dx?: number, dy?: number): void;
  panView?(dx: number, dy: number): void;
  onPointer?(point: DesktopPoint, kind: string): void;
  onPointerKind?(kind: string): void;
  scheduleOutputSize?(): void;
  onModifiers?(keys: ReadonlySet<string>): void;
  onInputError?(message: string): void;
  onEscape?(): boolean;
  signal?: AbortSignal;
  environment?: { window: Window; document: Document };
}
export interface DesktopInputBinding {
  cancelPointers(): void;
  sendKeys(keys: readonly string[], includeModifiers?: boolean): void;
  resetIME(): void;
  toggleModifier(key: string): void;
  readonly dragging: boolean;
  readonly panning: boolean;
  readonly interacting: boolean;
}
export function bindDesktopInput(options: DesktopInputOptions): DesktopInputBinding;
export function keysym(event: { key: string; location?: number; isComposing?: boolean }): number;
export function mouseButtons(buttons: number): number;
/** Internal raw canvas binding used when the viewer owns all input. */
export function bindCanvasInput(options: {
  canvas: HTMLCanvasElement; signal: AbortSignal; keys: Map<string, number>; pointer: { id: number | null };
  canInput(): boolean; focused(): boolean; sendKey(key: number, down: boolean): boolean;
  sendPointer(x: number, y: number, mask: number): boolean;
  scrollCapabilities?(): number;
  sendScroll?(x:number,y:number,unit:1|2,dx:number,dy:number,end:boolean):boolean;
  nativePointer(event: PointerEvent, phase: "down" | "up" | "move" | "cancel" | "leave"): boolean;
  position(event: PointerEvent | WheelEvent): DesktopPoint | null; releaseInputs(): void; buttonMask(): number;
  digitizer(): { find(id: number): { local: Map<number, { down: boolean }> } | null; cancel(id: number): void } | undefined;
  fail(message: string): void; bindPointer: boolean;
}): void;
