# Touch and pen input

go-desktop treats a real touchscreen or stylus separately from a mouse. Existing
keyboard and text APIs are unchanged. Never infer native touch support from
successful mouse clicks.

## Model

- `desktop.PointerCapabilities` advertises the opened backend's touch contact
  limit, touch pressure, pen, pen pressure, pen tilt and hover independently.
  A zero limit means touch unavailable. Capabilities can change when the
  source changes. Windows availability is a native API candidate, not proof
  that Windows or the focused application accepted an event.
- `desktop.InputGeometry` is a token identifying the displayed source and
  mapping. Coordinates are capture pixels, not the viewer's local window or
  the machine's global coordinates. Generation and Revision are uint64 in Go
  and decimal strings in JSON. Refresh after a source/geometry change.
- A `desktop.TouchFrame` contains ordered changes for distinct contact IDs. An
  omitted live contact stays down. IDs are scoped to one controller's gesture.
  Up and Cancel end a contact at its last injected position; send Move first
  if needed. A backend that only exposes individual events serializes the
  changes, not an OS-atomic grouped frame.
- `desktop.PenEvent` carries a single tool with distinct Down/Move/Up/Cancel
  and Hover/Leave. Pressure is optional and normalized to 0..65535; tilt is
  optional and in degrees. Do not invent pressure from mouse events.
- On a native control release, disconnect or source closure the injector
  releases/destroys only its own injected contacts. Successful asynchronous
  sending does not confirm actual application delivery.

## Local SDK

Open with `godesktop.WithInput()` and inspect `Session.Capabilities`
before using advanced inputs. Obtain a fresh `Session.InputGeometry(ctx)` for
the displayed acquisition; use its token in `Session.Touch(ctx, f)` and
`Session.Pen(ctx, p)`. `ReleaseControl` clears active synthetic input. The
session does not silently map a touch to keyboard/mouse.

## Native Session

Request `FeatureTouch` and/or `FeaturePen` alongside exact or hybrid frames.
Only an authorized server with the corresponding native sink and reset
capability will negotiate each flag. A pure video-only Session does not yet
provide digitizer geometry. The host must use the sequence it actually
displayed, never a locally predicted frame number:

```go
frame, err := client.NextFrame(ctx)
if err != nil { return err }
// Render frame here.
info, err := client.Digitizer(ctx, frame.Sequence)
if err != nil { return err }
if info.Capabilities.MaxTouches < 2 { return desktop.ErrUnsupportedInput }
return client.Touch(ctx, desktop.TouchFrame{
    Geometry: info.Geometry,
    Contacts: []desktop.TouchContact{
        {ID: 1, Phase: desktop.ContactDown, Position: image.Pt(30, 40)},
        {ID: 2, Phase: desktop.ContactDown, Position: image.Pt(80, 40)},
    },
})
```

When `FeatureOutputSize` is negotiated, `Geometry.Size` is the original
remote desktop size, not the size of the transmitted picture. Convert each
touch/pen position from the displayed picture to those remote pixels before
sending it. Only changing the transmission size does not invalidate a
contact or its token. For a fixed, letterboxed viewport, `Geometry.Size`
and coordinates still refer to the transmitted picture, including the bars.

Continue sending per-contact Move then Up/Cancel frames. The server rejects
stale geometry, including a same-sized source replacement. Use
`Client.InputErrors` to observe asynchronous refusals. The host adapter
`SendTouch`/`SendPen` shares its existing bounded ordered input queue;
never discard a rejected transition on queue backpressure, and don't replay
blindly after an unknown result. Browser/WASM consumers use `nativeDigitizer`,
`sendTouchFrame` and `sendPenEvent` (typed in [go-desktop.d.ts](../../web/go-desktop.d.ts)).
The Web viewer can forward true digitizer events when Native Session input is
enabled and the peer supports them; mouse compatibility is a separate explicit
mode. A custom UI can use [`bindDesktopInput`](../../web/input.d.ts) to bind a
touch surface. View-only mode does not send pointer events. See the
[browser SDK guide](../../web/README.md) for configuration and limitations.

## Backends

| Backend | Native touch | Pen | Limit/notes |
| --- | --- | --- | --- |
| Windows x64/arm64, Windows 10 1809+ | Yes | Pressure, tilt, hover, barrel/eraser | User32 synthetic pointer devices, grouped contacts; up to 10 touches, one pen. Actual injection/application behavior depends on interactive desktop, permissions and OS. |
| Wayland Portal | If touchscreen access was explicitly granted | No | D-Bus NotifyTouchDown/Motion/Up; up to ten slots offered by SDK, compositor may limit further. No pressure or distinct cancel event; cancel releases a slot with TouchUp. |
| macOS, X11, direct wlroots | Not implemented | Not implemented | Return unsupported, not mouse emulation. |
| scrcpy v5.2 | Finger touch, pressure | No | `scrcpy.NewDigitizer(Control)` maps touch types onto real Android finger events. Call UpdateSession from video session metadata. Reset before intentional resize/close. An unexpected size/generation change with active contacts or uncertain transport failure closes the control connection and requires a fresh server session. Do not infer old remote state was released after transport failure. |
| Standard RFB/VNC | No native touch in the base protocol | No | Mouse-only compatibility remains a host policy, never advertised as native touch. |
