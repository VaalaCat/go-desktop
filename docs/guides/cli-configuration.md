# CLI configuration

`go-desktop serve` takes Cobra flags. Unlike the other CLI tools below, it
**does not** read `GO_DESKTOP_*` or a JSON config file. Run
`go-desktop serve --help` for the full list.

## Configure `serve`

| Flag | Default and behavior |
| --- | --- |
| `--protocol` | `all`; `vnc` (or `rfb`) disables RDP, and `rdp` disables VNC and the Web desktop stream. |
| `--http` | `0.0.0.0:6080`; empty disables the Web listener. |
| `--vnc-listen` | `0.0.0.0:5900`; empty disables raw TCP VNC, not Web. |
| `--rdp-listen` | `0.0.0.0:3389`; empty disables RDP. |
| `--password` | Empty; shared password for VNC/Web and RDP. |
| `--vnc-password`, `--rdp-password` | Override the shared password for each protocol. Web uses the VNC password. An explicit empty override leaves that protocol passwordless. |
| `--username` | `desktop`; RDP application account, not an OS login. |
| `--view-only` | Off; set it to disable input and clipboard for all served protocols. |
| `--tls-cert`, `--tls-key` | Supply both to enable HTTPS/WSS and set the RDP TLS identity. RDP generates an ephemeral certificate if none is supplied. Raw VNC remains plaintext. |
| `--rdp-security` | `auto`; allows TLS fallback. `tls` uses TLS-only security; `nla` requires NLA and a password. |
| `--backend`, `--display` | `auto` and the platform's default display. With [Wayland Portal](../reference/WAYLAND.md#portal), omit `--display` and use the picker. |
| `--synthetic` | Off; use an isolated interactive canvas instead of the real desktop. `--width` and `--height` default to `1280` and `720` and apply only to synthetic mode. |
| `--fps` | `30`; permitted range is greater than zero and at most 120. |
| `--web-dir` | Empty; use the embedded Web viewer in a release binary or specify a matching built asset directory. |

Use `--protocol rdp --http=''` for RDP without the Web listener, or
`--protocol vnc --vnc-listen=''` for Web without the raw VNC listener. At least
one listener must be enabled. When a default port is occupied, the server
chooses an available port on the same address. Use its printed addresses.

A passwordless listener is accessible to anyone who can reach it, even in
view-only mode. Bind to `127.0.0.1` for local use. Use a restricted network or
an authenticated encrypted tunnel for remote access. See the
[security policy](../../SECURITY.md) for how to restrict access.

VNC/Web passwords must be 1–8 bytes without NUL, CR, or LF; RDP accepts
1–128 UTF-8 bytes without NUL, CR, or LF. Use a longer unique `--rdp-password`
if serving both. Command-line passwords can be visible to process inspection
or shell history. Do not commit credentials.

## Configure capture, stdio, and diagnostic tools

Run `go-desktop <command> --help` for supported options. These commands use
**flags > environment variables > JSON file > defaults**. Use `--config FILE`
or `GO_DESKTOP_CONFIG=FILE`; no config file is discovered automatically.
A flag maps to a JSON key with the same name and an environment variable
with `GO_DESKTOP_`, uppercasing, and underscores in place of hyphens.
For example, `--addr` > `GO_DESKTOP_ADDR` > JSON `"addr"`.

Save a capture configuration as `capture.json`:

```json
{"protocol": "vnc", "addr": "127.0.0.1:5900", "out": "frame.png"}
```

```sh
go-desktop capture --config capture.json --out latest.png
```

Use a flat JSON object with scalar values. Unknown or duplicate keys, nested
objects, arrays, and null are rejected. Relative paths are resolved from the
working directory. Options following `capture-stdio --` belong to the child,
which also inherits the environment. Use command-local `--config` if the
parent and child need different files.

The RFB capture client supports `--password` or `--password-file`; a higher
configuration layer replaces either lower-layer form. The file must be a
private regular file, not a symlink, with a single password line (mode `0600`
or stricter on POSIX; use a user-only ACL on Windows). Stdio servers do not
accept RFB passwords; secure the caller-owned stream instead.

`native-stdio` defaults to capture-only. Use `--allow-input` or
`--allow-clipboard` only as authorized. `--portal-restore-token-path` lets
it store a private consent token on supporting portals. `native-stdio
--protocol session --video auto` skips unsupported optional clipboard, cursor,
and resize capabilities; requested input is not optional. The peer can
negotiate a picture latency target or output size where supported.

See the [quickstart](quickstart.md), [VNC guide](vnc.md), and
[RDP guide](../../protocol/rdp/README.md) for client-specific settings.
