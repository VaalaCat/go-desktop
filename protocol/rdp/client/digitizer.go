package client

import (
	"context"
	"image"
	"net"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rdp/internal/rdpei"
)

type touchSlot struct {
	id   uint32
	live bool
	wire rdpei.Contact
}
type digitizerState struct {
	geometry           desktop.InputGeometry
	epoch              uint64
	touch              [256]touchSlot
	penID              uint32
	pen                rdpei.Contact
	penActive, penDown bool
}

func (d *digitizerState) reset() {
	d.touch = [256]touchSlot{}
	d.penActive, d.penDown = false, false
}
func (d *digitizerState) update(size image.Point, epoch uint64) {
	if d.geometry.Size != size || d.epoch != epoch {
		d.geometry.Generation++
		d.geometry.Size = size
		d.epoch = epoch
		d.reset()
	}
}
func (c *Client) observeDigitizerLocked(size image.Point) {
	if c.digitizer == nil {
		return
	}
	_, _, epoch := c.c.DigitizerReady()
	c.digitizer.update(size, epoch)
}
func (c *Client) pointerCapsLocked() desktop.PointerCapabilities {
	if c.digitizer == nil || c.closed.Load() {
		return desktop.PointerCapabilities{}
	}
	n, pen, epoch := c.c.DigitizerReady()
	c.digitizer.update(c.digitizer.geometry.Size, epoch)
	// RDPEI negotiates the client contact count and protocol version, not
	// the server's independent physical pressure or contact limit.
	return desktop.PointerCapabilities{MaxTouches: n, TouchPressure: n > 0, Pen: pen, PenPressure: pen, PenTilt: pen, PenHover: pen}
}
func (c *Client) PointerCapabilities() desktop.PointerCapabilities {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	return c.pointerCapsLocked()
}
func (c *Client) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	if e := ctx.Err(); e != nil {
		return desktop.InputGeometry{}, e
	}
	if c.closed.Load() {
		return desktop.InputGeometry{}, net.ErrClosed
	}
	if c.pointerCapsLocked().MaxTouches == 0 {
		return desktop.InputGeometry{}, desktop.ErrUnsupportedInput
	}
	g := c.digitizer.geometry
	return g, g.Validate()
}
func toPressure(v uint16) uint32 { return (uint32(v)*1024 + 32767) / 65535 }
func (c *Client) Touch(ctx context.Context, f desktop.TouchFrame) error {
	if e := f.Validate(); e != nil {
		return e
	}
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	if c.closed.Load() {
		return net.ErrClosed
	}
	caps := c.pointerCapsLocked()
	if caps.MaxTouches == 0 {
		return desktop.ErrUnsupportedInput
	}
	d := c.digitizer
	if f.Geometry != d.geometry {
		return desktop.ErrStaleInputGeometry
	}
	next := d.touch
	max := int(caps.MaxTouches)
	updates := make([]rdpei.Contact, 0, max)
	var emitted [256]bool
	for _, p := range f.Contacts {
		id, free := -1, -1
		for i := 0; i < max; i++ {
			if next[i].live && next[i].id == p.ID {
				id = i
				break
			}
			if !next[i].live && !d.touch[i].live && free < 0 {
				free = i
			}
		}
		w := rdpei.Contact{X: int32(p.Position.X), Y: int32(p.Position.Y), HasPressure: p.HasPressure, Pressure: toPressure(p.Pressure)}
		switch p.Phase {
		case desktop.ContactDown:
			if id >= 0 || free < 0 {
				return desktop.ErrInvalidContact
			}
			id = free
			w.Flags = rdpei.Down | rdpei.InRange | rdpei.InContact
		case desktop.ContactMove:
			if id < 0 {
				return desktop.ErrInvalidContact
			}
			w.Flags = rdpei.Update | rdpei.InRange | rdpei.InContact
		case desktop.ContactUp, desktop.ContactCancel:
			if id < 0 {
				return desktop.ErrInvalidContact
			}
			w.X, w.Y = next[id].wire.X, next[id].wire.Y
			w.Flags = rdpei.Up
			if p.Phase == desktop.ContactCancel {
				w.Flags |= rdpei.Cancelled
			}
		default:
			return desktop.ErrInvalidContact
		}
		w.ID = byte(id)
		next[id] = touchSlot{id: p.ID, wire: w, live: p.Phase == desktop.ContactDown || p.Phase == desktop.ContactMove}
		updates = append(updates, w)
		emitted[id] = true
	}
	// The desktop contract allows a delta of touch contacts. RDPEI peers
	// can inject a complete simultaneous frame: include unchanged active
	// contacts as Update, never as another Down.
	for i := 0; i < max; i++ {
		if next[i].live && !emitted[i] {
			w := next[i].wire
			w.Flags = rdpei.Update | rdpei.InRange | rdpei.InContact
			updates = append(updates, w)
		}
	}
	// A frame cannot contain the same wire id twice, including release and
	// reassignment in one group. Encode will reject such groups before sending.
	if e := c.c.SendDigitizer(rdpei.Touch, updates); e != nil {
		return e
	}
	d.touch = next
	return nil
}
func (c *Client) Pen(ctx context.Context, p desktop.PenEvent) error {
	if e := p.Validate(); e != nil {
		return e
	}
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	if c.closed.Load() {
		return net.ErrClosed
	}
	if !c.pointerCapsLocked().Pen {
		return desktop.ErrUnsupportedInput
	}
	d := c.digitizer
	if p.Geometry != d.geometry {
		return desktop.ErrStaleInputGeometry
	}
	if d.penActive && d.penID != p.ID {
		return desktop.ErrInvalidContact
	}
	w := rdpei.Contact{X: int32(p.Position.X), Y: int32(p.Position.Y), HasPressure: p.HasPressure, Pressure: toPressure(p.Pressure), HasTilt: p.HasTilt, TiltX: int32(p.TiltX), TiltY: int32(p.TiltY)}
	if p.Barrel {
		w.PenFlags |= 1
	}
	if p.Eraser {
		w.PenFlags |= 6
	}
	live, down := d.penActive, d.penDown
	switch p.Phase {
	case desktop.ContactHover:
		if down {
			return desktop.ErrInvalidContact
		}
		w.Flags = rdpei.Update | rdpei.InRange
		live = true
	case desktop.ContactDown:
		if down {
			return desktop.ErrInvalidContact
		}
		w.Flags = rdpei.Down | rdpei.InRange | rdpei.InContact
		live, down = true, true
	case desktop.ContactMove:
		if !down {
			return desktop.ErrInvalidContact
		}
		w.Flags = rdpei.Update | rdpei.InRange | rdpei.InContact
	case desktop.ContactUp:
		if !down {
			return desktop.ErrInvalidContact
		}
		w.X, w.Y = d.pen.X, d.pen.Y
		w.Flags = rdpei.Up | rdpei.InRange
		down = false
	case desktop.ContactLeave:
		if !live || down {
			return desktop.ErrInvalidContact
		}
		w.Flags = rdpei.Update
		live = false
	case desktop.ContactCancel:
		if !live {
			return desktop.ErrInvalidContact
		}
		w.X, w.Y = d.pen.X, d.pen.Y
		w.Flags = rdpei.Update | rdpei.Cancelled
		if down {
			w.Flags = rdpei.Up | rdpei.Cancelled
		}
		live, down = false, false
	default:
		return desktop.ErrInvalidContact
	}
	if e := c.c.SendDigitizer(rdpei.Pen, []rdpei.Contact{w}); e != nil {
		return e
	}
	d.penID, d.pen, d.penActive, d.penDown = p.ID, w, live, down
	return nil
}
func (c *Client) cancelDigitizerLocked() error {
	if c.digitizer == nil {
		return nil
	}
	d := c.digitizer
	if c.pointerCapsLocked().MaxTouches == 0 {
		d.reset()
		return nil
	}
	var cs []rdpei.Contact
	for _, s := range d.touch {
		if s.live {
			w := s.wire
			w.Flags = rdpei.Up | rdpei.Cancelled
			cs = append(cs, w)
		}
	}
	if len(cs) > 0 {
		if e := c.c.SendDigitizer(rdpei.Touch, cs); e != nil {
			return e
		}
	}
	if d.penActive {
		w := d.pen
		w.Flags = rdpei.Update | rdpei.Cancelled
		if d.penDown {
			w.Flags = rdpei.Up | rdpei.Cancelled
		}
		if e := c.c.SendDigitizer(rdpei.Pen, []rdpei.Contact{w}); e != nil {
			return e
		}
	}
	d.reset()
	return nil
}
