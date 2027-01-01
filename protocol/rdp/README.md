# go-desktop RDP adapter

Optional CGO-disabled RDP client/server adapter. It can serve a native desktop
or isolated synthetic source. It does not create an isolated Windows login
session, store OS account credentials or install a driver.

The unified CLI serves RDP alongside Web and VNC. Use `--protocol rdp` to
turn off VNC and the Web desktop stream, and `--http=''` to turn off Web
entirely. Go applications can use the RDP client and server packages directly.

## Local quick start

Choose one of these loopback-only commands:

```sh
# Interactive demo, without capturing the real desktop.
go-desktop serve --synthetic --protocol rdp --rdp-listen 127.0.0.1:3389 --http=''
# Native screen, without giving clients input or clipboard access.
go-desktop serve --protocol rdp --rdp-listen 127.0.0.1:3389 --http='' --view-only
```

Connect to the address printed at startup. The default RDP listener, if you
omit `--rdp-listen`, is `0.0.0.0:3389`; without a password, anyone who can
reach it can connect. The server prints its TLS certificate fingerprint.
Verify it from a trusted channel before connecting.

The native mode requests input and clipboard by default, subject to OS
permissions and provider support; `--view-only` disables both. Select a
monitor with an ID from `go-desktop displays` using `--display`, except on
Wayland Portal where you must omit it and use the system picker. The server negotiates standard GFX automatically with capable clients.
The Go client also offers GFX by default, with legacy bitmap fallback
(`ClientConfig.DisableGFX` forces legacy). The default graphics policy keeps structured text and UI updates
lossless and uses Progressive for costly continuous-image tiles, restoring
stationary approximate tiles without waiting for the rest of the desktop.
The standalone RDP command can force exact Planar with
`--lossless-gfx`.

With suitable `ServerConfig.AVC420Encoder` and/or
`AVC444Encoder` factories, the server negotiates standard AVC and uses
region masks inside GFX to compose changing image areas with exact
text/solid/copy updates in the same logical frame. The coded AVC picture
currently has full surface dimensions; the peer paints only the specified
regions. A negotiated decoder is required. Encoder failure falls back to
exact Planar; static approximate tiles are refined, and copy operations
never sample approximate client pixels. `FullVideo` explicitly requests
whole-picture AVC instead. Factory providers must respect the RDP full-range
BT.709 and packed AVC444 sample conventions; no production FFmpeg or hardware
provider dependency is imposed on the protocol module. The helper
`server.AVC420FromYCbCr` explicitly converts BGRA to full-range BT.709 4:2:0
before calling a sample-preserving planar encoder.

The combined `go-desktop serve` command defaults to `--rdp-video auto`:
it first probes the local hardware using private synthetic range samples and
two ordered encoded pictures. If the probe passes, negotiated AVC420
compresses continuous areas while text stays exact. `--rdp-video avc444`
also offers dual-view AVC444/v2; this costs two encoded pictures, so it is
not the default for photographic regions. `--rdp-video off` retains
Progressive/Planar. Failed probes retain Progressive/Planar; individual
negotiated encoder failures revert to exact Planar without breaking the
session. The probe is a guard, not a certification of every GPU/driver or
resolution. No FFmpeg binary is used by the running server.

GFX flow control uses acknowledged decoded pictures, the peer-reported
queue depth, and an outstanding-byte cap. Small updates can occupy additional
credits on a high-delay path, whereas costly frames wait for delivery and
the server then samples the latest capture. A missing-ACK peer receives
bounded liveness probes rather than unlimited queued frames. These policies
are independent of the host's transport.

## Optional password and persistent TLS identity

Generate a certificate and private key for the host your RDP client will use:

```sh
go-desktop rdp-cert --host 127.0.0.1 --tls-cert rdp-cert.pem --tls-key rdp-key.pem
```

The command does not overwrite files. It prints the SHA-256 fingerprint of
its self-signed 30-day certificate; protect the key (Unix mode `0600`; on
Windows use a user-only ACL-protected directory). You can also supply a
trusted certificate whose SAN matches the address clients use. If you omit both `--tls-cert` and
`--tls-key`, RDP generates a new ephemeral TLS identity at each start. TLS cannot be disabled.

Choose a strong, unique password (1–128 UTF-8 bytes without NUL, CR, or LF).
For example, set `RDP_PASSWORD` in your shell and pass it explicitly:

```sh
go-desktop serve --protocol rdp --rdp-listen 127.0.0.1:3389 --http='' \
  --rdp-password "$RDP_PASSWORD" --username desktop \
  --tls-cert rdp-cert.pem --tls-key rdp-key.pem --rdp-security nla
```

The username defaults to `desktop`. This authenticates a CLI application
account, not an OS login. Without `--rdp-password`, RDP inherits `--password`.
Use a separate RDP password to avoid VNC's eight-byte limit. `serve` does not
read a password from
`GO_DESKTOP_*`, a password file, or JSON. Command-line arguments may be
visible to other processes. See [CLI configuration](../../docs/guides/cli-configuration.md).

## Remote access and compatibility

Prefer an authenticated, restricted tunnel to a listener bound to loopback
or limit the clients that can reach the listener through independent network
policy. This tool is not an Internet-facing identity or account service.

RDP negotiates TLS 1.2 or later. The default `--rdp-security auto` offers NLA
when a password is configured and allows TLS-only Client Info password
fallback. `--rdp-security tls` selects TLS-only security;
`--rdp-security nla` requires a password and refuses TLS-only fallback.
NLA accepts NTLMv2 with signing, sealing, 128-bit extended session security
and a verified message integrity check, then verifies the modern nonce-bound
TLS public-key exchange and the delegated account identity/password.
Kerberos, smartcards and OS/domain login are not provided. TLS certificate
verification remains mandatory at the client. The account verifier
retains only an account-specific NTLMv2 response key (and the CLI's
password digest for authorized delegation), not a reusable plaintext
password. These are still sensitive credential material. NTLMv2 is a
legacy protocol, not a replacement for a modern application identity
system; use independent restricted transport controls. Never weaken system-wide
security policies just to connect.

Real local TCP tests with the Go client verify NLA raw and SPNEGO-wrapped NTLMv2,
wrong NLA credentials, wrong TLS pin and required-NLA downgrade rejection.
The NTLM unit tests reject modified proofs/MICs, missing MIC, malformed
offsets, replayed authentication, replayed sealed messages and altered
ciphertext.

Real local TCP tests also verify valid credentials and pixels,
unauthenticated local ephemeral TLS, wrong credentials, wrong certificate pin,
and handshake timeout. A separate real FreeRDP 3.15.0 viewer test renders the exact synthetic
frame through required NLA and default negotiation, rejects wrong cert
pin, wrong secret and a TLS-only downgrade, and sends keyboard input
to an isolated native X11 GTK window through NLA. This establishes the
tested FreeRDP modes, not all stock Microsoft clients, OS input/clipboard
paths, or arbitrary FreeRDP versions/configurations.

The unified server allows up to eight concurrent RDP viewers, including
connections performing negotiation. The default initial negotiation timeout
is 15 seconds and the maximum connection lifetime is one hour. An embedding
application can choose other limits and supply its own authentication policy.

## Verify locally

From the RDP module directory:

```sh
CGO_ENABLED=0 go test -v ./cli
CGO_ENABLED=0 go test ./...
```

The CLI command tests execute actual protocol entry points over TCP. Synthetic
frame tests do not establish physical native capture, input or clipboard
success. See also the [security model](../../SECURITY.md) and
[embedding guide](../../docs/guides/embedding.md).
