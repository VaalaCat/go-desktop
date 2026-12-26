# Architecture

go-desktop has intentionally narrow layers. OS access, capture state,
target identity, frame ownership, compression, wire protocols and application rendering have
separate contracts. A consumer may import an independent protocol without
importing desktop backends or a product-level GUI.

| Package or directory | Responsibility |
|---|---|
| Root `godesktop` | Application facade; explicit session options |
| `desktop`, `desktop/engine` | Domain contracts, provider capabilities, authenticated target routing, shared capture, control ownership |
| `frame` | Immutable pixels, damage, verified motion, snapshot and native surface leases |
| `backend/{darwin,windows,x11,wayland,wayland/portal,memory}` | Platform-specific implementations and a synthetic memory source; desktop-native code excluded from mobile clients |
| `transport/{stdio,queue,websocket}` | Independent byte-stream adapters and backpressure |
| `codec/lossless` | Lossless rectangle prediction, compression and exact copy/repair |
| `codec/h264`, `codec/video` | Encoded video contracts, timing and leases |
| `protocol/session`, `protocol/rfb` | Native protocol and independent standard RFB client/server |
| `protocol/{rdp,rtsp,onvif,scrcpy}` | Optional protocol adapters; RDP includes explicit classic RAIL server/client |
| `codec/h264/hwcodec`, `codec/video/hwcodec` | Optional platform hardware codec modules |
| `codec/video/webcodec` | Optional WebCodecs browser adapter |
| `accessibility`, `accessibility/sessionbridge` | Independent accessibility module and optional protocol bridge |
| `media`, `media/mpegts` | Encoded sample domain and optional muxer |
| `idl/schema`, `idl/pb` | Optional versioned schema and generated metadata |
| `bindings/rust`, `protocol/{rfb,session}/host` | Foreign host contracts; no renderer |
| `cmd`, `examples`, `scripts` | Runnable example hosts, diagnostics and integration components |

## Design invariants

- One persistent capture can serve multiple independent views; control is
  explicitly leased. Unrelated connections do not share their protocol
  baselines. The view does not own capture lifetime.
- A target reference names a provider-scoped live incarnation, never an authorization
  credential or a native window handle. A host grants an authenticated connection an
  exact display, window or app group. A router owns target-scoped control leases; the
  capture provider reports actual capture/input capabilities independently. No silent
  global input fallback or unrelated target selection.
- RFB and RDP map shared frame operations to their standard wire forms. RAIL is a
  distinct optional RDP adapter, not a new capture engine. Native Session uses one
  canonical extensible exact-frame representation, not pre-release compatibility modes.
- Damage/copy hints must be validated against an exact baseline. Lossy
  video is not an exact reconstruction reference. Fallback and repair
  preserve the exact frame invariant.
- GPU leases own native resources for their documented lifetime.
  CPU readback is explicit; a GPU-to-GPU copy is not CPU readback, but neither
  is it a zero-copy guarantee.
- Network protocol negotiation, bounds, cancellation and backpressure are
  protocol-owned. Authentication and transport provisioning remain host-owned.
- New features use domain-specific types and optional capability interfaces
  rather than a global catch-all common package. Optional modules cannot
  silently change root dependency or permission policy.
- Session wire v1, WASI ABI v1 and optional schema v1 are independently versioned. Compatibility-sensitive changes after the first release require explicit version negotiation and peer tests.

## Scope

Not a remote access product, OS session-isolation system, driver installer,
SSH or ADB launcher service, recording product, agent orchestration runtime,
renderer or identity store. A virtual display is not an isolated desktop. Network Vector Rendering is a future extension, not a capture requirement.

See [native Session wire](../reference/session.md) and the [embedding guide](../guides/embedding.md) for concrete lifetime and protocol examples.
