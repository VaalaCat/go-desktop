package desktop

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"unicode/utf8"
)

// ClipboardContent contains interoperable clipboard formats. Text is UTF-8;
// PNG is an encoded image (not framebuffer bytes). Callers own their buffers.
type ClipboardContent struct {
	Text string
	PNG  []byte
}

const MaxClipboardBytes = 8 << 20
const MaxClipboardImagePixels = 32 << 20

var ErrUnsupportedClipboard = errors.New("desktop: clipboard unavailable or disabled")
var ErrInvalidClipboard = errors.New("desktop: invalid or excessive clipboard data")

// Validate bounds bytes, text encoding and declared image dimensions before
// processing or publishing untrusted clipboard content.
func (c ClipboardContent) Validate() error {
	if len(c.Text) > MaxClipboardBytes || len(c.PNG) > MaxClipboardBytes-len(c.Text) || !utf8.ValidString(c.Text) {
		return ErrInvalidClipboard
	}
	if len(c.PNG) > 0 {
		cfg, err := png.DecodeConfig(bytes.NewReader(c.PNG))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxClipboardImagePixels {
			return ErrInvalidClipboard
		}
	}
	return nil
}

func (c ClipboardContent) Clone() ClipboardContent {
	return ClipboardContent{Text: c.Text, PNG: bytes.Clone(c.PNG)}
}

type ClipboardSnapshot struct {
	Sequence uint64
	Content  ClipboardContent
}

// ClipboardSource provides the latest clipboard state and a notification
// channel closed on change. Equal content must not create echo events. The
// caller owns the returned content. Sequence starts at one (zero means no
// observed state). This is separate from frames and input.
type ClipboardSource interface {
	ClipboardSnapshot(context.Context) (ClipboardSnapshot, <-chan struct{}, error)
}

// ClipboardSink sets the system clipboard. Availability is opt-in and may
// differ from the capture or input capability. It does not emulate typing.
type ClipboardSink interface {
	SetClipboard(context.Context, ClipboardContent) error
}
