//go:build linux && !android

package x11

import (
	"context"
	"errors"
	"image"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// windowInput is deliberately not the ordinary global XTEST controller.
// XSendEvent addresses only the selected client window. Many toolkits reject
// synthetic messages; success means X accepted the event, not proof the
// application applied it. No focus, WarpPointer, XTEST or keymap mutation.
type windowInput struct {
	conn      *xgb.Conn
	w         xproto.Window
	codes     map[uint32]mapped
	held      map[uint32]byte
	modifiers map[byte]uint16
	buttons   uint8
	pos       image.Point
}

func newWindowInput(c *xgb.Conn, w xproto.Window) (*windowInput, error) {
	setup := xproto.Setup(c)
	n := int(setup.MaxKeycode) - int(setup.MinKeycode) + 1
	if n < 1 || n > 255 {
		return nil, desktop.ErrUnsupportedInput
	}
	m, e := xproto.GetKeyboardMapping(c, setup.MinKeycode, byte(n)).Reply()
	if e != nil || m == nil || m.KeysymsPerKeycode == 0 {
		return nil, desktop.ErrUnsupportedInput
	}
	codes := make(map[uint32]mapped)
	stride := int(m.KeysymsPerKeycode)
	for i := 0; i < n; i++ {
		for j := 0; j < min(stride, 2); j++ {
			if i*stride+j >= len(m.Keysyms) {
				return nil, desktop.ErrUnsupportedInput
			}
			k := uint32(m.Keysyms[i*stride+j])
			if k == 0 {
				continue
			}
			old, ok := codes[k]
			if !ok || old.shift && j == 0 {
				codes[k] = mapped{key: byte(int(setup.MinKeycode) + i), shift: j == 1}
			}
		}
	}
	mod, e := xproto.GetModifierMapping(c).Reply()
	if e != nil || mod == nil {
		return nil, desktop.ErrUnsupportedInput
	}
	modifiers := map[byte]uint16{}
	nk := int(mod.KeycodesPerModifier)
	if len(mod.Keycodes) < 8*nk {
		return nil, desktop.ErrUnsupportedInput
	}
	for i := 0; i < 8; i++ {
		for j := 0; j < nk; j++ {
			if k := mod.Keycodes[i*nk+j]; k != 0 {
				modifiers[byte(k)] |= uint16(1) << i
			}
		}
	}
	return &windowInput{conn: c, w: w, codes: codes, held: make(map[uint32]byte), modifiers: modifiers}, nil
}
func (w *windowInput) state() uint16 {
	var state uint16
	for _, k := range w.held {
		state |= w.modifiers[k]
	}
	for i := 0; i < 5; i++ {
		if w.buttons&(1<<i) != 0 {
			state |= 1 << uint(i+8)
		}
	}
	return state
}
func (w *windowInput) location(g targetNativeGeometry, pos image.Point) (x, y, rx, ry int16, e error) {
	if !pos.In(image.Rectangle{Max: g.rect.Size()}) {
		return 0, 0, 0, 0, desktop.ErrUnsupportedInput
	}
	root := pos.Add(g.rect.Min)
	if pos.X > 32767 || pos.Y > 32767 || root.X < -32768 || root.Y < -32768 || root.X > 32767 || root.Y > 32767 {
		return 0, 0, 0, 0, desktop.ErrUnsupportedInput
	}
	return int16(pos.X), int16(pos.Y), int16(root.X), int16(root.Y), nil
}
func (w *windowInput) send(ctx context.Context, g targetNativeGeometry, e desktop.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	attrs, err := xproto.GetWindowAttributes(w.conn, w.w).Reply()
	if err != nil || attrs == nil {
		return desktop.ErrUnsupportedInput
	}
	listeners := attrs.AllEventMasks
	switch e.Kind {
	case desktop.Key:
		k, held := w.held[e.Keysym]
		if !held {
			if !e.Down {
				return nil
			}
			m, ok := w.codes[e.Keysym]
			if !ok || m.shift && w.state()&xproto.KeyButMaskShift == 0 {
				return desktop.ErrUnsupportedInput
			}
			k = m.key
			for _, prev := range w.held {
				if prev == k {
					return desktop.ErrControlBusy
				}
			}
		}
		x, y, rx, ry, err := w.location(g, w.pos)
		if err != nil {
			return err
		}
		ev := xproto.KeyPressEvent{Detail: xproto.Keycode(k), Event: w.w, Root: g.root, RootX: rx, RootY: ry, EventX: x, EventY: y, State: w.state(), SameScreen: true}
		mask := uint32(xproto.EventMaskKeyPress)
		b := ev.Bytes()
		if !e.Down {
			mask = xproto.EventMaskKeyRelease
			b = xproto.KeyReleaseEvent(ev).Bytes()
		}
		if listeners&mask == 0 {
			return desktop.ErrUnsupportedInput
		}
		if err = xproto.SendEventChecked(w.conn, false, w.w, mask, string(b)).Check(); err != nil {
			return err
		}
		if e.Down {
			w.held[e.Keysym] = k
		} else {
			delete(w.held, e.Keysym)
		}
		return nil
	case desktop.Pointer:
		x, y, rx, ry, err := w.location(g, e.Position)
		if err != nil {
			return err
		}
		ev := xproto.MotionNotifyEvent{Event: w.w, Root: g.root, RootX: rx, RootY: ry, EventX: x, EventY: y, State: w.state(), SameScreen: true}
		mask := uint32(xproto.EventMaskPointerMotion)
		if w.buttons&31 != 0 {
			mask |= xproto.EventMaskButtonMotion
		}
		var buttonChanges = e.Buttons ^ w.buttons
		if buttonChanges != 0 {
			for i := 0; i < 7; i++ {
				bit := uint8(1 << i)
				if buttonChanges&bit == 0 {
					continue
				}
				needed := uint32(xproto.EventMaskButtonRelease)
				if e.Buttons&bit != 0 {
					needed = xproto.EventMaskButtonPress
				}
				if listeners&needed == 0 {
					return desktop.ErrUnsupportedInput
				}
			}
		}
		if listeners&mask != 0 {
			if err = xproto.SendEventChecked(w.conn, false, w.w, mask, string(ev.Bytes())).Check(); err != nil {
				return err
			}
		} else if buttonChanges == 0 {
			return desktop.ErrUnsupportedInput
		}
		w.pos = e.Position
		for i := 0; i < 7; i++ {
			bit := uint8(1 << i)
			old, want := w.buttons&bit != 0, e.Buttons&bit != 0
			if old == want {
				continue
			}
			button := xproto.ButtonPressEvent{Detail: xproto.Button(i + 1), Event: w.w, Root: g.root, RootX: rx, RootY: ry, EventX: x, EventY: y, State: w.state(), SameScreen: true}
			mask := uint32(xproto.EventMaskButtonPress)
			b := button.Bytes()
			if !want {
				mask = xproto.EventMaskButtonRelease
				b = xproto.ButtonReleaseEvent(button).Bytes()
			}
			if err = xproto.SendEventChecked(w.conn, false, w.w, mask, string(b)).Check(); err != nil {
				return err
			}
			if want {
				w.buttons |= bit
			} else {
				w.buttons &^= bit
			}
		}
		return nil
	default:
		return desktop.ErrUnsupportedInput
	}
}
func (d *windowSource) sendLocked(ctx context.Context, e desktop.Event) error {
	if d.input == nil || d.failed != nil {
		return desktop.ErrUnsupportedInput
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// XIDs can be recycled immediately. A short local server transaction
	// makes the lifetime/geometry check and event submission indivisible
	// from other X clients' destroy/recreate requests. No capture occurs
	// during this lock. Connection close also releases the server grab.
	if err := xproto.GrabServerChecked(d.conn).Check(); err != nil {
		return err
	}
	defer func() { _ = xproto.UngrabServerChecked(d.conn).Check() }()
	g, err := d.geometryLocked()
	if err != nil {
		return err
	}
	if g.rect.Size() != d.initialSize || d.meta.Input == (desktop.TargetInputCapabilities{}) {
		return desktop.ErrStaleInputGeometry
	}
	if e.Kind == desktop.Key && e.Down && d.mappingChanged {
		if _, held := d.input.held[e.Keysym]; !held {
			if len(d.input.held) != 0 {
				return desktop.ErrUnsupportedInput
			}
			fresh, e := newWindowInput(d.conn, d.window)
			if e != nil {
				return e
			}
			fresh.buttons = d.input.buttons
			fresh.pos = d.input.pos
			d.input = fresh
			d.mappingChanged = false
		}
	}
	if e.Kind == desktop.Key && !d.meta.Input.Keys || e.Kind == desktop.Pointer && !d.meta.Input.Pointer {
		return desktop.ErrUnsupportedInput
	}
	return d.input.send(ctx, g, e)
}
func (d *windowSource) resetLocked(ctx context.Context) error {
	w := d.input
	if w == nil || d.failed != nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := xproto.GrabServerChecked(d.conn).Check(); err != nil {
		return err
	}
	defer func() { _ = xproto.UngrabServerChecked(d.conn).Check() }()
	g, err := d.geometryLocked()
	if err != nil {
		return err
	}
	// Never reset an unrelated pointer/keyboard. Release only the targeted
	// events delivered by this sink, and clamp the last local point after
	// target resize. A destroyed native window needs no further release.
	if !w.pos.In(image.Rectangle{Max: g.rect.Size()}) {
		w.pos = image.Point{}
	}
	var errs []error
	for k := range w.held {
		errs = append(errs, w.send(ctx, g, desktop.Event{Kind: desktop.Key, Keysym: k}))
	}
	if w.buttons != 0 {
		errs = append(errs, w.send(ctx, g, desktop.Event{Kind: desktop.Pointer, Position: w.pos}))
	}
	return errors.Join(errs...)
}
