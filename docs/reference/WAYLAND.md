# Wayland backends

On Linux, the SDK and CLI select a native backend from the session environment
and available protocols. On Wayland, automatic selection generally uses Portal
on GNOME and KDE, or probes Direct on other compositors for compatible capture
and control. To choose explicitly, use `WithBackend("wayland")` or
`WithBackend("portal")` in Go, or `--backend wayland` / `--backend portal` in the
CLI. A denial or capture failure does not silently change backends or fall
back to XWayland.

## Direct

The `backend/wayland` provider connects to the local Wayland socket. CPU
capture requires wlroots screencopy v2 and `wl_shm`; it enumerates existing
outputs and can use compositor damage to publish changes. By default the
compositor draws the pointer into the frame; screencopy does not provide an
independent cursor bitmap. `wayland.Options.HideCursor` omits the pointer.

Authorized input requires the virtual pointer and keyboard protocols and
loads `libxkbcommon` dynamically. Text can use a dedicated Unicode keymap
for otherwise unmapped characters; application behavior still varies. See
[Native input](INPUT.md#wayland). Clipboard is a separate opt-in and needs
compatible `ext` or `wlr` data-control support.

Where the compositor exposes `zwlr_output_manager_v1`, `DisplayModes` lists
existing display modes and `SetDisplayMode` applies one when authorized.
Use `WithResize()` on the root SDK or `wayland.Options.AllowDisplayModeChange`
on the provider. This does not add a size-based resizer or create an output.
See [Native display modes](DISPLAY-MODES.md).

### GPU surfaces

Select a compatible DRM render node with `WithRenderNode(path)`,
`wayland.Options.DMABufRenderNode`, or `native-stdio --dmabuf-render-node`. This opts into
screencopy v3 with the Linux DMA-BUF protocol and a GBM allocation on that
node. The compositor and driver must support a compatible format and modifier.
On failure the backend returns an error rather than switching to SHM.

A native frame lease exposes local DMA-BUF plane descriptors. Hold the
lease until the consumer's GPU work finishes and respect the descriptor's
orientation, pitch, and offsets. Consumers that keep all available leases
can stall capture. A CPU snapshot is a separate readback, not part of the
native rendering path.

## Portal

`backend/wayland/portal` uses D-Bus to request user/compositor consent through
ScreenCast or RemoteDesktop and uses PipeWire for capture. There is no
pre-consent monitor inventory: `ListDisplays` returns
`desktop.ErrDisplaySelectionRequired`. Open with no display ID or omit the
CLI's `--display` so the system can select the source.

```sh
go-desktop serve --protocol vnc --backend portal --view-only \
  --vnc-listen 127.0.0.1:5900 --http=''
go-desktop native-stdio --protocol session --backend portal --allow-input
```

The CLI's stdio stream must already be authenticated by the host. Input
and clipboard require the corresponding grants. Independent cursor metadata
is available only if the compositor offers it.

- `WithPortalRestoreTokenPath(path)` (CLI `native-stdio` only:
  `--portal-restore-token-path`) enables storage of a private restore token
  when the portal supports it. Tokens are replaced after use. An empty path
  disables persistence, and a clipboard-only RemoteDesktop session uses
  ordinary consent. The portal may require consent again.
- `WithManagedVirtualDisplay()` (`native-stdio --managed-virtual`) requests a virtual
  output when the portal advertises that source type. The compositor chooses
  its dimensions. Do not specify a display ID or dimensions; a virtual
  output is not a separate login or desktop session.

Portal capture publishes CPU frames; it does not expose a retained native
GPU surface lease or offer native display mode control. To send a different
image size, [scale the output](../guides/embedding.md#independent-output-sizes).

See the [ScreenCast](https://flatpak.github.io/xdg-desktop-portal/docs/doc-org.freedesktop.portal.ScreenCast.html)
and [RemoteDesktop](https://flatpak.github.io/xdg-desktop-portal/docs/doc-org.freedesktop.portal.RemoteDesktop.html)
portal specifications.
