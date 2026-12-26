# Persistent embedding: one capture, several consumers

Use this pattern for a desktop agent, local viewer, remote panel, or computer
automation application. The application owns the authorization and session
lifetime; go-desktop owns the native capture and supported platform input.
There is no need to connect a VNC client to an in-process VNC server to obtain
the same pixels.

~~~text
 authorized native provider
          |
     godesktop.Open (once)
          |
          +-- owned Screenshot / CaptureRegion -> image consumer
          +-- immutable Snapshot / WaitSnapshot -> local renderer
          +-- Attach(false) -> protocol server if a remote peer needs one
          +-- explicit input/clipboard APIs -> authorized host control
~~~

## Application-side example

The small [examples/embedded](../../examples/embedded) package is runnable
as a fixture test. It is ordinary application-side Go code, not an additional
required SDK module or an application-specific agent runtime. It can be
copied/adapted into an application; direct calls to the root SDK are equally
valid.

~~~go
import (
    "context"
    "image"

    godesktop "github.com/VaalaCat/go-desktop"
    "github.com/VaalaCat/go-desktop/examples/embedded"
)

func useLocalDesktop(ctx context.Context) error {
    // In a real app, call only after the user authorizes this display and
    // any requested controls. Omit input/clipboard for a read-only viewer.
    host, err := embedded.Open(ctx,
        godesktop.WithInput(),
        godesktop.WithClipboard(),
    )
    if err != nil {
        return err
    }
    defer host.Close()

    // A fully owned standard Go image, using the already open capture.
    img, err := host.Screenshot(ctx)
    if err != nil {
        return err
    }
    // Supply img directly to an in-process consumer. Encode PNG/JPEG only
    // if required by a downstream API.
    _ = img

    // Host controls are still native, capability-gated, in native pixels.
    if err = host.Click(ctx, image.Pt(100, 100), godesktop.Left); err != nil {
        return err
    }
    return host.TypeText(ctx, "你好")
}
~~~

The clipboard is intentionally independent of text entry. For explicit
clipboard operations, use host.Clipboard(ctx) and
host.SetClipboard(ctx, desktop.ClipboardContent{...}); text input never
silently swaps the system clipboard. Unsupported platform operations return
an error. OS permissions, active desktop state and application policy
continue to apply. The sample does not request or bypass those permissions
automatically.

## Subscribe to actual changes

A local renderer that takes immutable BGRA8 rows can avoid full-screen
NRGBA conversion and allocation:

~~~go
var after uint64
for {
    snap, err := host.NextPixels(ctx, after) // reads latest, then newer frames
    if err != nil {
        return err // cancellation, provider failure or session closed
    }
    after = snap.Sequence
    err = renderRows(snap.Pixels, snap.Size, snap.Generation)
    snap.Close()
    if err != nil {
        return err
    }
}
~~~

Consume read-only rows synchronously or copy any writable data. The first
snapshot uses after=0; waiting on a stationary desktop does not busy
poll and must honor context cancellation. If a producer runs faster than
the consumer, snapshots may skip intermediate acquisitions. Use sequence,
generation and damage-base information to invalidate stale incremental
composition. Do not treat this latest-frame source as an archival video
queue. A CPU read from a native-only GPU session may need readback; local
GPU rendering instead uses the root SDK's SnapshotNative or
WaitSnapshot(..., SnapshotNative) and releases the native lease after
rendering. Both native paths are explicitly optional, not promises for
every system.

For a remote client, host.ReadView() is an independent read-only
desktop.Desktop view suitable for the supported protocol server APIs.
Close each attachment separately. Input should remain with one explicitly
authorized controlling view. Close the host only when all consumers are
done; do not open a new capture for unrelated local operations. See
[Embedding the SDK](embedding.md) for capabilities, source switching and
control handoff. For a second consumer that needs a smaller image, attach a
[fixed-size viewport](embedding.md#independent-output-sizes) to the same
session instead of opening another capture.
