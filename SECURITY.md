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
- Use `--password` (or protocol-specific passwords) to require authentication,
  `--view-only` to disable input and clipboard, and bind the active listeners
  to `127.0.0.1` or disable unneeded listeners. Loopback is not authentication:
  other local processes can connect. Use a firewall or authenticated encrypted
  tunnel to restrict remote access.
- VNCAuth is legacy challenge-response authentication with an eight-byte
  password limit. It does not encrypt traffic or authenticate the server.
  Set `--tls-cert` and `--tls-key` for HTTPS/WSS and a persistent RDP identity.
  RDP uses TLS even without those flags, with an ephemeral certificate instead.
  Verify the server certificate. Raw VNC remains plaintext; tunnel it rather
  than exposing it directly. RDP `--rdp-security auto` permits TLS fallback;
  select `--rdp-security nla` with a password to require NLA.
- Only use Native Session trusted streams inside an already authenticated and
  authorized transport. Display changes, virtual output management and
  semantic/file capabilities require separate authorization.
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
