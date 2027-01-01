export type DesktopColorDepth = 32 | 16 | 8 | 4;
/** Transport-neutral browser binding. Buffers contain bytes of the explicitly selected Session/RFB protocol, or BGRA8 pixels. */
export type Status = 1 | 2 | 3 | 4;
export interface DesktopErrorInfo { code: string; message: string }
export interface SessionState {status: Status; inputFree: number; outputReady: number; error: DesktopErrorInfo | null}
export interface FrameInfo {width: number; height: number; stride: number; sequence: number; encoding?: string | number}
/** Metadata flag bits: Cursor=1, Clipboard=2, ContinuousUpdates=4. */
export type MetadataFlags = number;
export interface RFBOptions {
 cursor?:boolean; clipboard?:boolean; continuousUpdates?:boolean;
 /** Client: 0=lossless, 1–100=standard Tight JPEG quality offer. */
 jpegQuality?:number;
 /** Server: permit standard Tight JPEG when negotiated. */
 allowJPEG?:boolean;
}
/** Direct Session creation flags: cursor=1, clipboard=2, input=4, JPEG=8, displays=16, resize=32, server pixel scroll=64, server wheel120=128.
 * Set 256 on a hybrid/region client only if it draws each video frame before drawing the next raster update. */
export type NativeFlags = number;
export interface CursorInfo {width:number;height:number;stride:number;x:number;y:number;hotspotX:number;hotspotY:number;visible:boolean;shapeId:number;bytes:number}
export interface ClipboardSnapshot {sequence:number;text:string}
export type VideoCodec = "h264" | "h265" | "av1" | "vp8" | "vp9";
export interface DesktopRect {x:number;y:number;width:number;height:number}
/** Packed BGRA rectangles of one immutable snapshot. `base` is the exact
 * previous drawn sequence; full updates have base=0 and one full rectangle.
 * Concatenate each rectangle's tightly packed rows in `rects` order. */
export interface FrameDelta {width:number;height:number;sequence:number;base:number;full:boolean;rects:DesktopRect[];bytes:number;requiredBytes:number}
export interface DesktopVisual {
 readonly deliveryID?:number; // zero for preview or unnegotiated feedback
 /** Milliseconds since the full wire reply arrived, on the local clock. */
 readonly receiveAgeMs?:number;
 readonly resumeID?:number;
 readonly unchanged?:boolean;
 /** Decimal sequence for nativeDigitizer. Multiple updates can share a sequence; draw each in order. */
 sequence:string;
 width:number;
 height:number;
 /** True discards all previous pixels. The rects then cover the whole canvas. */
 isFullFrame:boolean;
 /** True changes only the overlay; do not treat it as a new reliable picture. */
 isPreviewOnly:boolean;
 /** Draw in order. RGBA is tightly packed; JPEG carries the original encoded tile bytes. */
 rects:(DesktopRect & {kind:"rgba"|"jpeg"|"png";data:Uint8Array})[];
 /** Independent transparent overlay. Apply reset/clear before painting rects.
  * Async raster decodes must be discarded if a later change cleared or replaced the cell. */
 preview?: {reset:boolean;clear:DesktopRect[];rects:(DesktopRect & {kind:"jpeg"|"png";data:Uint8Array})[]};
 /** Draw after the rectangles. Reset the decoder, not the canvas. */
 video?: {
  codec: VideoCodec;
  data: Uint8Array;
  config: Uint8Array;
  /** Exact signed decimal timestamp. */
  pts: string;
  /** Zero for legacy Annex-B without timestamps. */
  timeScale: number;
  keyframe: boolean;
  needsDecoderReset: boolean;
  region: DesktopRect;
 };
}
export interface Display {ID:string;Name:string}
export interface DisplayMode {ID:string;PixelSize:{X:number;Y:number};Current:boolean}
/** When -3 (queue full) is returned, keep the unaccepted input and retry it
 * before later input. Never drop an unaccepted key or button release. */
export type InputResult = 0 | -1 | -2 | -3;
export interface NativeClipboardSnapshot extends ClipboardSnapshot {png:Uint8Array}
export interface InputEvent {kind: 1 | 2 | 3 | 4 | 5 | 8; keysym: number; down: boolean; x: number; y: number; buttons: number; text: string; png?: Uint8Array; unit?:1|2;dx?:number;dy?:number;end?:boolean;frameWidth?:number;frameHeight?:number}
/** Optional direct Session extensions. Bits: files=1, semantic=2,
 * semantic actions=4, virtual outputs=8, virtual management=16.
 * Negotiated output also includes native touch=32 and pen=64 when input was requested.
 * Actual remote rights are negotiated. All extension operations share one
 * pending request/result credit, independent of visual frames. */
