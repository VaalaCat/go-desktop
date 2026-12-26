# Independent cursor

The optional desktop.CursorSource provides cursor shape, hot spot, capture
pixel position, visibility and shape ID. Cursor-only metadata updates neither
copy nor invalidate the framebuffer. A provider must not publish a second
cursor when it already composites the pointer into the frame.

Independent cursor metadata is available with supported Windows and macOS
capture paths and with XFixes on X11. Wayland Direct screencopy can embed
the cursor in the frame but does not expose independent metadata. Portal
can provide separate metadata when the compositor offers it.

RFB supports RichCursor and PointerPos when negotiated, including the standard
1-bit mask for RichCursor. Native Session carries independent RGBA metadata.
Consumers must map it to their display scaling/rotation and maintain frame
and cursor ownership separately. See the [platform matrix](../capabilities.md).
