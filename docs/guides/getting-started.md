# Make your first Go SDK call

Use Go 1.27.1 or later. In your application's Go module, add the SDK:

```sh
go get github.com/VaalaCat/go-desktop
```

The imported package is named `godesktop`. The SDK builds with `CGO_ENABLED=0`;
its desktop backends still need a graphical session, native libraries and
any permissions the platform requires. The SDK does not open a network listener.

## Take one screenshot

From an authorized graphical session, call `Screenshot`:

```go
img, err := godesktop.Screenshot(ctx)
if err != nil {
    return err
}
return png.Encode(output, img) // output is an io.Writer
```

`Screenshot` opens and closes its own capture session and returns an owned
`*image.NRGBA`. For a complete program that saves a PNG, see
[`examples/screenshot`](../../examples/screenshot/). From the repository root,
use Go 1.27.4 or later for the workspace and run:

```sh
go run ./examples/screenshot -out screenshot.png
```

To build the example from source without running it:

```sh
CGO_ENABLED=0 go build -o screenshot ./examples/screenshot
```

## Reuse a read-only session

Open once for repeated capture. `WaitFrame` blocks until a newer frame arrives
or its context is canceled; use each returned sequence number on the next call.

```go
capture, err := godesktop.Open(ctx)
if err != nil {
    return err
}
defer capture.Close()

var sequence uint64
for {
    frame, err := capture.WaitFrame(ctx, sequence)
    if err != nil {
        return err
    }
    sequence = frame.Sequence
    // Read or render this immutable frame.
}
```

Use `Capture` instead if you just need the latest frame without waiting for
an update. To share the same capture, use `Attach(false)` for another read-only
view and close each view when finished. See the [embedding guide](embedding.md)
for lifecycle and controller handoff.

## Enable input explicitly

Only open a session for control on a desktop you are authorized to operate.
`WithInput()` requests keyboard and pointer access; it does not grant OS
permission or authorize a remote peer. For example, this moves the pointer on
your test desktop without clicking:

```go
control, err := godesktop.Open(ctx, godesktop.WithInput())
if err != nil {
    return err
}
defer control.Close()

return control.Move(ctx, 40, 40)
```

Query `control.Capabilities(ctx)` for the rights available to this session.
Clipboard and display-mode changes are separate opt-ins. See the
[input reference](../reference/INPUT.md) for keyboard layout and text limits.

## Platform setup

- **macOS:** Run in a logged-in graphical session. Grant **Screen Recording**
  (called **Screen & System Audio Recording** on newer macOS versions) to the
  app that runs the SDK. For input, also grant **Accessibility** under
  **Privacy & Security**. If capture is denied, check which app or terminal
  received the grant, then quit and reopen it before retrying.
- **Windows:** Run on the intended interactive user's desktop, not from
  Session 0 or the lock/UAC secure desktop. Ordinary screen capture uses DXGI
  Desktop Duplication where available and can use the GDI compatibility path.
  If capture fails after a desktop, session or display change, return to an
  unlocked desktop with an active display and reopen capture. Strict native GPU
  capture requires DXGI and does not fall back to GDI. If input fails only in an
  elevated app, check Windows integrity-level restrictions (UIPI).
- **Linux X11:** Use the session's `DISPLAY` and authorized X credentials
  (for example `XAUTHORITY` where needed). If connecting fails, check that you
  are running as the intended desktop user with access to that X server.
  Input requires XTEST. The SDK leaves the keymap unchanged by default, so
  unmapped Unicode text can fail. On a trusted X server,
  `WithX11TemporaryTextKeymap()` with `WithInput()` allows temporary keycode mapping.
- **Linux Wayland Direct:** Run in the compositor's graphical session with
  `WAYLAND_DISPLAY` and `XDG_RUNTIME_DIR`. The compositor must expose and allow
  the wlroots screencopy protocol; input also needs the virtual pointer and
  keyboard protocols. `WithBackend("wayland")` selects Direct explicitly. If
  those protocols are not available, use Portal if supported by the compositor.
- **Linux Wayland Portal:** The desktop needs a working XDG Desktop Portal,
  its compositor backend, a session D-Bus and PipeWire. Approve the system
  screen picker; input additionally needs a RemoteDesktop grant. Do not pass
  `WithDisplay(...)`: `Displays` cannot list pre-consent monitor IDs, and the
  user must select the source in the picker. Use `WithBackend("portal")` to
  select this path explicitly. If the prompt is dismissed, open again and
  grant consent; the SDK does not fall back to X11 after denial.

See the [capability matrix](../capabilities.md) to choose a backend, or the
[CLI quickstart](quickstart.md) to try a browser or remote desktop client.
