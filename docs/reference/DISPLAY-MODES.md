# Native display mode management

`desktop.DisplayModeManager` is an optional provider interface. Use
`DisplayModes(ctx, displayID)` to list existing modes and
`SetDisplayMode(ctx, displayID, modeID)` to apply an enumerated mode. Listing
is read-only. IDs are opaque and can change with the display configuration;
refresh the list after mode changes or hotplug. This API never creates a new
mode or scales the transmitted image.

At the root SDK, `WithResize()` enables supported native changes; providers
have their own options. `desktop.Resizer` is a separate capability: it
requests an exact pixel size for the **selected capture**. A provider can
list and apply modes without exposing a size-based resize on its source.

| Backend | Display modes | Resize for the selected capture |
| --- | --- | --- |
| X11 | RandR; authorize with `x11.Options.AllowResize`. Mode changes are limited to a single unrotated active CRTC filling the root; cloned outputs need a common mode. Logical monitor rectangles are not independently resizable. | The native source can resize in place within those limits. |
| Wayland Direct | `zwlr_output_manager_v1` on compatible compositors; authorize changes with `wayland.Options.AllowDisplayModeChange`. | No size-based `desktop.Resizer` on the native capture. Use an enumerated mode ID instead. |
| Wayland Portal | Not supported. The compositor controls the selected source and any virtual display it creates. | Not supported. |
| macOS | Core Graphics; authorize with `darwin.Options.AllowResize`. Logical and backing-pixel dimensions can differ. SDK-created virtual displays do not support in-place mode changes. | The engine can reopen supported capture at an existing mode. |
| Windows | Windows display settings; authorize with `windows.Options.AllowResize`. No topology rearrangement or driver install. Driver-backed virtual displays can expose their own modes. | The engine can reopen supported capture at an existing mode. |

## Mode changes without disconnecting

With a supported macOS or Windows provider and explicit authorization, the
engine keeps its attached views while changing an existing mode on the
selected display. This is a capture reopen, not an in-place change to a
ScreenCaptureKit or DXGI resource. Changing a different display does not
reopen the selected capture. For size-based `Resize`, the engine matches an
existing pixel size, preferring a unique current-refresh match, then a
unique preferred mode; it rejects an unresolved tie.

During the change, frame reads wait and input is refused. The engine releases
its held synthetic input and replaces the capture only after confirming the
new dimensions on the same display. The first frame starts a new generation;
views must observe the new geometry before sending input. Existing native
leases retain their own lifetime. The engine will not fall back to a different
display if the selected identity disappears.

If applying a mode or reopening fails after the change starts, the engine
attempts to restore the prior mode and verify a capture of it. It reports the
failure even when restoration succeeds. If restoration also fails, readers
receive a terminal capture error; the caller can explicitly switch or open
a new session. This behavior has portable fixture coverage, not a guarantee
on every physical display, OS revision, or driver.

## Selection and output scaling

Use `(*godesktop.Session).Switch(ctx, desktop.Spec{DisplayID: id})` to select
another existing display instead of changing its mode. Use
`desktop.WatchDisplays` for a polled inventory; it reports changes and never
switches automatically. On X11, RandR monitor IDs may describe logical
rectangles within one root. Capture and cursor positions are local to the
chosen rectangle; the backend translates absolute input to the root and
never silently falls back to another output.

To change the delivered pixels without changing the physical mode, use an
[output viewport](../guides/embedding.md#independent-output-sizes). For VNC
client requests, see [RFB display resizing](RFB-DESKTOP-SIZE.md).
