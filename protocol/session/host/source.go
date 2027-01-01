package host

import (
	"bytes"
	"context"
	"image"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/hostwake"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

// Host-only event kinds; never passed as desktop.Input events on the wire.
// PhysicalKey uses Keysym as USB HID usage. Text carries UTF-8 in Text.
const (
	PhysicalKey desktop.EventKind = 4
	Text        desktop.EventKind = 5
	Touch       desktop.EventKind = 6
	Pen         desktop.EventKind = 7
)

// InputEvent represents host-consumed input, including optional PNG clipboard data.
// The host owns PNG and may retain it after dequeue.
type InputEvent struct {
	desktop.Event
	PNG            []byte
	clipboardReply chan error
	TouchFrame     *desktop.TouchFrame
	PenEvent       *desktop.PenEvent
}

func (e InputEvent) size() int {
	n := len(e.Text) + len(e.PNG)
	if e.TouchFrame != nil {
		n += len(e.TouchFrame.Contacts)*48 + 40
	}
	if e.PenEvent != nil {
		n += 80
	}
	return n
}

// source retains immutable pixels and metadata supplied by the host. It owns
// no local OS resource or implicit clipboard access.
type source struct {
	mu                                            sync.Mutex
	current                                       frame.PixelFrame
	frameChanged, cursorChanged, clipboardChanged chan struct{}
	cursor                                        desktop.Cursor
	clipboard                                     desktop.ClipboardSnapshot
	events                                        chan InputEvent
	inputWake                                     chan<- struct{}
	eventBytes                                    int
	closed                                        bool
	scrollUnits                                   desktop.ScrollUnit
}

func newSource(b *frame.Buffer, wake chan<- struct{}) *source {
	return &source{current: frame.PixelFrame{Buffer: b, Sequence: 1, Time: time.Now()}, frameChanged: make(chan struct{}), cursorChanged: make(chan struct{}), clipboardChanged: make(chan struct{}), events: make(chan InputEvent, 128), inputWake: wake}
}
func (s *source) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.frameChanged)
		close(s.cursorChanged)
		close(s.clipboardChanged)
	}
}
func (s *source) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, e := s.PixelSnapshot(ctx)
	return f.Materialize(), ch, e
}
func (s *source) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return frame.PixelFrame{}, nil, e
	}
	if s.closed {
		return frame.PixelFrame{}, nil, ErrClosed
	}
	return s.current, s.frameChanged, nil
}
func (s *source) publish(b *frame.Buffer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	old := s.current
	var damage []image.Rectangle
	if old.Buffer.Bounds() == b.Bounds() {
		const tile = 32
		damage = make([]image.Rectangle, 0, 32)
		for y := 0; y < b.Height; y += tile {
			for x := 0; x < b.Width; x += tile {
				r := image.Rect(x, y, min(x+tile, b.Width), min(y+tile, b.Height))
				changed := false
				for row := r.Min.Y; row < r.Max.Y; row++ {
					if !bytes.Equal(old.Buffer.Row(row, x, r.Dx()), b.Row(row, x, r.Dx())) {
						changed = true
						break
					}
				}
				if changed {
					damage = append(damage, r)
					if len(damage) > 256 {
						damage = nil
						goto publish
					}
				}
			}
		}
		if len(damage) == 0 {
			return nil
		} // identical frames do not wake the network
	}
publish:
	f := frame.PixelFrame{Buffer: b, Sequence: old.Sequence + 1, Time: time.Now(), DamageBase: old.Sequence, Damage: damage}
	if damage != nil {
		f.DamageTrail = frame.ExtendDamageTrail(old.DamageTrail, old.Sequence, f.Sequence, damage)
	}
	s.current = f
	close(s.frameChanged)
	s.frameChanged = make(chan struct{})
	return nil
}
func (s *source) Input(ctx context.Context, e desktop.Event) error {
	return s.enqueue(ctx, InputEvent{Event: e})
}
func (s *source) enqueue(ctx context.Context, e InputEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed {
		return ErrClosed
	}
	if e.size() > desktop.MaxClipboardBytes-s.eventBytes {
		return queue.ErrFull
	}
	select {
	case s.events <- e:
		s.eventBytes += e.size()
		hostwake.Signal(s.inputWake)
		return nil
	default:
		return queue.ErrFull
	}
}
func (s *source) KeyPhysical(ctx context.Context, usage desktop.KeyUsage, down bool) error {
	return s.Input(ctx, desktop.Event{Kind: PhysicalKey, Keysym: uint32(usage), Down: down})
}
func (s *source) TypeText(ctx context.Context, text string) error {
	if !utf8.ValidString(text) {
		return desktop.ErrUnsupportedInput
	}
	return s.Input(ctx, desktop.Event{Kind: Text, Text: text})
}
func (s *source) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	if err := c.Validate(); err != nil {
		return err
	}
	return s.enqueue(ctx, InputEvent{Event: desktop.Event{Kind: desktop.Clipboard, Text: c.Text}, PNG: bytes.Clone(c.PNG)})
}
func (s *source) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return desktop.ClipboardSnapshot{}, nil, e
	}
	if s.closed {
		return desktop.ClipboardSnapshot{}, nil, ErrClosed
	}
	return desktop.ClipboardSnapshot{Sequence: s.clipboard.Sequence, Content: s.clipboard.Content.Clone()}, s.clipboardChanged, nil
}

// Cursor capability is advertised only when explicitly requested by server.
type cursorSource struct{ *source }

func (s cursorSource) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return desktop.Cursor{}, nil, e
	}
	if s.closed {
		return desktop.Cursor{}, nil, ErrClosed
	}
	return s.cursor, s.cursorChanged, nil
}

func (s *source) ScrollCapabilities() desktop.ScrollUnit { return s.scrollUnits }
