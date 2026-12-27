# Protocols and hosts

Choose the protocol according to the remote peer and application, not its name
or a blanket performance claim.

| Package | Choose it for | Boundary |
|---|---|---|
| `protocol/session` | Both peers use go-desktop | Negotiated exact frames, hybrid/native video, explicit controls over a reliable ordered byte stream or optional separate reliable picture lane |
| `protocol/rfb` | An existing VNC viewer or server | Standard RFB encodings, cursor, desktop size and extension negotiation; not all viewers support every extension |
| `protocol/rdp/client`, `protocol/rdp/server` | RDP client/server integration | Separate module; TLS, explicit authorization, optional GFX codec factories |
| `protocol/scrcpy` | An existing scrcpy v5.2 server stream | Version-specific internal wire; Android control/video, caller owns ADB and server lifecycle |
| `protocol/rtsp`, `protocol/onvif` | Camera/media primitives | Independent modules; caller owns connection, discovery scope and credentials |
| `media/mpegts` | Mux encoded samples | Muxing, not a recording service or retention manager |

RFB and Session are independent implementations over `io.ReadWriteCloser`.
The stream must preserve byte order, support bidirectional I/O and unblock
on closure. RDP and RTSP paths requiring deadlines use a caller-owned
`net.Conn`. Stdio, bounded queues, and WebSocket adapters are available in
`transport/stdio`, `transport/queue`, and `transport/websocket`; no transport establishes application authorization by itself.

## Native Session

Session is the SDK's native protocol for its own peers, not RFB or RDP in
another envelope. It negotiates feature bits and payload bounds, supports
lossless frame updates and opt-in ordered video/ROI, and controls input,
clipboard, cursor and displays. Only negotiated features are used. File clipboard and semantic actions need
separate explicit host policies. The initial native wire identifier is GDS1.

See the [Session wire reference](../reference/session.md) for message framing
and extension authorization.

The built-in Web client uses Native Session by default. `GET /api/info`
advertises `/session` and the optional `/session/preview` lane. A protected
server authenticates Web clients through `POST /api/auth` before accepting
those sockets. Native Session also remains available over caller-owned stdio.
For a standard VNC peer, use TCP VNC or the `/vnc` WebSocket; RDP uses its own
TCP/TLS listener. `--protocol vnc` selects RFB in the built-in page.

## Standard compatibility

Read [keyboard and text input](../reference/INPUT.md), [desktop size](../reference/RFB-DESKTOP-SIZE.md)
and [clipboard](../reference/CLIPBOARD.md) before assuming another implementation
supports a particular feature. RDP AVC420/444 support uses explicit compatible
encoder/decoder factories. The optional protocol modules expose their own
package-level contracts; callers supply required credentials, transport and
renderer.

## Foreign hosts

The [browser SDK](../../web/README.md) includes a Web Component,
Worker-based Native Session rendering, and an injectable `DesktopTransport`
for applications that already own their connections. Low-level browser hosts
can register `onChange(handle, callback)` to schedule a feed/drain pump and
renderer updates without polling. WASI and Rust hosts expose bounded
feed/drain/step operations; respect partial consumption and do not retain
guest linear-memory pointers.
Native GPU handles cannot be serialized across arbitrary WASM or network
boundaries. Native renderers can instead use the Go native surface contract.

- [WASI ABI header](../../examples/wasi/abi.h)
- [Rust binding](../../bindings/rust/README.md)
- [Video host contract](../../codec/video)
- [WebCodecs adapter](../../codec/video/webcodec)
- [Protobuf schema](../../idl/schema) (optional domain metadata, not the frame wire)
