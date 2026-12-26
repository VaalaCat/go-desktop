# Target-scoped desktop sources

A desktop.Source represents an existing display or the native image of one window.
A TargetRef is an opaque provider-scoped incarnation, not an OS window handle, password,
authentication credential, or permission to switch to another surface.

- TargetDisplay selects a provider-enumerated display; input still uses the OS-global keyboard/pointer.
- TargetWindow selects native window pixels, never a desktop crop. Window-directed input is optional.
- TargetApp is an exact observed group of windows belonging to one application instance.
  It is not one flattened display. Open member windows separately. When membership changes, authorize
  the fresh group explicitly. Optional application-directed input has process scope, not independent
  keyboard focus for sibling windows.

Target.InputScope describes where input can be delivered; Target.Input describes available routes.
A successful posted event is not proof that an application applied it. Toolkits may reject synthetic
input, secure/inactive surfaces may be unavailable, and OS permissions matter. The SDK does not
create separate OS users or isolated desktop sessions.

## Local SDK

Discover and open through the same provider instance. The host explicitly opts into native input.

    p, err := godesktop.NativeProvider(ctx, godesktop.WithInput())
    if err != nil { return err }
    if inventory, ok := p.(desktop.TargetInventoryCloser); ok {
        defer inventory.CloseTargets()
    }
    windows, err := godesktop.Targets(ctx, p)
    if err != nil { return err }

    // selected = explicitly chosen entry from windows, not a guessed title
    s, err := godesktop.Open(ctx, godesktop.WithProvider(p),
        godesktop.WithTarget(selected.Ref), godesktop.WithInput())
    if err != nil { return err }
    defer s.Close()
    meta, err := s.CurrentTarget(ctx)
    if err != nil { return err }
    _ = meta // s.Snapshot, s.Screenshot and existing desktop interfaces remain.

Combine existing display and window targets using desktop.WithDisplayTargets(p).
Use desktop.GroupApplications(windows) for host-local app groupings.

On existing X11 sessions the target source requires XComposite 0.2+ and supported TrueColor
windows. It names the native off-screen pixmap, so another window covering it does not change
the target pixels. XDamage and bounded safety refreshes update immutable frames. Destroy/unmap
ends the old source; a replacement XID must be discovered and granted afresh.

X11 target input uses local, public XSendEvent, not XTEST, focus hacks, pointer warping or global
keymap mutation. It does not emulate hardware input in applications that reject synthetic events.
On native window resize, capture follows the new pixmap; ordinary coordinate-based target input is refused until
reopening because classic pointer/key messages do not name an observed geometry revision.

### Platform behavior

| Platform | Native window capture | Directed input |
| --- | --- | --- |
| Linux X11 | XComposite off-screen pixmap; damage events | Window-directed XSendEvent, where the application accepts it |
| macOS | ScreenCaptureKit desktop-independent window filter | App-level CGEventPostToPid through an explicitly granted application group; not independent between same-process windows |
| Windows | Windows.Graphics.Capture CreateForWindow; D3D11 surface leases | HWND-directed keyboard, mouse and text messages where accepted; no global SendInput |
| Linux Wayland | No universal independently controlled window provider | Compositor-approved Portal remains a desktop/session route, not a window-input guarantee |

Capture and directed input are separate capabilities, not OS isolation.
Verify input behavior with the actual application and desktop permissions.
Closing a target invalidates its identity; a geometry change does not reroute
input to a different window.

## Authenticated connection binding

Publish one fixed target per listener, or route authenticated identities using one host policy.
Reuse one router across protocols to share target control leases.

    p := desktop.WithDisplayTargets(nativeProvider)
    router, err := engine.NewTargetRouter(p, func(ctx context.Context,
        identity string, requested desktop.TargetRef) (engine.TargetGrant, error) {
        grant, ok := authorized[identity] // your authenticated host policy
        if !ok { return engine.TargetGrant{}, desktop.ErrTargetDenied }
        return grant, nil
    })
    if err != nil { return err }

Use router.TargetsAuthenticated(ctx, identity) after authentication to enumerate only the granted
display/window or exact App group's current children. A group requires selection of a specific
child. The router rejects different windows, expired group membership and implicit display fallback.

Native Session relies on genuinely host-authenticated transport (e.g. an SSH channel); TrustedStream
does not perform user authentication by itself.

    return session.ServeAuthenticatedTarget(ctx, authenticatedConn, router,
        verifiedIdentity, selectedChildOrEmpty,
        session.ServerConfig{TrustedStream: true, AllowInput: true})

