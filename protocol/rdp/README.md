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
Wayland Portal where you must omit it and use the system picker. The CLI
does not enable GFX or hardware AVC encoders; applications can configure
these through the Go SDK.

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
