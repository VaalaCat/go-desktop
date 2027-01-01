// Package desktop defines local capture and optional control contracts, without
// importing native OS libraries. Protocol-only clients can use the event types.
package desktop

import (
	"context"
	"errors"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

type Display struct {
	ID, Name  string
	Bounds    image.Rectangle // global logical coordinates, not necessarily native pixels
	PixelSize image.Point     // reported size of the capture
	Virtual   bool
}
type Spec struct {
	Target    TargetRef // mutually exclusive with display/virtual selection
	DisplayID string
	Virtual   bool
	Size      image.Point
}
type Capabilities struct {
	Capture, Input, VirtualDisplay, Resize bool
	PhysicalKeys, TextInput                bool
	Cursor, Clipboard                      bool                // independent metadata and explicitly opted-in clipboard
	Digitizer                              PointerCapabilities // native touchscreen/pen, independent of mouse/keyboard
}
type Provider interface {
	Capabilities(context.Context) (Capabilities, error)
	ListDisplays(context.Context) ([]Display, error)
	Open(context.Context, Spec) (Desktop, error)
}

// Snapshot returns an immutable latest frame and a notification channel that
// closes when a newer snapshot is available. The channel and frame must be
// observed atomically. It may be nil for a static source. This contract lets
// the server keep a pending incremental request without polling or blocking input.
type Source interface {
	Snapshot(context.Context) (frame.Frame, <-chan struct{}, error)
}
type Desktop interface {
	Source
	Close() error
}
type EventKind uint8

const (
	Key EventKind = iota + 1
	Pointer
	Clipboard
	// Values 4–7 are reserved for host-only physical key/text/digitizer events.
	Scroll EventKind = 8
)

type Event struct {
	Kind     EventKind
	Keysym   uint32 // X11/RFB keysym, including on non-X11 platforms.
	Down     bool
	Position image.Point
	Buttons  uint8
	// FrameSize is the displayed frame used for pointer coordinates. Zero
	// selects the current output size. Fixed and raw views ignore it.
	FrameSize        image.Point `json:",omitzero"`
	Text             string
	ScrollUnit       ScrollUnit `json:",omitzero"`
	ScrollX, ScrollY int32      `json:",omitzero"`
	// ScrollEnd ends a continuous pixel scroll sequence; zero deltas are permitted.
	ScrollEnd bool `json:",omitzero"`
}
type InputSink interface {
	Input(context.Context, Event) error
}
type Resizer interface {
	Resize(context.Context, image.Point) error
}

// ErrPermissionRequired means the platform did not grant capture or input access.
var ErrPermissionRequired = errors.New("desktop: permission required")

// ErrUnsupportedInput indicates a negotiated or platform capability is missing.
// It does not make the byte stream invalid.
var ErrUnsupportedInput = errors.New("desktop: unsupported input event")

// ErrControlBusy means another logical consumer owns the shared desktop.
var ErrControlBusy = errors.New("desktop: another consumer owns input")

// InputResetter releases only synthesized state owned by the sink.
// It is optional and useful on control handoff or after partial injection errors.
type InputResetter interface{ ResetInput(context.Context) error }
