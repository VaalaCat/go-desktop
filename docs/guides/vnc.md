# VNC quickstart (standalone CLI)

## Connect locally

Run the server in an authorized graphical session. To serve only raw VNC on
loopback without granting remote input or clipboard access:

```sh
go-desktop serve --protocol vnc --vnc-listen 127.0.0.1:5900 --http='' --view-only
```

Connect a standard VNC viewer to the printed host and port, or capture a PNG
using the same executable:

```sh
go-desktop capture --addr 127.0.0.1:5900 --out frame.png
```

Omit `--view-only` to request input and clipboard. Grant OS permissions as
needed; see the [platform guide](getting-started.md#platform-setup). Add
`--synthetic` to try the interactive demo without using the real screen,
keyboard, or system clipboard. `native-stdio` is separately capture-only by
default and runs on a caller-owned stream without any listener.

## Require a password and restrict remote access

`serve` binds to `0.0.0.0` by default. A passwordless listener admits anyone
who can reach it, including other local processes if bound to loopback. Set
`--password` or `--vnc-password` to require VNCAuth. It accepts 1–8 bytes
without NUL, CR, or LF; printable ASCII is best for compatibility. VNCAuth
neither encrypts traffic nor authenticates the server. Use a restricted
network or an authenticated encrypted tunnel instead of publishing raw VNC.

For example, start a password-protected listener on loopback on the remote
host (set `VNC_PASSWORD` to your own secret):

```sh
go-desktop serve --protocol vnc --vnc-listen 127.0.0.1:5900 --http='' \
  --vnc-password "$VNC_PASSWORD"
```

Then forward the port from the client and connect to `127.0.0.1:15900`:

```sh
ssh -N -L 15900:127.0.0.1:5900 user@remote-host
```

The separate `capture` command supports `--password-file` and environment or
JSON settings; see [CLI configuration](cli-configuration.md). Go SDK callers
explicitly set `rfb.ServerConfig.VNCPassword` or `AllowNone` in their own host.

## Serve WebSocket with HTTPS

Use the self-contained release binary. `--protocol vnc` switches the browser
from the default Native Session to the `/vnc` WebSocket. The same VNC password
applies to TCP and `/vnc`. This example disables raw TCP VNC:

```sh
go-desktop serve --protocol vnc --vnc-listen='' --http 127.0.0.1:6080 \
  --tls-cert cert.pem --tls-key key.pem --vnc-password "$VNC_PASSWORD"
```

Open `https://127.0.0.1:6080` with a certificate trusted by the browser and
valid for that address. WebSocket origin checks still apply. If a raw VNC
listener is enabled, these TLS flags do not encrypt it. For separate viewer
assets or authentication behavior, see the [browser guide](../../web/README.md).

## Embed a remote RFB desktop as a source

A connected CPU RFB client can be wrapped with `rfb.NewSource(client)`. Run
`source.Run(ctx)` on its own goroutine; it owns the client and must be its only
reader. The adapter implements `desktop.Source` and `desktop.PixelSource`.
Encoders and relays should use `desktop.ReadPixels(ctx, source)` (or
`desktop.WaitNextPixels`) to get an immutable row view and its matching
notification. It is safe to retain prior frames; the protocol decoder may
reuse its own framebuffer immediately.

For a contiguous image, use `source.Snapshot(ctx)` or
`PixelFrame.Materialize()`. To edit the pixels, use `frame.ClonePixels` to
create an independent copy.