export type NativeExtensionFlags = number;
export type NativeClientMode = 0|1|2|3; // exact, video, hybrid, region
export interface NativeFileEntry {Name:string;Size:number}
export interface NativeFileOffer {generation:string;files:NativeFileEntry[]}
export interface NativeSemanticState {Visible:boolean;Showing:boolean;Enabled:boolean;Focusable:boolean;Focused:boolean;Editable:boolean;Protected:boolean}
export interface NativeSemanticAction {Kind:"invoke"|"focus"|"set-text";Name?:string;Text?:string}
export interface NativeSemanticNode {Ref:string;Parent:string;Role:string;Name:string;State:NativeSemanticState;Bounds:{X:number;Y:number;Width:number;Height:number}|null;Actions:{Kind:NativeSemanticAction["Kind"];Name:string}[]|null;ChildCount:number}
export interface NativeSemanticTree {ObservedFrom:string;ObservedUntil:string;ExpiresAt:string;Coordinates:"atspi-screen"|"ax-screen-points"|"uia-screen";Root:string;Nodes:NativeSemanticNode[];Truncated:boolean}
export interface NativeVirtualOutput {ID:string;Name:string;Enabled:boolean;CaptureDisplayID:string}
export type NativeExtensionRequest =
  {operation:"file-offer"} |
  {operation:"file-read";generation:string;index:number;offset:string;length:number} |
  {operation:"file-begin";files:NativeFileEntry[]} |
  {operation:"file-write";generation:string;index:number;offset:string} |
  {operation:"file-finish"|"file-abort";generation:string} |
  {operation:"semantic-snapshot"} |
  {operation:"semantic-action";ref:string;action:NativeSemanticAction} |
  {operation:"virtual-outputs"} |
  {operation:"virtual-output-set";virtualID:string;enabled:boolean} |
  {operation:"digitizer";sequence:string};
export interface NativeExtensionMetadata<T=unknown> {ok:boolean;value?:T;error?:string;error_code?:string}
export interface NativeExtensionResult {metadata:string;data:Uint8Array}
export interface InputGeometry {Generation:string;Revision:string;Size:{X:number;Y:number}}
export interface DigitizerCapabilities {MaxTouches:number;TouchPressure:boolean;Pen:boolean;PenPressure:boolean;PenTilt:boolean;PenHover:boolean}
export interface DigitizerInfo {Geometry:InputGeometry;Capabilities:DigitizerCapabilities}
/** Contact phase: down=1, move=2, up=3, cancel=4; pen-only hover=5, leave=6. */
export type TouchPhase = 1|2|3|4;
export type PenPhase = TouchPhase|5|6;
export interface TouchContact {ID:number;Phase:TouchPhase;Position:{X:number;Y:number};Pressure?:number;HasPressure?:boolean}
export interface TouchFrame {Geometry:InputGeometry;Contacts:TouchContact[]}
export interface PenEvent {Geometry:InputGeometry;ID:number;Phase:PenPhase;Position:{X:number;Y:number};Pressure?:number;HasPressure?:boolean;TiltX?:number;TiltY?:number;HasTilt?:boolean;Eraser?:boolean;Barrel?:boolean}

