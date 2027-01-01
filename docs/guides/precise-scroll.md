# Precise scrolling

Native Session negotiates pixel and wheel-rotation input independently.
A successful negotiation says the backend supports injecting those units, not
that every receiving application will animate or respond to every sub-step.

- **Pixel**: signed logical scroll deltas, positive right/down. On macOS
  CoreGraphics pixel scroll and Wayland continuous pointer-axis input are used.
  Trackpad-style scroll can finish with `ScrollEnd`; a host that doesn't need an
  explicit end can consume the movement alone. This is not a guarantee of OS
  gesture or momentum emulation.
- **Wheel120**: signed wheel rotation, 120 units per physical detent. Windows
  sends the signed values through SendInput or window-targeted wheel messages.
  Standard RDP preserves signed rotation amounts; a discrete-only backend
  accumulates until a whole detent rather than exaggerating every fragment.
- **Discrete-only**: X11/XTest and standard RFB wheel button pulses retain
  their existing behavior. They do not advertise unsupported pixel injection.

The Go SDK's `Session.ScrollPrecise` sends one validated two-axis event and
never silently converts units. Check `Session.ScrollCapabilities` first.
`Session.Scroll` remains the detent-count convenience API. Absolute pointer
location is mapped through the selected view, while native scroll deltas are
not multiplied by capture/output scaling; a letterbox cannot receive input.
Input authorization and ordering are shared with mouse and keyboard events.

The browser's built-in wheel handling chooses the negotiated input unit and
accumulates fractional deltas independently on both axes; a continuous pixel
sequence ends after 100 ms without wheel events. For wheel-only peers it
uses a viewer policy of 40 CSS pixels per detent, not a claim about server
pixels or OS scroll settings. Standard VNC uses accumulated whole pulses.
Custom viewers can pass explicit units through `DesktopViewer.sendScroll`.

A foreign-runtime server must declare its actual input capabilities with
`host.Options.ScrollUnits` or the WASM server flags (bit 6: pixels, bit 7:
wheel120, only with input allowed). Native client feature bits 44 and 45
identify the result. The existing ordered input message carries kind 8,
ScrollUnit (1 or 2), ScrollX/ScrollY, ScrollEnd and the usual location and
optional FrameSize. The WASI exports are `gd_native_scroll_units`,
`gd_native_send_scroll`, and `gd_native_last_scroll`; the Rust binding exposes
`NativeScroll` and the corresponding methods.

Platform API references: [CoreGraphics pixel scroll](https://developer.apple.com/documentation/coregraphics/cgscrolleventunit),
[Wayland desktop portal axis events](https://flatpak.github.io/xdg-desktop-portal/docs/doc-org.freedesktop.portal.RemoteDesktop.html),
[Windows wheel messages](https://learn.microsoft.com/en-us/windows/win32/inputdev/wm-mousehwheel),
[RDP pointer events](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-rdpbcgr/2c1ced34-340a-46cd-be6e-fc8cab7c3b17).
