# Clipboard

Clipboard is an explicit permission on the local provider and protocol
server. Use desktop clipboard capabilities for UTF-8 text and PNG. Never
silently replace unrepresentable content or read a private clipboard during
diagnostics without consent.

- Native Session: negotiated text/PNG; optional authorized file clipboard
  hosts supply a file source and staged sink. Separate permission controls
  reading vs writing, and file operations are bounded.
- Standard RFB: classic CutText carries ISO-8859-1. Negotiated Extended
  Clipboard supports Unicode text and compatible DIB image representations.
  Classical CutText is never privately reinterpreted as UTF-8.
- RDP: optional CLIPRDR adapter supports negotiated formats and file content;
  check the actual peer. It is not an unrestricted filesystem share.

Clipboard changes are separate from frame updates. Callers own policy for
remote writes and must respect the active OS session, permissions, format and
size limits. Clipboard support on Wayland depends on the compositor/portal.
Enable only the formats both peers support; a peer that can exchange text may
not support images or files.

See [Session extensions](session.md) and [platform matrix](../capabilities.md).
