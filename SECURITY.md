# Security

## Trust model

go-desktop captures and can control sensitive graphical sessions. The
embedding application owns identity, authentication, authorization,
transport protection and peer admission. Native permissions are not
application authorization.

- The root Go SDK and `native-stdio` are read-only by default. In contrast,
  `go-desktop serve` shares the local desktop on Web, VNC and RDP, listening
  on `0.0.0.0` without a password and requesting input and clipboard access
  where the OS allows it. Anyone who can reach a passwordless listener can
  connect. Do not expose these defaults to untrusted networks.
- Set passwords for all active protocols, use `--view-only` to disable input
  and clipboard, and bind to `127.0.0.1` or disable unneeded listeners. Loopback
  is not authentication: other local processes can connect. Use a firewall
  or authenticated encrypted tunnel to restrict remote access.
- Native Web uses `POST /api/auth` to issue an HttpOnly session cookie and a
  token. When a password is configured, both `/session` and `/session/preview`
  require a valid cookie or token. `GET /api/info` exposes connection metadata,
  not credentials. Treat Web tokens as secrets; do not log token-bearing URLs.
  Use HTTPS/WSS for remote sign-in and streaming. TCP VNC and `/vnc` use VNCAuth
  when their password is set, not the Native Web cookie.
- VNCAuth is legacy challenge-response authentication with an eight-byte
  password limit. It does not encrypt traffic or authenticate the server.
  Native Web accepts a longer `--password`; disable TCP VNC or configure a
  separate short `--vnc-password` rather than weakening the Web password.
  An empty protocol override can leave VNC or RDP passwordless; see the
  [CLI password rules](docs/guides/cli-configuration.md#passwords-and-web-endpoints).
  Set `--tls-cert` and `--tls-key` for HTTPS/WSS and a persistent RDP identity.
  RDP uses TLS even without those flags, with an ephemeral certificate instead.
  Verify the server certificate. Raw VNC remains plaintext; tunnel it rather
  than exposing it directly. RDP `--rdp-security auto` permits TLS fallback;
  select `--rdp-security nla` with a password to require NLA.
- Only use Native Session trusted streams inside an already authenticated and
  authorized transport. A custom browser `DesktopTransport` does not add
  authentication; authorize the connection before handing it to the
  [browser SDK](web/README.md#bring-your-own-transport). Display changes,
  virtual output management and semantic/file capabilities require separate
  authorization.
- Untrusted frames, media, clipboard and protocol data must remain bounded.
  Do not automatically open transferred files, execute clipboard content,
  or treat remote semantics as permission to act.
- Do not bypass OS protections, secure-desktop restrictions, driver signing,
  or permission dialogs.

## Reporting a vulnerability

Use [GitHub Private Vulnerability Reporting](https://github.com/VaalaCat/go-desktop/security/advisories/new)
to contact the maintainers. Do not post vulnerability details in public
issues or pull requests. Do not include private screenshots, credentials,
clipboard contents or other data from a real desktop.

A useful report includes affected source revision/module, OS/architecture,
expected behavior, a minimal non-sensitive reproduction, impact and any
mitigation. Mark whether it was reproduced on actual hardware or a fixture.
Do not test on systems without explicit authorization.

## Supported versions

Report issues against the latest tagged version where possible. Older versions
and development snapshots are not maintained as separate security branches.
