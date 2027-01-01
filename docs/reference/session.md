# Native Session wire and host interface

Package: `github.com/VaalaCat/go-desktop/protocol/session`.

Session v1 is the native go-desktop protocol for two SDK peers, independent
from RFB and RDP. It uses a caller-provided, reliable, ordered, bidirectional
`io.ReadWriteCloser`; the host owns authentication, authorization, encryption
and connection provisioning. `TrustedStream` is an assertion of those
conditions, not an authentication handshake.

## Framing and negotiation

The 12-byte big-endian message header is: message kind (1 byte), reserved
zero (3 bytes), request identifier (4 bytes), payload length (4 bytes).
The 48-byte Hello payload is: ASCII `GDS1` (4 bytes), protocol version (4),
256-bit feature mask (32), maximum pixels (4), maximum message payload bytes
(4). All integers are big-endian. Peers use the low 64 bits of the mask,
send the high 192 bits as zero, and ignore the high 192 bits on receipt.
The receiver checks bounds before allocating. The version is 1. A nonmatching
payload length, signature or version is rejected.

The source of truth for kinds and feature bits is [wire.go](../../protocol/session/wire.go).
Negotiation enables only mutually available features. An extension is not
authorized merely because a peer requests it: servers explicitly control
input, clipboard, display changes, semantic inspection/actions, file
transfer and native virtual output management.

## Rendering and input

Use `NewServer(source, ServerConfig{TrustedStream: true})` and
`Connect(ctx, stream, ClientConfig{TrustedStream: true})` over independently
owned streams. Read only negotiated updates. The first picture request selects
one picture stream for the connection; another picture method for a different
stream returns `ErrUnsupported`, without affecting controls. `NextVisual`
uses the same stream as `NextFrame` when only lossless frames are negotiated.

