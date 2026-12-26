package host

import (
	"context"
	"errors"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
)

// hostDesktop stores only metadata explicitly published by the caller. It
// never touches the browser or OS clipboard, nor a native cursor. Input and
// clipboard writes remain caller-consumed events from the memory desktop.
type hostDesktop struct {
	*memory.Desktop
	mu                              sync.Mutex
	opt                             MetadataOptions
	cursor                          desktop.Cursor
	clipboard                       desktop.ClipboardSnapshot
	cursorChanged, clipboardChanged chan struct{}
	closed                          bool
}

func newHostDesktop(d *memory.Desktop, opt MetadataOptions) *hostDesktop {
	return &hostDesktop{Desktop: d, opt: opt, cursorChanged: make(chan struct{}), clipboardChanged: make(chan struct{})}
}
func (d *hostDesktop) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return desktop.Cursor{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.opt.Cursor || d.closed {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	return d.cursor, d.cursorChanged, nil
}
func (d *hostDesktop) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return desktop.ClipboardSnapshot{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.opt.Clipboard || d.closed {
		return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
	}
	return desktop.ClipboardSnapshot{Sequence: d.clipboard.Sequence, Content: d.clipboard.Content.Clone()}, d.clipboardChanged, nil
}
func (d *hostDesktop) Close() error {
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		close(d.cursorChanged)
		close(d.clipboardChanged)
	}
	d.mu.Unlock()
	return d.Desktop.Close()
}

// Cursor is immutable metadata decoded independently of the framebuffer.
func (s *Session) Cursor() (desktop.Cursor, bool) {
	s.mu.Lock()
	c, st := s.client, s.status
	s.mu.Unlock()
	if c == nil || st != Ready {
		return desktop.Cursor{}, false
	}
	return c.Cursor()
}

// Clipboard returns the latest explicitly enabled RFB clipboard text.
func (s *Session) Clipboard() (desktop.ClipboardSnapshot, bool) {
	s.mu.Lock()
	c, st := s.client, s.status
	s.mu.Unlock()
	if c == nil || st != Ready {
		return desktop.ClipboardSnapshot{}, false
	}
	v, _, err := c.ClipboardSnapshot(context.Background())
	return v, err == nil && v.Sequence != 0
}

// PublishCursor creates an owned independent shape and broadcasts only its
// metadata. A movement can reuse the previous shape by passing nil pixels,
// but only while a visible shape is already present. Hidden cursors use nil.
func (s *Session) PublishCursor(pix []byte, w, h, x, y, hx, hy int, visible bool) error {
	s.mu.Lock()
	d, st := s.metadata, s.status
	s.mu.Unlock()
	if d == nil || st != Ready {
		return errors.New("host: server unavailable")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || !d.opt.Cursor {
		return desktop.ErrCursorUnavailable
	}
	next := d.cursor
	next.Position = image.Pt(x, y)
	next.Visible = visible
	if !visible {
		next.Shape = nil
		next.Hotspot = image.Point{}
		next.ShapeID++
	} else if len(pix) != 0 {
		if w <= 0 || h <= 0 || w > desktop.MaxCursorDimension || h > desktop.MaxCursorDimension || len(pix) != w*h*4 {
			return errors.New("host: invalid RGBA cursor length")
		}
		next.Shape = image.NewNRGBA(image.Rect(0, 0, w, h))
		copy(next.Shape.Pix, pix)
		next.Hotspot = image.Pt(hx, hy)
		next.ShapeID++
	}
	if e := next.Validate(); e != nil {
		return e
	}
	if next != d.cursor {
		d.cursor = next
		close(d.cursorChanged)
		d.cursorChanged = make(chan struct{})
	}
	return nil
}

// PublishClipboard publishes caller-supplied UTF-8 text only. It does not
// implicitly write or read an OS clipboard; RFB legacy cannot carry PNG.
func (s *Session) PublishClipboard(text string) error {
	s.mu.Lock()
	d, st := s.metadata, s.status
	s.mu.Unlock()
	if d == nil || st != Ready {
		return errors.New("host: server unavailable")
	}
	v := desktop.ClipboardContent{Text: text}
	if e := v.Validate(); e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.opt.Clipboard || d.closed {
		return desktop.ErrUnsupportedClipboard
	}
	if d.clipboard.Sequence != 0 && d.clipboard.Content.Text == text {
		return nil
	}
	d.clipboard.Sequence++
	d.clipboard.Content = v
	close(d.clipboardChanged)
	d.clipboardChanged = make(chan struct{})
	return nil
}
