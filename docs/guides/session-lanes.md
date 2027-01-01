# Separate control and picture streams

Native Session works over a caller-provided reliable byte stream.
For a host with independent reliable streams available, optionally separate
the output of the encoder so small control responses do not have to wait
for a multi-megabyte picture write.

```go
client, err := session.ConnectLanes(ctx, session.Lanes{
    Control: authorizedControl,
    Picture: authorizedPicture,
}, session.ClientConfig{
    TrustedStream: true,
    Requested: session.FeatureFrames | session.FeatureInput,
})
```

The server for the same peer passes the two paired streams to
`server.ServeLanes(ctx, lanes)`. Use `ServeAuthenticatedTargetLanes`
instead if the host binds an authenticated identity to a specific native
display/window/app. Both streams belong to one authenticated peer and must
be distinct, reliable and ordered. The SDK owns the streams after the call,
but does not create a connection, authenticate a host, allocate a listener
or run a relay. If only one peer offers the Picture lane, negotiation uses
the existing single-stream session and closes the unused lane.

The API does not change calls to `Input`, `NextFrame`, `NextVisual`,
clipboard or other controls. A picture that depends on a previous picture
must **never** be dropped, reordered, or partially returned.

## What separate streams do and do not change

The reliable picture lane prevents a blocked picture writer from holding
the same response mutex as the control lane. It does **not** guarantee
transport-level prioritization or remove the congestion window shared by
two streams in one connection. A separate low priority preview transport
must never mutate an exact reference frame or make a later exact update
depend on a dropped picture; this is distinct from the reliable picture
lane. The default CLI and browser viewer use one stream unless the host supplies
an explicit multi-stream binding. VNC and RDP wire behavior is unchanged.

## Optional raster preview

Pass an authenticated `Lanes.Preview` on both peers, optionally without
`Picture`. Request hybrid raster support on the client and enable
`AllowJPEG` and a hybrid policy on the server. The lane can be negotiated
before any optional transport connections are available.

The server samples the latest capture when the unacknowledged reliable
picture backlog exceeds `PreviewConfig.BacklogBytes` (default 32 KiB).
`WaitSend` waits for an actual slot; `TrySend` must not queue stale messages.
While a preview connection is present and the picture is changing, the
server waits before adding another reliable picture to that backlog. An
ACK can release the wait; a geometry change or 100 ms of idle capture
also lets it send a sharp update without waiting for ACKs. Structured cells
prefer exact PNG, rich motion uses independently coded JPEG. Adaptive
32/64/128-pixel grids support both small datagrams and larger host messages.
The reliable path always remains the authoritative exact reference.

Render `VisualUpdate.Preview` on an independent transparent layer, even
for video. Reset or clear old
cells before painting; invalidate asynchronous raster work when a newer
update clears or replaces the cell. Multiple updates can share a sequence.

## Foreign runtime and embedding

The Go host and the JS/WASM and WASI bindings accept lane capacities
in bytes (0 disables a lane). Preview feeds/drains whole messages up to
the queue capacity; drop declined messages. `nextVisual` includes the
overlay change; WASI `gd_native_preview_copy` and Rust
`next_native_preview` expose it before the reliable visual is consumed.
`ClientConfig{PictureWindow: 8, PictureBytesTarget: 256 << 10}` can be
used with or without optional lanes.

See the [wire reference](../reference/session.md#optional-raster-preview-lane).