export interface GoDesktopAPI {
 readonly abiVersion: 1;
 createClient(capacity: number, maxPixels: number, allowTrustedNone: boolean): number;
 createServer(capacity: number, maxPixels: number, width: number, height: number, allowTrustedNone: boolean): number;
 createClientWithOptions(capacity:number,maxPixels:number,allowTrustedNone:boolean,options:MetadataFlags|RFBOptions):number;
 /** Classic VNC auth, 1–8 non-NUL UTF-8 bytes. Never falls back to None.
  * The host must provide a private/authenticated encrypted transport. */
 createClientWithPassword(capacity:number,maxPixels:number,password:string,options:MetadataFlags|RFBOptions):number;
 createServerWithOptions(capacity:number,maxPixels:number,width:number,height:number,allowTrustedNone:boolean,options:MetadataFlags|RFBOptions):number;
 /** Direct Session, no RFB wire. trustedStream must be true; host authenticates transport. */
 createNativeClient(capacity:number,maxPixels:number,trustedStream:boolean,flags:NativeFlags,initialColorDepth?:DesktopColorDepth):number;
 /** Encoded H.264, caller decodes and renders. One pending packet, not a latest-frame overwrite. */
 createNativeVideoClient(capacity:number,maxPixels:number,trustedStream:boolean,flags:NativeFlags):number;
 /** Opt-in nonempty codec set; the server selects its preferred mutual codec. */
 createNativeVideoClientWithCodecs(capacity:number,maxPixels:number,trusted:boolean,flags:NativeFlags,codecs:readonly VideoCodec[]):number;
 createNativeHybridClientWithCodecs(capacity:number,maxPixels:number,trusted:boolean,flags:NativeFlags,codecs:readonly VideoCodec[]):number;
 createNativeRegionClientWithCodecs(capacity:number,maxPixels:number,trusted:boolean,flags:NativeFlags,codecs:readonly VideoCodec[]):number;
 /** Empty codecs offers legacy H.264; zero timeout uses the Session default. */
 createNativeExtendedClient(capacity:number,maxPixels:number,trusted:boolean,flags:NativeFlags,mode:NativeClientMode,codecs:readonly VideoCodec[],extensions:NativeExtensionFlags,handshakeTimeoutMs:number,pictureWindow:number,pictureBytesTarget:number,initialColorDepth?:DesktopColorDepth):number;
 /** Optional transport queues. Zero picture/preview capacity preserves the
  * single stream. Host pairs and authenticates all lanes. Preview needs
  * hybrid/region and the JPEG flag. */
 createNativeLaneClient(capacity:number,maxPixels:number,trusted:boolean,flags:NativeFlags,mode:NativeClientMode,codecs:readonly VideoCodec[],extensions:NativeExtensionFlags,handshakeTimeoutMs:number,pictureCapacity:number,previewCapacity:number,pictureWindow:number,pictureBytesTarget:number,initialColorDepth?:DesktopColorDepth):number;
 createNativeLaneServer(capacity:number,maxPixels:number,width:number,height:number,trusted:boolean,flags:NativeFlags,pictureCapacity:number,previewCapacity:number):number;
 /** Control=0, Picture=1, Preview=2. For Preview outputReady is one datagram's length. */
 nativeLaneState(session:number,lane:0|1|2):{inputFree:number;outputReady:number;inputEnded:boolean;closed:boolean}|null;
 /** Reliable lanes: retain/retry unaccepted bytes. Preview: whole datagram or 0; discard on 0. */
 feedNativeLane(session:number,lane:0|1|2,data:Uint8Array):number;
 /** Preview: whole datagram or 0; -2 means the destination is too short. */
 drainNativeLane(session:number,lane:0|1|2,out:Uint8Array):number;
 endNativeLane(session:number,lane:0|1|2):number;
 sessionVersion():number;
 /** Negotiated Session feature bits, not the creation flags:
  * 1 input, 2 physical keys, 3 text, 4 clipboard, 5 cursor, 6 displays,
  * 7 display management, 31 JPEG, 32 resize, 39 output size, 40 picture
   * latency, 41 color depth. JavaScript & uses only the low
  * 32 bits; test resize with Math.floor(caps / 2 ** 32) % 2 === 1. */
 desktopCapabilities(session:number):number;
 /** Consume one ordered update, or null until ready. Do not skip or merge updates. */
 nextVisual(session:number):DesktopVisual|null;
 reportNativePresentation(session:number,deliveryID:number,stage:2|3):InputResult;
 listDisplays(session:number):Promise<Display[]>;
 displayModes(session:number,id:string):Promise<DisplayMode[]>;
 setDisplayMode(session:number,id:string,modeID:string):Promise<void>;
 switchDisplay(session:number,id:string):Promise<void>;
 resizeDesktop(session:number,width:number,height:number):Promise<void>;
 /** Percent is 1–100; each zero maximum is unlimited. Does not resize the remote display. */
 setOutputSize(session:number,percent:number,maxWidth:number,maxHeight:number):Promise<void>;
 /** 0 disables the target; otherwise 25–2000 milliseconds. */
 setVisualPaused(session:number,paused:boolean):Promise<number>;
 setPictureLatency(session:number,milliseconds:number):Promise<void>;
 setColorDepth(session:number,depth:DesktopColorDepth):Promise<void>;
 /** Consume one recoverable input, text, clipboard or cursor error. Only the most recent 32 are retained. Display promises reject separately. */
 takeOperationError(session:number):DesktopErrorInfo|null;
 nativeExtensionFeatures(session:number):NativeExtensionFlags;
 /** metadata = JSON.stringify(NativeExtensionRequest). Only file-write takes data.
  * Returns 0 on accepted async request, negative on invalid/denied/busy. */
 beginNativeExtension(session:number,metadata:string,data:Uint8Array):number;
 /** Consume one completed output; null until ready. Decode metadata as JSON. */
 takeNativeExtension(session:number):NativeExtensionResult|null;
 createNativeHybridClient(capacity:number,maxPixels:number,trustedStream:boolean,flags:NativeFlags):number;
 createNativeRegionClient(capacity:number,maxPixels:number,trusted:boolean,flags:NativeFlags):number;
 createNativeServer(capacity:number,maxPixels:number,width:number,height:number,trustedStream:boolean,flags:NativeFlags):number;
 sendPhysicalKey(session:number,hidUsage:number,down:boolean):InputResult;
 typeText(session:number,text:string):InputResult;
 /** Fetch the geometry token for an actually displayed frame sequence.
  * With capability 39, Geometry.Size is the original remote size: convert
  * touch/pen coordinates to these pixels before sending. Transmission-only
  * resizes keep the token. Fixed views use the displayed size. */
 nativeDigitizer(session:number,displayedSequence:string):Promise<DigitizerInfo>;
 /** JSON.stringify(TouchFrame/PenEvent), same bounded queue as keyboard. */
 sendTouchFrame(session:number,metadata:string):InputResult;
 sendPenEvent(session:number,metadata:string):InputResult;
 sendClipboardContent(session:number,text:string,png:Uint8Array):InputResult;
 setClipboardContent(session:number,text:string,png:Uint8Array):Promise<void>;
 publishClipboardContent(session:number,text:string,png:Uint8Array):number;
 nativeClipboardSnapshot(session:number):NativeClipboardSnapshot|null;
 cursorInfo(session:number):CursorInfo|null;
 /** Independent packed RGBA8 cursor shape, atomic metadata and pixels. */
 copyCursorSnapshot(session:number,destination:Uint8Array):CursorInfo|null;
 publishCursor(session:number,pixels:Uint8Array,width:number,height:number,x:number,y:number,hotspotX:number,hotspotY:number,visible:boolean):number;
 clipboardSnapshot(session:number):ClipboardSnapshot|null;
 publishClipboard(session:number,text:string):number;
 close(session: number): number;
 endInput(session: number): number;
 /** Register a coalesced change notification; null unregisters it. */
 onChange(session: number, callback: (() => void) | null): number;
 status(session: number): SessionState | null;
 /** Returns number of consumed bytes, or negative error. Retain unaccepted tail. */
 feed(session: number, bytes: Uint8Array): number;
 drain(session: number, destination: Uint8Array): number;
 frameInfo(session: number): FrameInfo | null;
 copyFrame(session: number, destination: Uint8Array): number;
 /** Atomic frame metadata and BGRA copy. A successful Direct Session copy consumes the update. */
 copyFrameSnapshot(session: number,destination:Uint8Array): (FrameInfo & {bytes:number}) | null;
 /** Optional for ABI-1 runtimes. Request the exact previously drawn sequence
  * (0 for full). -2 is a short destination; it consumes no Native credit.
  * Successful copies consume the Native update. Never advance the base until drawn. */
 copyFrameDelta?(session:number,after:number,destination:Uint8Array):FrameDelta|null;
 publishFrame(session: number, bgra: Uint8Array, width: number, height: number): number;
 sendKey(session: number, keysym: number, down: boolean): InputResult;
 sendPointer(session: number, x: number, y: number, buttons: number, frameWidth: number, frameHeight: number): InputResult;
 sendScroll(session:number,x:number,y:number,unit:1|2,dx:number,dy:number,frameWidth:number,frameHeight:number,end:boolean):InputResult;
 sendClipboard(session: number,text: string): InputResult;
 nextInput(session: number): InputEvent | null;
}
declare global { var GoDesktop: GoDesktopAPI | undefined; }
