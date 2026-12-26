//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"syscall"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
)

// Observes real pointer messages at the existing owned EDIT fixture. Reading
// native pointer metadata differentiates genuine multi-touch/pen from mouse
// compatibility emulation. Only invoked on the window-owning message thread.
type digitizerObserver struct {
	typ, penInfo                        *syscall.LazyProc
	ready                               bool
	touches                             map[uint32]bool
	moved                               map[uint32]bool
	maxTouches                          int
	penDown, penUp, penHover, penDetail bool
}

func newDigitizerObserver(typ, penInfo *syscall.LazyProc) *digitizerObserver {
	return &digitizerObserver{typ: typ, penInfo: penInfo, ready: typ.Find() == nil && penInfo.Find() == nil && unsafe.Sizeof(uintptr(0)) == 8, touches: make(map[uint32]bool), moved: make(map[uint32]bool)}
}
func (o *digitizerObserver) observe(msg uint32, wp uintptr) {
	if !o.ready || msg < 0x0245 || msg > 0x0247 {
		return
	}
	id := uint32(wp & 0xffff)
	var typ uint32
	if r, _, _ := o.typ.Call(uintptr(id), uintptr(unsafe.Pointer(&typ))); r == 0 {
		return
	}
	switch typ {
	case 2:
		switch msg {
		case 0x0246:
			o.touches[id] = true
			o.maxTouches = max(o.maxTouches, len(o.touches))
		case 0x0245:
			if o.touches[id] {
				o.moved[id] = true
			}
		case 0x0247:
			delete(o.touches, id)
		}
	case 3:
		switch msg {
		case 0x0246:
			o.penDown = true
		case 0x0247:
			o.penUp = true
		case 0x0245:
			if !o.penDown {
				o.penHover = true
			}
		}
		// 64-bit POINTER_PEN_INFO: 96-byte POINTER_INFO, then flags,
		// mask, pressure, rotation, tilt X/Y.
		var data [15]uint64
		if v, _, _ := o.penInfo.Call(uintptr(id), uintptr(unsafe.Pointer(&data[0]))); v != 0 {
			raw := unsafe.Slice((*byte)(unsafe.Pointer(&data[0])), 120)
			mask := binary.LittleEndian.Uint32(raw[100:])
			pressure := binary.LittleEndian.Uint32(raw[104:])
			x := int32(binary.LittleEndian.Uint32(raw[112:]))
			y := int32(binary.LittleEndian.Uint32(raw[116:]))
			if mask&13 == 13 && pressure >= 511 && pressure <= 513 && x == 20 && y == -15 {
				o.penDetail = true
			}
		}
	}
}
func autoDigitizer(ctx context.Context, d desktop.Desktop, r *report, o *digitizerObserver, center image.Point, screen desktop.Display, wait func(func() bool) error, foreground func() bool, topmost func(image.Point) bool) (err error) {
	sink, ok := d.(desktop.TouchSink)
	if !ok || sink.PointerCapabilities().MaxTouches < 2 || !o.ready {
		r.Digitizer = "not tested: native touch injection/observation unavailable"
		return nil
	}
	defer func() {
		if err != nil {
			r.Digitizer = "FAIL native digitizer fixture: " + err.Error()
		}
	}()
	g, e := sink.InputGeometry(ctx)
	if e != nil {
		return e
	}
	if g.Size != screen.PixelSize {
		return desktop.ErrStaleInputGeometry
	}
	p1, p2 := center.Add(image.Pt(-15, 0)), center.Add(image.Pt(15, 0))
	p3, p4 := p1.Add(image.Pt(-8, 8)), p2.Add(image.Pt(8, 8))
	for _, p := range []image.Point{p1, p2, p3, p4} {
		if !p.In(image.Rectangle{Max: g.Size}) || !topmost(p) {
			r.Digitizer = "not tested: owned fixture touch points not safely visible"
			return nil
		}
	}
	c := func(id uint32, ph desktop.ContactPhase, p image.Point) desktop.TouchContact {
		return desktop.TouchContact{ID: id, Phase: ph, Position: p}
	}
	send := func(cs ...desktop.TouchContact) error {
		if !foreground() {
			return fmt.Errorf("digitizer fixture lost foreground")
		}
		for _, x := range cs {
			if !topmost(x.Position) {
				return fmt.Errorf("digitizer fixture obscured")
			}
		}
		return sink.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: cs})
	}
	if e = send(c(100, desktop.ContactDown, p1), c(200, desktop.ContactDown, p2)); e != nil {
		return e
	}
	if e = wait(func() bool { return o.maxTouches >= 2 && len(o.touches) == 2 }); e != nil {
		return e
	}
	if e = send(c(100, desktop.ContactMove, p3), c(200, desktop.ContactMove, p4)); e != nil {
		return e
	}
	if e = wait(func() bool { return len(o.moved) >= 2 }); e != nil {
		return e
	}
	if e = send(c(100, desktop.ContactUp, p3)); e != nil {
		return e
	}
	if e = wait(func() bool { return len(o.touches) == 1 }); e != nil {
		return e
	}
	// Controller reset must release the second active contact.
	reset, ok := d.(desktop.InputResetter)
	if !ok {
		return fmt.Errorf("digitizer reset unsupported")
	}
	if e = reset.ResetInput(ctx); e != nil {
		return e
	}
	if e = wait(func() bool { return len(o.touches) == 0 }); e != nil {
		return e
	}
	r.Digitizer = "PASS native EDIT observed two simultaneous PT_TOUCH contacts, both moved, one lifted, remaining reset"
	pen, pok := d.(desktop.PenSink)
	if !pok || !pen.PointerCapabilities().Pen {
		return nil
	}
	g, e = pen.InputGeometry(ctx)
	if e != nil {
		return e
	}
	event := desktop.PenEvent{Geometry: g, ID: 1, Position: center, Phase: desktop.ContactHover, HasTilt: true, TiltX: 20, TiltY: -15}
	if !topmost(center) || !foreground() {
		return fmt.Errorf("digitizer pen fixture obscured")
	}
	if e = pen.Pen(ctx, event); e != nil {
		return e
	}
	// Some window classes do not receive an independent hover update until
	// movement, so move the hovering pen inside the owned region first.
	event.Position = p1
	if e = pen.Pen(ctx, event); e != nil {
		return e
	}
	event.Phase, event.HasPressure, event.Pressure = desktop.ContactDown, true, 32768
	if e = pen.Pen(ctx, event); e != nil {
		return e
	}
	if e = wait(func() bool { return o.penDown && o.penDetail }); e != nil {
		return e
	}
	event.Phase, event.Position = desktop.ContactMove, p3
	if !foreground() || !topmost(p3) {
		return fmt.Errorf("digitizer pen fixture obscured")
	}
	if e = pen.Pen(ctx, event); e != nil {
		return e
	}
	event.Phase = desktop.ContactUp
	if e = pen.Pen(ctx, event); e != nil {
		return e
	}
	if e = wait(func() bool { return o.penUp }); e != nil {
		return e
	}
	event.Phase = desktop.ContactLeave
	if e = pen.Pen(ctx, event); e != nil {
		return e
	}
	r.Digitizer += "; PASS PT_PEN down/up with pressure and tilt readback"
	if o.penHover {
		r.Digitizer += "; hover observed"
	}
	return nil
}
