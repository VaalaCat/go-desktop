# Capabilities and platform support

This matrix describes implemented paths, not a guarantee for every device or
application. The installed OS, compositor, drivers, and permission grants
control what is available. Query `Session.Capabilities(ctx)` for an open Go
session; protocol peers also negotiate the features they can use. See
[platform setup](guides/getting-started.md#platform-setup) for permissions.

## Desktop backends

| Capability | macOS | Windows | Linux X11 | Linux Wayland Direct | Linux Wayland Portal |
|---|---|---|---|---|---|
| Existing display capture | ScreenCaptureKit | DXGI, with GDI compatibility | X11; XDamage/XFixes and MIT-SHM where available | wlroots screencopy on compatible compositors | User-approved source over PipeWire |
| Keyboard and pointer | CGEvent with Accessibility grant | SendInput; normal Windows integrity and desktop restrictions apply | XTEST | Compositor virtual keyboard and pointer protocols | RemoteDesktop grant for the requested devices |
| Text | Unicode CGEvent | Unicode SendInput | Current keymap by default; optional temporary mapping | Temporary keymap on a virtual keyboard for otherwise unmapped Unicode | Unicode keysyms with a keyboard grant; application-dependent |
| Independent cursor | Native cursor source | DXGI or cursor-free GDI with a separate cursor source | XFixes | No; cursor can be embedded | Separate metadata when the portal and stream support it |
| Clipboard | NSPasteboard | Win32 clipboard | X11 selections | Compatible data-control protocol | Portal Clipboard grant |
| Digitizer | No general system-wide touch or pen injection | Synthetic touch and pen, where available | Not provided | Not provided | Touchscreen grant; no pen injection |
| Display modes | Native display modes | Native display modes | XRandR | `DisplayModes` and `SetDisplayMode` on compatible compositors | Not supported |
| Virtual outputs | Explicit opt-in to an OS-dependent private API | Manage existing driver-created outputs; no driver installation | Host-provisioned only | Host- or compositor-provisioned only | Compositor-managed virtual source if advertised and granted |
| Selected window capture | ScreenCaptureKit window filter | Windows.Graphics.Capture | XComposite | Not provided | Not provided; the picker selects a display source |
| Directed input | App process route, not independent sibling-window input | HWND message route; application-dependent | XSendEvent to the selected window; application-dependent | Not provided | Not provided |

The SDK defaults to capture-only. Input, clipboard, display changes, and
virtual-output management are separate opt-ins. Display-mode changes require
`WithResize()` and an enumerated mode on a supported backend. Portal does not
enumerate monitors before consent, and it rejects a non-empty display ID.

X11 does not modify the keymap by default. For unmapped text on a trusted X
server, `WithX11TemporaryTextKeymap()` with `WithInput()` permits temporary
leases of unused keycodes. Wayland Direct's Unicode fallback changes only its
virtual keyboard mapping, not the physical keyboard layout. See the
[input reference](reference/INPUT.md), [Wayland reference](reference/WAYLAND.md),
[display-mode reference](reference/DISPLAY-MODES.md), and [target session guide](guides/target-sessions.md).

The SDK does not install drivers, bypass system prompts or secure desktops, or
create isolated OS login sessions. Android and iOS ARM64 can build the
client/facade without the desktop dependencies, but do not have built-in
system-wide capture or input providers here.

## Native surfaces and hardware video

| Path | What it provides |
|---|---|
| macOS VideoToolbox | Native H.264 and HEVC encode/decode, AV1 decode; IOSurface-backed capture and optional Metal region processing. |
| Windows Media Foundation/D3D11 | H.264, HEVC and AV1 paths probed by direction; native D3D11 capture and region processing when supported. |
| Linux VA/DRM | H.264, HEVC and AV1 paths probed by direction/profile. Compatible Wayland Direct capture can expose DMA-BUF leases; Portal does not. |
| Browser WebCodecs | Optional browser decoding, including VP8/VP9 where the browser reports support. |

Native GPU capture and hardware encoding are separate capabilities. A codec
reported by a driver still needs verification in the requested direction
and surface format. Native surface leases are local resources, not handles
that can be sent to another host. Explicit native capture does not silently
fall back to CPU pixels.

## Protocols and host interfaces

| Interface | What it provides |
|---|---|
| Native Session | Peer protocol with exact updates and optional video, region, pacing, and digitizer features negotiated separately. |
| RFB / VNC | Standard client and server; optional Tight JPEG, clipboard, and desktop-size support depend on the peer. |
| RDP | Optional client/server adapter with TLS and configurable authorization, graphics channels, clipboard file transfer, and negotiated RDPEI touch and pen. GFX AVC420/444 requires compatible peers and codec configuration. |
| RDP classic RemoteApp (RAIL) | An explicitly authorized, fixed-size window; not a dynamic multi-window shell or Microsoft RDS replacement. |
| RTSP, ONVIF, and MPEG-TS | Optional streaming, discovery, and mux primitives; not a camera manager or recording service. |
| scrcpy | Optional Android wire integration with touch mapping and video decode examples. |
| JavaScript / WASM | Browser-side protocol APIs and incremental CPU pixel updates. `sendTouchFrame` and `sendPenEvent` send negotiated Native Session input. |
| WASI | Preview 1 reactor ABI for host-owned streams, frames, and packets. It exposes the shared negotiated extension query, not equivalent touch or pen send calls. |
| Rust | Rust host for the WASI reactor. It can query negotiated extensions but does not expose touch or pen send methods. |
| Accessibility | Optional platform services and an explicitly authorized bridge. OS permissions and scope still apply. |
| Protocol Buffers | Optional generated metadata, outside the hot frame path. |

See [protocol selection](guides/protocols.md), [digitizer input](guides/digitizer.md),
[RDP digitizer input](guides/rdp-digitizer.md), and [adaptive pacing](guides/adaptive-pacing.md).

Cross-builds and synthetic tests do not establish physical-device support or
interoperability with every peer. Check the specific deployment and see
[benchmarks](../benchmarks/README.md) for reproducible measurements.