`getFrame`, `getVideo`, and `getVisual` requests have empty bodies. The client
keeps two raw replies in flight by default, or up to eight if it negotiates
[extended picture credit](#picture-credit-and-controls). It consumes replies
in request order. The
server sends each picture before encoding the next against that baseline.
Video samples are ordered, optionally paired with exact surrounding regions.
Lossy pixels never become an exact reconstruction reference. The client
only decodes a picture when the caller consumes it; borrowed pixels remain
valid until the next call.

`Input`, `KeyPhysical`, and `TypeText` return after ordered writes, not after
remote execution. A connection shares 32 pending slots among all requests.
When they are full, sending waits for a reply to free a slot. Read remote
input refusals from `InputErrors`; an undrained queue of 32 failures closes
the connection on the next failure. Other controls still wait for replies.

The video format is capability-negotiated per connection. H.264 has a
specialized native path as well as the generic video provider. A decoder
refusing a codec, resolution or timely sample cannot be counted as success.
See [codec/video](../../codec/video) and the [platform matrix](../capabilities.md).

### Live resizing

`FeatureResize` is negotiated only when the client requests it and the server
sets `ServerConfig.AllowResize` on a source implementing `desktop.Resizer`.
`Client.ResizeDesktop` sends kind 39 with a four-byte payload: width and height
(two big-endian `u16` values). Both must be positive, and their product cannot
exceed the negotiated maximum pixels. A successful response is empty. If the
source refuses the resize, only that request fails; the session stays open.

Display enumeration, native mode selection and display switching continue to
use `ServerConfig.Displays` and `AllowDisplayManagement`, independently of
live resizing. A resizable engine view may forward to an in-place backend
resizer or reopen capture after applying a supported mode; see
[mode changes without disconnecting](DISPLAY-MODES.md#mode-changes-without-disconnecting).

### Picture credit and controls

- **Bit 38 — `FeatureExtendedPictureCredit`:** when a client requests more
  than two via `ClientConfig.PictureWindow` and both peers support the
  extension, the server accepts at most eight outstanding picture requests.
  `Client.PictureWindow()` reports the client's limit. Optional
  `PictureBytesTarget` tunes the refill limit between two and that configured
  maximum, based on the last four picture payloads after the initial frame.
  `SetPictureCredit(n)` can explicitly lower refill to as little as one;
  already-issued requests drain in order, and subsequent byte-budget samples
  may adjust the limit again. Credit does not require a separate picture lane.
- **Bit 39 — `FeatureOutputSize`:** available on sources exposing
  `desktop.OutputSizer` outside strict native-video-only mode.
  `Client.SetOutputSize` sends kind 40 with a percent
  byte (1–100) and two big-endian `u16` maximum dimensions (zero means no cap
  on that axis). This changes the transmitted presentation, not the remote
  display mode or the coordinate space of its digitizer.
- **Bit 40 — `FeaturePictureLatency`:** requires negotiated hybrid raster
  and server pacing. `Client.SetPictureLatency` sends kind 41 with a
  big-endian `u64` duration in nanoseconds (25 ms–2 s, or zero to disable).
  It requests a sender-side picture latency target, not a presentation deadline.

### Mixed raster damage

`ServerConfig.AllowJPEG` permits JPEG on an explicitly negotiated hybrid
connection. If `FeatureVisualRaster` is negotiated, only an explicitly
negotiated generic codec enables video; without one, `VideoCodec()` returns
an empty codec. Hybrid connections without JPEG can still negotiate the
implicit specialized H.264 path.

A visual update starts with its mode byte and three reserved zero bytes.
Mode 4 (`VisualRaster`) has a big-endian body: sequence (`u64`), desktop width
and height (`u16` each), and rectangle count (`u16`). Each rectangle contains
`x`, `y`, width and height (`u16` each), codec (`u8`: 1 JPEG, 2 PNG), byte length (`u32`), and that
many bytes of the selected image codec. Rectangles have sides of at most 1024 pixels. Small low-cost exact PNG rectangles can keep UI text clear alongside lossy JPEG motion. The
caller decodes them in order and overlays them on the last displayed picture.
They do not alter the exact frame or its checksum. On return to lossless,
`Reset` tells the caller to replace the displayed picture with the entire
reconstructed `Frame`, even when the repair is a delta on the wire. An idle
repair can have the same sequence as the last raster update.

Bit 50 (`FeatureRasterAfterVideo`) lets a hybrid sender transmit raster damage
immediately after full-frame video. It requires `FeatureVisualRaster` and a
negotiated video codec. Only request it if the viewer presents the video
before drawing the raster damage over it. Without this bit, the sender must
return to lossless before sending raster damage. A region video always
requires a lossless repair before raster damage, regardless of this bit.

## Optional extensions

- File clipboard: use explicit host-owned source/sink interfaces, stage and
  commit accepted files; no automatic disk path traversal or filesystem IO.
- Semantic operations: inspect scoped UI trees and invoke only authorized
  actions; opaque references have bounded lifetime and scope.
- Display and virtual output management: check runtime capability and the
  current output identity before switching or resizing.

See [files.go](../../protocol/session/files.go), [semantic.go](../../protocol/session/semantic.go)
and [virtual.go](../../protocol/session/virtual.go) for the authoritative API.

## Foreign-language bindings

The v1 WASI ABI uses `gd_` exports; see [abi.h](../../examples/wasi/abi.h).
JS exposes `GoDesktop`; see [go-desktop.d.ts](../../web/go-desktop.d.ts).
Browser hosts register `onChange(handle, callback)` to schedule a pump for
coalesced updates; pass `null` to unregister. Go embedders using
[`host.Session`](../../protocol/session/host/session.go) have the equivalent
`OnChange(func())`, which schedules an initial notification. These are local
host callbacks, not new wire messages. See the [browser SDK](../../web/README.md)
for its client-only WASM API.
The optional [Protobuf schemas](../../idl/schema/godesktop/v1) describe domain
metadata; they are not the core message framing.

### Exact temporal prediction

`FeatureTemporalANS` (feature bit 33) optionally enables frame rectangle
mode 11. The rectangle uses the acknowledged same-position exact previous
frame as its immutable reference. Its RGB residual is the modular difference
between current and previous channels, filtered with a reversible spatial
left + up - upper-left predictor and encoded with an entropy selector byte: 0 is the bounded three-plane
residual ANS format; 1 is a series of unsigned LEB128 zero/literal lengths
followed by the literal bytes for sparse second derivatives. Current pixels must be opaque. The expanded residual
must be between 2048 bytes and 1 MiB; normal exact rectangle codecs are
available whenever the predictor is not negotiated or not profitable.
Mode 11 is invalid in a full frame or a region repair. Clients and servers
can independently set `DisableTemporalANS`.

The previous-frame copy mode also supports multiple independent integer
motions per update, selected by bounded local candidate search and verified
against actual pixels. The existing negotiated anchor mode supports exact
source rectangles at different coordinates in the bounded retained full
image. A reference mismatch or a malformed residual never modifies the
committed decoder image.

`FeatureAnchorSpans` (feature bit 34) requires `FeatureFrameAnchor` and
enables frame rectangle mode 12. It is valid only on an exact delta with
the corresponding retained full anchor, never a full frame or repair.
The payload begins with the anchor sequence (canonical unsigned LEB128), followed
by a one-byte entropy selector (0 raw instruction stream, 1 zlib).
The rectangle is implicitly divided into bands of at most 24 rows; each
band is filled in horizontal order. A ULEB128 token encodes
`((width-1)<<2)|kind`: kind 0 carries BGRA literal rows, kind 1 carries
a ULEB128 source pixel offset into the anchor, kind 2 carries one BGRA
color, and kind 3 copies the same position from the preceding exact
frame. Source/destination bounds and complete stream consumption are
validated. The decoded rectangle is limited to 256 Ki pixels.
Hybrid sessions with retained exact negotiated use the same full-frame
anchor and spans for exact visuals and exact restoration. Speculative or
lossy pictures cannot advance the anchor; partial ROI encoding neither
uses nor retires it. A full exact refresh installs a new seed.
`DisableAnchorSpans` on either peer disables only this extension.

### Compact sparse runs

`FeatureSparseRuns` (feature bit 35) requires `FeatureFrameSparse` and
optionally enables frame rectangle mode 13, only for exact deltas. Clients
and servers independently opt out with `DisableSparseRuns`. The exact mask codec (mode 5) remains an independent encoding choice for
other sparse geometry; both have the same exact baseline semantics.

The zlib payload expands to two little-endian `u32` numbers (run bytes,
changed pixel count), the run stream, and exactly four BGRA bytes per
changed pixel, in increasing row-major position order. Each run starts with
an unsigned LEB128 token `(gap<<1)|multiple`. A zero low bit represents one
pixel; a one low bit is followed by unsigned LEB128 `(runLength-2)`. Gaps
are measured from the end of the preceding run (initially rectangle offset
zero). Clear pixels copy from the immutable acknowledged previous frame.
The rectangle is limited to 8 Mi pixels, changed count to one-sixteenth
of the rectangle, run bytes to five times changed count, and the decoded
count, positions, compressed checksum and input end are verified before
writing the candidate. This variant is aimed at broad sparse updates;
regular small/dense rectangles retain their existing codecs.

### Packed opaque BGR literals

Rectangle mode 14 is a core exact-frame representation consisting of
three bytes (B, G, R) per pixel in row-major order. It reconstructs alpha
as 255; the encoder must verify every source alpha byte before using it.
The payload length must be exactly width × height × 3. Nonopaque pixels
continue to use the original exact BGRA-capable codecs. A high-entropy
content probe can bypass speculative compression, but is not used to
decide pixel equality or opacity. This is a Native Session representation,
not an extension to standard RFB or RDP. Mode 16 compresses the same
packed BGR24 rows with one zlib stream; its compressed payload must
be smaller than the exact three-byte-per-pixel expansion. The decoder
checks expansion length, checksum and compressed input exhaustion before
publishing. The encoder can use it for opaque compressible regions
without feeding redundant alpha bytes to DEFLATE.

The allocating encoder methods return independent packets. For serialized callers
and transports, `FrameEncoder.EncodeInto` and `EncodeAgainstInto` reuse
caller-owned packet storage; it must not be overwritten until consumption
finishes. A failed encode may have modified scratch. The built-in exact
server reuses bounded packet storage only after a synchronous send.
The borrowed decoder stages bounded disjoint repairs and optionally verified
moves sharing one translation vector before committing to its existing
canvas. The immutable decoder contract is unchanged.

Small control replies use a bounded response queue independent of picture
production. The receiver continues executing ordered key, pointer and other
control operations even when outbound picture bytes block. The queue retains
at most one client pending-call window of small replies; it does not discard
acknowledgements or permit a partially written picture to be interrupted.
A single ordered byte stream still has head-of-line blocking for the replies
themselves and for large synchronous control payloads.

### Optional reliable picture lane

Feature bit 36 (`FeaturePictureLane`) indicates a second host-owned,
authenticated, reliable ordered duplex stream. It is offered only when the
client calls `ConnectLanes` with a non-nil Picture and a visual capability.
The server selects it only if `ServeLanes` also has a Picture and selects
a visual capability. Following the ordinary control hello exchange, both
lanes have the normal 12-byte framing with a bounded handshake limit. The
client sends message kind 6, id 0 and a fresh 16-byte nonce on Control and
then on Picture. The server verifies the identical nonce on both, replies
with kind 6/id 0/same nonce on Picture, and completes negotiation. This
prevents accidental cross-wiring; it is not an authentication mechanism.
The caller must authorize and pair both streams independently.

After binding, all requests remain on Control. Every response to getFrame,
getVideo and getVisual (answer or failure with the original request ID)
goes on Picture; all other responses and asynchronous clipboard/cursor
events stay on Control. The picture credit window, encoder and decoder
baseline order are unchanged. The client validates the originating lane for
each response. The server rejects unexpected bytes on Picture after
binding; loss of either bound stream ends the session and resets input.
Without mutual negotiation the unused stream closes and all traffic stays
on Control. Unknown, malformed or mismatched binding fails the handshake.

Separation removes application-level head-of-line blocking between picture
responses and small control responses, not the shared network's congestion
or downstream byte budget. It does not make exact deltas lossy. A transport
adapter can map the two streams to QUIC/WebTransport or independent reliable
streams, but neither this protocol nor the SDK owns the connection,
congestion controller, authentication or NAT traversal. The existing
single-stream SSH/stdin, WSS and raw reliable stream remain supported.

For one authorized peer, source capture and the encoder still have a single
picture worker. The direct Go SDK accepts `session.Lanes{Control: control,
Picture: picture}` on `ConnectLanes`, `Server.ServeLanes` and
`ServeAuthenticatedTargetLanes`; `Connect` / `ServeConn` keep the simple
single-stream API. The default WASM viewer and CLI use the single-stream path; event-driven
JS/WASM and WASI hosts may supply independent lanes through the additive
[host bindings](../guides/session-lanes.md#foreign-runtime-and-embedding).

### Optional raster preview lane

Feature bit 46 requires HybridVisual, VisualRaster and RetainedExact, plus an
authenticated host-supplied `PreviewLane`. Bit 37 is reserved for the older
v0.2.2 format; mixed-version peers use only the negotiated reliable channels.
PictureLane is optional.
Preview and the larger reliable credit window can be used together. A
session nonce is exchanged on Control even when there is no Picture lane.

With Preview, reliable visual replies prepend a monotonically increasing
reply ID (u64, starting at one) and source geometry generation (u64).
On receipt, the client sends a one-way `ackVisual` (kind 7, request ID
zero, body: reply ID as u64) on Control. `getVisual` has an empty body.
The server records bytes before writing and counts them until the ACK.
The reply ID is separate from the capture sequence so same-sequence
exact repairs have their own ACK.

Independent preview messages carry a 16-byte nonce, source sequence and
geometry generation (u64 each), width and height (u16 each), cell side
(u16: 32, 64 or 128 pixels), and a monotonically increasing grid epoch
(u32, nonzero). Each following record has a grid origin (two u16s),
RasterCodec (u8: 1 JPEG, 2 PNG), payload length (u32) and image bytes.
Fields are big-endian. Several grid cells fit in one message. A constrained
message limit selects smaller independently coded cells, without
fragmenting a cell across datagrams. Structured UI is prioritized and PNG
keeps exact pixels when it fits; oversized cells cannot block subsequent
cells. Preview never consumes reliable picture credit or changes a
reference frame. A newer grid epoch resets the overlay and rejects late
datagrams from the older grid. The receiver accepts newer cells in the
current geometry and clears them when the reliable stream reaches their
sequence. An older reliable full frame must not erase newer overlay cells.

### Pause and resume visuals

Feature bit 47 requires HybridVisual. Control kind 43 takes one byte (1 to
pause, 0 to resume). The response is a big-endian u32 resume ID, initially
zero, incremented once on each transition from paused to playing. Repeated
requests for the same state have no effect. Clipboard, cursor and control
stay connected. A reliable reply already on the wire is not truncated.

With this feature, each successful reliable visual carries its four-byte
resume ID after any Preview reliable header and before the visual payload.
Mode 7 (`VisualUnchanged`, one zero payload byte) confirms that the retained
picture is still current without advancing its sequence or including pixel
data. The consumer keeps applying ordered updates, and resumes input only
after the matching reliable update has been rendered or the unchanged
confirmation arrives. Peers without the feature use the original framing.

### Motion masks

Mode 15 requires both exact-copy and sparse-frame capabilities. It is
an exact delta relative to the acknowledged previous frame, not to a
lossy video region. Signed ZigZag coordinates nominate the translated
source. A literal format byte (0 BGRA, 1 opaque BGR24) precedes a four-byte
little-endian CRC32C of the uncompressed body and a single S2 block
containing a row-major, low-bit-first mask and literal pixels for
all set bits. Clear bits copy exact pixels from the reference; if a
translation crosses a display edge, every out-of-bounds pixel must be
a literal. The decoder validates this rule, padding, literal count and
complete stream consumption before it mutates a candidate. Rectangles
are bounded to 256 Ki pixels; at most three quarters may be literals.
No approximation of pixels is introduced by the motion heuristic.

Mode 17 extends the same exact motion repair to two distinct translated
sources. Two signed ZigZag coordinate pairs are followed by literal
format 0 BGRA or 1 opaque BGR24, a four-byte little-endian CRC32C of the
uncompressed body, and one S2 block. The block declares its decoded size;
the receiver rejects expansion beyond the geometry-derived maximum before
allocating. The uncompressed body comprises
a row-major two-bit selector per pixel (0 first source, 1 second source,
2 literal, 3 invalid), then exact literals for selector 2. Both source
bounds, selector padding, count, checksum and stream exhaustion are
validated before candidate publication. The encoder uses bounded
non-flat repair-neighborhood votes only to nominate an additional vector,
and verifies all selected reference pixels. A stateful planner may reuse
the previous nomination after a bounded correlation check; stale hints
cannot create a copy without a new exact tile proof. Mode 17 requires
the same copy and sparse capabilities as mode 15.

The borrowed decoder can stage a bounded motion-mask repair alongside
a single exact move before publishing. Multiple dependent moves use an
independent candidate. The immutable decoder contract remains unchanged.

### Compact exact frame envelope

Native Session uses one canonical frame payload (version 1). It has
one byte version, one byte flags (bit 0 full frame, bit 1 region repair,
bit 2 release retained anchor), then canonical unsigned LEB128
width, height, sequence, baseline sequence, and rectangle count. Each
rectangle carries unsigned LEB128 x, y, width, height and a canonical
unsigned LEB128 `(payloadLength << 5) | codecMode` token; mode 31 is an escape followed by the full unsigned codec ID (31–255). The payload CRC32C and exact codec features,
limits, base validation and rollback semantics are unchanged.

Copy coordinates are signed ZigZag LEB128 offsets from the
destination origin. Anchor modes carry an explicit unsigned LEB128 anchor
sequence; the anchor rectangle then carries signed offsets, with any sparse
repair unchanged, and anchor spans carry the existing instructions. Every
source coordinate is checked against the immutable exact base; malformed or
unnegotiated representations cannot change the committed framebuffer.
An anchor release is allowed only on a normal exact delta with a negotiated
retained seed. It takes effect after the entire delta validates and commits,
so a failed delta preserves both the front canvas and its seed. The encoder
can retire a redundant initial seed when a broad verified two-reference
motion update or mostly independently encoded replacement does not use it;
the previous committed frame remains the
only mandatory reference until the next full frame. A retained seed may
intern exact duplicate scanlines after a nonempty, successful delta
confirms it is still needed. The seed represents all original pixels;
hashes only nominate rows that must compare byte-for-byte before sharing.
The immutable reference and its position index are separate, so compaction
does not pin the original capture or mutate the displayed canvas.

### Supersedable exact transfer

Feature bit 43 (`FeatureRepairChunks`) is negotiated with HybridVisual.
With an active latency objective and observed transport pressure, an exact
restoration can be split across reliable `getVisual` replies. Internal mode
6 starts with the normal visual header, followed by the exact payload's
total length and the current byte offset (two big-endian `u32` values), then
a nonempty contiguous portion of that payload. A new offset-zero transfer or
a normal visual supersedes incomplete bytes. Offsets must be consecutive,
and total length must fit the negotiated limit excluding the visual header.
The receiver validates and applies the complete ordinary exact payload only
at the last fragment. Fragments are not public `VisualUpdate` values, do not
advance the visible sequence, and do not mutate exact decoder state. With
the preview lane, every fragment is acknowledged for bandwidth accounting;
only the last committed fragment has presentation feedback, measured from
the start of the complete transfer.
