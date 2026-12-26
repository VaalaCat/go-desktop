# Changelog

## [Unreleased]

- Native desktop capture, input, cursor, clipboard, and display management with explicit permissions.
- Native Session and standard RFB/VNC clients and servers; optional RDP, RTSP, ONVIF, scrcpy, and accessibility modules.
- Lossless frame processing, optional hardware video, and native GPU surface leases.
- Go, JavaScript/WASM, WASI, and Rust interfaces, with optional Protocol Buffers metadata.
- A self-contained `go-desktop serve` binary serving Web, VNC, and RDP from the same desktop, with a mobile-friendly English Web viewer and an interactive synthetic demo. Native Session remains available over stdio.
- CGO-disabled builds, Android/iOS ARM64 client build isolation, and native Linux Wayland Direct and Portal backends.
- Selected-display mode changes that can preserve RFB and Native Session connections on supported backends.
- X11 Unicode input and clipboard support, and RDP TLS with an option to require CredSSP NLA.
- A persistent embedding example and a runnable one-shot screenshot example.

The Native Session protocol and foreign-host ABI start at version 1. See the
[capability matrix](docs/capabilities.md) for platform and integration support.
