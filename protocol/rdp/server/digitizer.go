package server

import (
	"context"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rdp/internal/rdpei"
	wire "github.com/VaalaCat/go-desktop/protocol/rdp/internal/yardwire"
)

type digitizerAdapter struct {
	a                  *adapter
	touch              desktop.TouchSink
	pen                desktop.PenSink
	geometry           desktop.InputGeometry
	caps               desktop.PointerCapabilities
	active             [256]bool
	last               [256]desktop.TouchContact
	penActive, penDown bool
	lastPen            desktop.PenEvent
}

func newDigitizerAdapter(a *adapter) *digitizerAdapter {
	// A source must be able to release uncertain injected state on geometry
	// replacement, disconnect or controller handoff.
	if _, ok := a.d.(desktop.InputResetter); !ok {
		return nil
	}
	t, ok := a.d.(desktop.TouchSink)
	if !ok {
		return nil
	}
	caps := t.PointerCapabilities()
	if caps.MaxTouches == 0 {
		return nil
	}
	g, e := t.InputGeometry(a.ctx)
	if e != nil || g.Validate() != nil {
		return nil
	}
	d := &digitizerAdapter{a: a, touch: t, geometry: g, caps: caps}
	if p, ok := a.d.(desktop.PenSink); ok && caps.Pen {
		d.pen = p
	}
	return d
}
func (d *digitizerAdapter) wire() *wire.Digitizer {
	if d == nil {
		return nil
	}
	w := &wire.Digitizer{MaxTouches: min(d.caps.MaxTouches, 256), Touch: d.sendTouch, Reset: d.reset}
	if d.pen != nil {
		w.Pen = d.sendPen
	}
	return w
}
func (d *digitizerAdapter) check() error {
	if !d.a.control() {
		return desktop.ErrControlBusy
	}
	g, e := d.touch.InputGeometry(d.a.ctx)
	if e != nil {
		return e
	}
	if g != d.geometry {
		return desktop.ErrStaleInputGeometry
	}
	return nil
}
func fromPressure(v uint32) uint16 { return uint16((v*65535 + 512) / 1024) }
func (d *digitizerAdapter) sendTouch(cs []rdpei.Contact) error {
	a := d.a
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := d.check(); e != nil {
		return e
	}
	live, last := d.active, d.last
	f := desktop.TouchFrame{Geometry: d.geometry, Contacts: make([]desktop.TouchContact, 0, len(cs))}
	for _, c := range cs {
		i := int(c.ID)
		p := desktop.TouchContact{ID: uint32(i), Position: image.Pt(int(c.X), int(c.Y)), HasPressure: c.HasPressure && d.caps.TouchPressure, Pressure: fromPressure(c.Pressure)}
		switch c.Flags {
		case rdpei.Down | rdpei.InRange | rdpei.InContact:
			if live[i] {
				return desktop.ErrInvalidContact
			}
			p.Phase = desktop.ContactDown
			live[i] = true
		case rdpei.Update | rdpei.InRange | rdpei.InContact:
			if !live[i] {
				return desktop.ErrInvalidContact
			}
			p.Phase = desktop.ContactMove
		case rdpei.Up, rdpei.Up | rdpei.InRange, rdpei.Up | rdpei.Cancelled, rdpei.Update | rdpei.Cancelled:
			if !live[i] {
				continue
			}
			live[i] = false
			p.Position = last[i].Position
			p.Phase = desktop.ContactUp
			if c.Flags&rdpei.Cancelled != 0 {
				p.Phase = desktop.ContactCancel
			}
		case rdpei.Update | rdpei.InRange, rdpei.Update:
			// Hover-only touch has no contact on the desktop. Never inject a
			// mouse click or release a real contact on a hover packet.
			if live[i] {
				return desktop.ErrInvalidContact
			}
			continue
		default:
			return desktop.ErrInvalidContact
		}
		last[i] = p
		f.Contacts = append(f.Contacts, p)
	}
	count := 0
	for _, yes := range live {
		if yes {
			count++
		}
	}
	if count > int(d.caps.MaxTouches) {
		return desktop.ErrInvalidContact
	}
	if len(f.Contacts) > 0 {
		if e := f.Validate(); e != nil {
			return e
		}
		if e := d.touch.Touch(a.ctx, f); e != nil {
			return e
		}
	}
	d.active, d.last = live, last
	return nil
}
func (d *digitizerAdapter) sendPen(c rdpei.Contact) error {
	a := d.a
	a.mu.Lock()
	defer a.mu.Unlock()
	if d.pen == nil {
		return desktop.ErrUnsupportedInput
	}
	if e := d.check(); e != nil {
		return e
	}
	p := desktop.PenEvent{Geometry: d.geometry, ID: 0, Position: image.Pt(int(c.X), int(c.Y)), Pressure: fromPressure(c.Pressure), HasPressure: c.HasPressure && d.caps.PenPressure, HasTilt: c.HasTilt && d.caps.PenTilt, TiltX: int16(c.TiltX), TiltY: int16(c.TiltY), Barrel: c.PenFlags&1 != 0, Eraser: c.PenFlags&6 != 0}
	live, down := d.penActive, d.penDown
	leaveAfter := false
	switch c.Flags {
	case rdpei.Down | rdpei.InRange | rdpei.InContact:
		if down {
			return desktop.ErrInvalidContact
		}
		p.Phase = desktop.ContactDown
		live, down = true, true
	case rdpei.Update | rdpei.InRange | rdpei.InContact:
		if !down {
			return desktop.ErrInvalidContact
		}
		p.Phase = desktop.ContactMove
	case rdpei.Update | rdpei.InRange:
		if down {
			return desktop.ErrInvalidContact
		}
		if !d.caps.PenHover {
			return nil
		}
		p.Phase = desktop.ContactHover
		live = true
	case rdpei.Up, rdpei.Up | rdpei.InRange:
		if !down {
			return desktop.ErrInvalidContact
		}
		p.Phase = desktop.ContactUp
		p.Position = d.lastPen.Position
		down = false
		live = d.caps.PenHover
		leaveAfter = c.Flags == rdpei.Up && live
	case rdpei.Update:
		if down {
			return desktop.ErrInvalidContact
		}
		if !live {
			return nil
		}
		p.Phase = desktop.ContactLeave
		live = false
	case rdpei.Up | rdpei.Cancelled, rdpei.Update | rdpei.Cancelled:
		if !live {
			return nil
		}
		p.Phase = desktop.ContactCancel
		p.Position = d.lastPen.Position
		live, down = false, false
	default:
		return desktop.ErrInvalidContact
	}
	if e := p.Validate(); e != nil {
		return e
	}
	if e := d.pen.Pen(a.ctx, p); e != nil {
		return e
	}
	d.penActive, d.penDown, d.lastPen = live, down, p
	if leaveAfter {
		p.Phase = desktop.ContactLeave
		if e := d.pen.Pen(a.ctx, p); e != nil {
			return e
		}
		d.penActive = false
	}
	return nil
}
func (d *digitizerAdapter) reset() {
	d.a.mu.Lock()
	defer d.a.mu.Unlock()
	d.resetLocked()
}
func (d *digitizerAdapter) resetLocked() {
	if !d.a.ownsControl {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var cs []desktop.TouchContact
	for i, active := range d.active {
		if active {
			p := d.last[i]
			p.Phase = desktop.ContactCancel
			cs = append(cs, p)
		}
	}
	failed := false
	if len(cs) > 0 {
		failed = d.touch.Touch(ctx, desktop.TouchFrame{Geometry: d.geometry, Contacts: cs}) != nil
	}
	if d.penActive {
		p := d.lastPen
		p.Phase = desktop.ContactCancel
		if d.pen.Pen(ctx, p) != nil {
			failed = true
		}
	}
	if failed {
		if r, ok := d.a.d.(desktop.InputResetter); ok {
			_ = r.ResetInput(ctx)
			clear(d.a.held)
			d.a.buttons = 0
		}
	}
	d.active = [256]bool{}
	d.penActive, d.penDown = false, false
}
