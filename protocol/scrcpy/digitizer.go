package scrcpy

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
)

// Digitizer owns the touch IDs on a Control connection. Do not use raw
// SendTouch concurrently with it. The host updates Session when a new video
// geometry is actually received; it should reset before requesting a resize.
// scrcpy has per-contact events, not an atomic multi-contact wire frame, nor
// stylus pressure/tilt semantics (finger pressure is supported).
type Digitizer struct {
	mu      sync.Mutex
	control *Control
	session Session
	active  map[uint32]desktop.TouchContact
	closed  bool
}

func NewDigitizer(c *Control) (*Digitizer, error) {
	if c == nil {
		return nil, ErrProtocol
	}
	return &Digitizer{control: c, active: make(map[uint32]desktop.TouchContact)}, nil
}
func (d *Digitizer) PointerCapabilities() desktop.PointerCapabilities {
	return desktop.PointerCapabilities{MaxTouches: 10, TouchPressure: true}
}
func (d *Digitizer) UpdateSession(s Session) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrProtocol
	}
	g := desktop.InputGeometry{Generation: s.Generation, Size: s.Size}
	if e := g.Validate(); e != nil {
		return e
	}
	if s.Generation < d.session.Generation || (s.Generation == d.session.Generation && s.Size != d.session.Size) {
		return desktop.ErrStaleInputGeometry
	}
	if s.Generation != d.session.Generation && len(d.active) != 0 {
		// An unexpected resize invalidates upstream coordinates. The host
		// must re-open a fresh scrcpy server rather than send stale releases
		// or claim that a possibly dropped cancellation took effect.
		d.closed = true
		_ = d.control.Close()
		return fmt.Errorf("%w: active gesture when scrcpy geometry changed; restart control session", desktop.ErrStaleInputGeometry)
	}
	d.session = s
	return nil
}
func (d *Digitizer) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return desktop.InputGeometry{}, e
	}
	if d.closed {
		return desktop.InputGeometry{}, ErrProtocol
	}
	g := desktop.InputGeometry{Generation: d.session.Generation, Size: d.session.Size}
	return g, g.Validate()
}
func (d *Digitizer) Touch(ctx context.Context, f desktop.TouchFrame) error {
	if e := f.Validate(); e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrProtocol
	}
	if f.Geometry != (desktop.InputGeometry{Generation: d.session.Generation, Size: d.session.Size}) {
		return desktop.ErrStaleInputGeometry
	}
	next := make(map[uint32]desktop.TouchContact, len(d.active))
	for id, c := range d.active {
		next[id] = c
	}
	events := make([]TouchEvent, 0, len(f.Contacts))
	for _, c := range f.Contacts {
		previous, active := next[c.ID]
		ev := TouchEvent{PointerID: uint64(c.ID), Position: c.Position, Size: d.session.Size, Pressure: 65535}
		if c.HasPressure {
			ev.Pressure = c.Pressure
		}
		switch c.Phase {
		case desktop.ContactDown:
			if active || len(next) >= 10 {
				return desktop.ErrInvalidContact
			}
			ev.Action = TouchDown
			next[c.ID] = c
		case desktop.ContactMove:
			if !active {
				return desktop.ErrInvalidContact
			}
			ev.Action = TouchMove
			next[c.ID] = c
		case desktop.ContactUp, desktop.ContactCancel:
			if !active {
				return desktop.ErrInvalidContact
			}
			// Up, not raw ACTION_CANCEL: scrcpy v5.2 removes pointer IDs
			// from its pointer set only on ACTION_UP.
			ev.Action, ev.Position, ev.Pressure = TouchUp, previous.Position, 0
			delete(next, c.ID)
		}
		events = append(events, ev)
	}
	for _, ev := range events {
		if e := d.control.SendTouch(ctx, ev); e != nil {
			d.closed = true
			_ = d.control.Close()
			return fmt.Errorf("scrcpy: digitizer state unconfirmed; restart control session: %w", e)
		}
	}
	d.active = next
	return nil
}
func (d *Digitizer) reset(ctx context.Context) error {
	if d.closed {
		return ErrProtocol
	}
	for id, c := range d.active {
		if e := d.control.SendTouch(ctx, TouchEvent{Action: TouchUp, PointerID: uint64(id), Position: c.Position, Size: d.session.Size}); e != nil {
			d.closed = true
			_ = d.control.Close()
			return e
		}
		delete(d.active, id)
	}
	return nil
}
func (d *Digitizer) ResetInput(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reset(ctx)
}

// CloseWithReset allows a bounded best-effort orderly release before closing.
// A transport failure is reported; no blind replay into a new session.
func (d *Digitizer) CloseWithReset(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.reset(ctx)
	d.closed = true
	return errors.Join(e, d.control.Close())
}

var _ desktop.TouchSink = (*Digitizer)(nil)