Standard VNCAuth has no username; distinct non-equivalent VNC passwords identify accounts on the
same listener. It is legacy authentication and requires an encrypted, authenticated outer transport.

    server, err := rfb.NewTargetServer(router, rfb.ServerConfig{},
        []rfb.VNCPrincipal{
            {Identity: "alice", Password: passwordA},
            {Identity: "bob", Password: passwordB},
        })
    if err != nil { return err }
    // server.ServeConn(ctx, conn) for each accepted connection.

RDP's existing TLS/NLA and Authorize callback remain the authority. Provide ServerConfig.Targets
instead of Open to route an already approved connection:

    cfg := server.ServerConfig{
        TLSConfig: tlsConfig, Authorize: verifyCredentials, AllowInput: true,
        Targets: &server.TargetRouting{
            Connector: router,
            Principal: func(ctx context.Context, ci *server.ConnInfo) (string, desktop.TargetRef, error) {
                // Called after Authorize. Use the host's verified identity.
                return ci.User, desktop.TargetRef{}, nil
            },
        },
    }

This forwards the selected native image using normal Native Session/RFB/RDP graphics.
It does not require Microsoft RemoteApp. If the client is an embedding application,
it can render each target in its own local window. For a standard RemoteApp viewer,
use the separate RAIL adapter below.

A target binding does not implicitly expose system clipboard, accessibility trees, file transfer,
unrelated targets or display mutation. The system clipboard stays native and shared; the host can
authorize that capability separately rather than inventing a per-app virtual clipboard.

## Standard classic RDP RemoteApp (RAIL)

To publish a single already-authorized window as a real RemoteApp window in a
stock viewer, set the optional `server.ServerConfig.RemoteApp` alongside the
normal authenticated `Targets` policy:

```go
cfg.RemoteApp = &server.RemoteAppConfig{Alias: "||editor"}
```

For example, stock FreeRDP 3.15, using a certificate fingerprint obtained from
your trusted server configuration:

```sh
xfreerdp3 /v:HOST:PORT /u:USER /sec:tls /cert:fingerprint:sha256:FINGERPRINT \
  '/app:program:||editor,hidef:off' -gfx
```

This is actual classic Remote Programs Virtual Channel Extension
([MS-RDPERP](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-rdperp/485e6f6d-2401-4a9c-9330-46454f0c5aba)),
not a normal RDP desktop whose capture happens to be window-sized: the protocol
negotiates the `rail` static virtual channel and Window List capability, sends
RAIL handshake/execute result and Windowing Alternate Secondary Drawing Orders,
and the stock client creates a standalone native window. Classic RAIL uses
ordinary RDP backing-store bitmap updates for the window pixels. No fallback to
full desktop is permitted. Credentials and the target policy still decide
which window is authorized before any view is exposed. The alias is an exact
published name, never a shell command, executable path or unrestricted launch.

Scope: one fixed-size live Window per connection, with authorized native input.
A resize of the actual source requires reconnection. Session close does not
close the host application. Native host window move/resize, dynamic multiple
child windows, icons/taskbar/IME shell integration, Enhanced RemoteApp GFX,
stock Microsoft client interoperability are not implemented by this adapter. Clipboard/file/desktop management extensions
remain separately authorized and unavailable on this target route. The
`protocol/rdp/rail` package exposes wire primitives, but the server does not
advertise Enhanced RemoteApp.

The matching pure-Go client is intentionally a separate window API, not a raw
RDP framebuffer shortcut:

```go
app, err := client.ConnectRemoteApp(ctx, stream, client.ClientConfig{
    CertificateFingerprint: verifiedSHA256,
    Username: "user", Password: "password",
}, "||editor")
if err != nil { return err }
defer app.Close()
wf, err := app.ReadFrame(time.Second)
if err != nil { return err }
return app.SendInput(wf.Window.ID, desktop.Event{
    Kind: desktop.Pointer, Position: image.Pt(100, 100), Buttons: 1,
})
```

The client negotiates and parses standard classic RAIL over the existing
TLS/CredSSP and caller-owned transport. It returns immutable cropped window
frames plus connection-local RAIL metadata; the internal desktop backing store
is not returned. Unsupported drawing-order shapes, multiple live windows,
unaccepted aliases, Enhanced GFX, unexpected desktop mode and unrequested
clipboard/redirection are rejected rather than silently falling back. The client accepts rectangular, visible single-window orders. Do not assume
compatibility with Microsoft Remote Desktop Services or other RAIL servers.
