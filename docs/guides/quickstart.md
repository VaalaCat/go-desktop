# Try the CLI and connect a viewer

Download the self-contained binary for your platform from
[GitHub Releases](https://github.com/VaalaCat/go-desktop/releases), or build
from the repository root with Go 1.27.4 or later:

```sh
bash scripts/build-release.sh
```

The build writes `dist/release/go-desktop` (`go-desktop.exe` on Windows) with
nine embedded Web assets, including the viewer component, Worker, input binding,
and WASM runtime. No Node.js or separate assets are needed. Use the binary's path
below if it is not on your `PATH`.

## Start with an interactive synthetic desktop

Run all three listeners on loopback for the demo:

```sh
go-desktop serve --synthetic \
  --http 127.0.0.1:6080 --vnc-listen 127.0.0.1:5900 --rdp-listen 127.0.0.1:3389
```

Open <http://127.0.0.1:6080>. The viewer connects automatically when no password
is set. Enable **Control** in the toolbar if needed to interact with the demo.
The synthetic desktop never captures your screen or uses system input or the
system clipboard. Press Ctrl+C to stop the server.

## Share a real desktop

Use an authorized graphical session. `go-desktop serve` defaults to the local
screen, all three protocols, and input and clipboard access where supported.
**It binds all IPv4 interfaces with no password unless configured otherwise.**
Start with a local, view-only session for your first native test:

```sh
go-desktop displays
go-desktop serve --view-only \
  --http 127.0.0.1:6080 --vnc-listen 127.0.0.1:5900 --rdp-listen 127.0.0.1:3389
```

Stop the synthetic server first if you want to reuse its ports. Use the
addresses printed at startup: when a default port is busy, the CLI tries an
available port on that same address. Even on loopback, other local processes
can reach a passwordless server. `--view-only` stops input and clipboard, not
access to the live screen. See [platform setup](getting-started.md#platform-setup)
for native permissions.

- If `displays` lists monitor IDs, use `--display` with one of those IDs or
  omit it to select the platform's default display.
- **Wayland Portal:** `displays` reports `selection_required: true`. Omit
  `--display` and approve the source in the system picker after starting
  `serve`; a non-empty ID is rejected. Use `--backend portal` on both commands
  to select this backend explicitly.

## Connect with Web, VNC, or RDP

| Client | Default port | Connection |
|---|---|---|
| Web | `6080` | Open the Web URL printed at startup. The page uses Native Session by default. |
| VNC | `5900` | Open the host and port in a standard VNC viewer. |
| RDP | `3389` | Open the host and port in an RDP client. The application username defaults to `desktop`. Verify the certificate fingerprint printed at startup. |

**Clients** lists the external client addresses and the RDP TLS fingerprint.
Open **ⓘ Stream info** to see the actual encoding, FPS, bitrate in both
directions, and cumulative traffic. On narrow screens, look under **More**.

The page discovers its endpoints through `GET /api/info`. With the default
`--protocol all`, it uses `/session` plus the optional `/session/preview`
WebSocket. `--protocol vnc` (or `rfb`) uses `/vnc` instead and disables RDP.
`--protocol rdp` disables browser desktop access; add `--http=''` to turn off
Web entirely. An empty `--http`, `--vnc-listen`, or `--rdp-listen` disables that
listener, not the other listeners.

Set `--password` for Native Web login; the browser posts it to `/api/auth`
and receives a session cookie and token. VNC and RDP inherit that password
unless overridden with `--vnc-password` or `--rdp-password`. TCP VNC and RFB
WebSocket passwords are limited to eight bytes. To use a longer password for
Native Web without VNC, keep `--protocol all` and pass `--vnc-listen=''`;
`/vnc` is disabled if the inherited password is too long for VNC. To keep VNC,
set a separate short `--vnc-password`. If RDP also uses the shared password,
its limit is 128 UTF-8 bytes. See [CLI configuration](cli-configuration.md)
for the complete password rules.

For remote access, use a restricted authenticated tunnel or a trusted TLS
certificate (`--tls-cert` and `--tls-key`) for HTTPS/WSS and RDP. Raw VNC is
not encrypted by those flags. See the [VNC guide](vnc.md),
[RDP guide](../../protocol/rdp/README.md), and [security policy](../../SECURITY.md).

## Capture over stdio

Use Native Session over a local child process without opening a network port:

```sh
go-desktop capture-stdio --protocol session --out frame.png -- \
  go-desktop native-stdio --protocol session
```

`native-stdio` defaults to capture only. Stdout carries protocol bytes and
stderr carries diagnostics. On Portal, omit `--display` on the child and
approve the picker. For a remote child, use an authorized `ssh -T` command
that starts `native-stdio` in the intended graphical session and verify the
SSH host key.

See [CLI configuration](cli-configuration.md) for flags and configuration
sources, [browser embedding](../../web/README.md) for a custom
viewer, or the [Go SDK guide](getting-started.md) to capture without the CLI.
