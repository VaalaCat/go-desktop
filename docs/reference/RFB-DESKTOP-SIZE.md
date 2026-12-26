# Standard RFB display resizing

The ordinary and strict native-surface RFB paths implement the public
[ExtendedDesktopSize](https://github.com/rfbproto/rfbproto/blob/master/rfbproto.rst#extendeddesktopsize-pseudo-encoding)
pseudo-encoding (-308) and
[SetDesktopSize](https://github.com/rfbproto/rfbproto/blob/master/rfbproto.rst#setdesktopsize)
client message (251). This is not a new proprietary RFB message.

- Server always honors EDS discovery when a viewer advertises it; it does not
  grant permission to change display modes. If both desktop-size variants
  are advertised, EDS is used instead of legacy DesktopSize.
- Every full framebuffer request emits EDS as a **separate data-free
  framebuffer update**. Normal pixel data follows in its own update.
  After a size change the old pixel/codec baseline is discarded; an
  incremental request at the new dimensions obtains the necessary pixels.
- A successful explicit resize echoes the client's exact valid layout with
  reason 1 / status 0. Other EDS viewers immediately receive reason 2, and
  older viewers continue to receive the ordinary DesktopSize extension.
  External native changes use reason 0. Rejection uses status 1 (policy or
  unsupported capability), 2 (native resource/control confirmation failure),
  or 3 (invalid/unsupported layout or mode), without changing client state.
  Client also handles forwarded/unknown failure status without changing
  framebuffer dimensions. A slow peer that cannot receive queued ordered
  mode events is disconnected rather than losing them silently.
- Native resolution changes are **disabled by default** and require explicit
  `ServerConfig.AllowResize` as well as an authorized source exposing
  `desktop.Resizer`. This can be a native resizer or a resizable engine view. Pointer and
  keyboard authorization remains independent through `ReadOnly` / input
  policy. SetDesktopSize is not accepted before the viewer has received the
  EDS capability response. No arbitrary physical layout, virtual monitor
  creation, or output scaling is part of the RFB request.
- Server currently exposes one logical screen covering the selected exported
  framebuffer, with a stable ID of 0 and flags 0. Client parses a full
  bounded multi-screen layout (including overlapping viewports allowed by
  RFB), preserves IDs/flags and validates total pixel limits. Server rejects
  attempts to add or rearrange screens. To select another native display, use
  `godesktop.Session.Switch` with its display ID independently of RFB.

## Go client

```go
c, err := rfb.Connect(ctx, stream, rfb.ClientConfig{
    AllowNone: true, // only on an already trusted/authenticated stream
    EnableExtendedDesktopSize: true,
})
// Start the reader loop or explicitly request/receive the initial layout.
layout, ok := c.DesktopLayout()
if ok && len(layout.Screens) == 1 {
    err = c.ResizeDesktop(image.Pt(1280, 720))
}
// Sending the request is asynchronous. The actual server result is visible
// in c.LastDesktopSizeEvent() after the update reader consumes the response.
```

`Client.SetDesktopSize(layout)` accepts an explicitly chosen layout, while
`ResizeDesktop` is a convenience for the negotiated single full-frame screen.
`ReadUpdate` returns metadata-only EDS updates with no damage; a successful
size change marks Resized. `Run` uses incremental requests after EDS and
does not render same-size metadata-only EDS as a new pixel frame.
`ReadSurfaceUpdate` returns no lease for EDS; strict surface decoding never
uses CPU framebuffers for layout metadata or native resize confirmation.
`DesktopLayout()` and `LastDesktopSizeEvent()` are concurrency-safe getters.
Legacy client behavior remains the default if EDS is not enabled.

## Changing a native display mode

An explicitly authorized engine view can handle `SetDesktopSize` on
supported macOS and Windows capture providers by selecting an existing mode
with the requested pixel dimensions and reopening capture on the same
display. On success the RFB connection stays open and the viewer receives
the new dimensions. The underlying ScreenCaptureKit or DXGI capture resource
is replaced, not resized in place. Unsupported or ambiguous modes are
rejected; availability depends on the display, OS, and driver. Connection
continuity is covered by portable fixtures, not verified for every physical
configuration. See [native mode changes](DISPLAY-MODES.md#mode-changes-without-disconnecting).
