//go:build linux && !android

package portal

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/godbus/dbus/v5"
)

type keyEvent struct {
	physical bool
	code     int32
}
type controlled struct {
	*captured
	inputMu         sync.Mutex
	keys            map[keyEvent]bool
	buttons         uint8
	touches         map[uint32]uint32
	touchGeneration uint64
	scrollActive    bool
	closed          bool
	once            sync.Once
	err             error
}

func (d *controlled) notify(ctx context.Context, method string, args ...any) error {
	return d.notifyOptions(ctx, method, map[string]dbus.Variant{}, args...)
}
func (d *controlled) notifyOptions(ctx context.Context, method string, options map[string]dbus.Variant, args ...any) error {
	d.mu.Lock()
	failure := d.failure
	d.mu.Unlock()
	if failure != nil {
		return failure
	}
	all := append([]any{d.session.handle, options}, args...)
	return d.session.bus.CallWithContext(ctx, ifaceRD+"."+method, 0, all...).Err
}
func (d *controlled) key(ctx context.Context, k keyEvent, down bool) error {
	if d.keys[k] == down {
		return nil
	}
	method := "NotifyKeyboardKeysym"
	if k.physical {
		method = "NotifyKeyboardKeycode"
	}
	state := uint32(0)
	if down {
		state = 1
	}
	if e := d.notify(ctx, method, k.code, state); e != nil {
		return e
	}
	if down {
		d.keys[k] = true
	} else {
		delete(d.keys, k)
	}
	return nil
}
func (d *controlled) KeyPhysical(ctx context.Context, usage desktop.KeyUsage, down bool) error {
	d.inputMu.Lock()
	defer d.inputMu.Unlock()
	if d.closed {
		return fmt.Errorf("portal: input closed")
	}
	code, ok := inputcodes.HIDToEvdev(usage)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return d.key(ctx, keyEvent{physical: true, code: int32(code)}, down)
}

var mouse = [3]int32{0x110, 0x112, 0x111}

func (d *controlled) Input(ctx context.Context, e desktop.Event) error {
	d.inputMu.Lock()
	defer d.inputMu.Unlock()
	if d.closed {
		return fmt.Errorf("portal: input closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch e.Kind {
	case desktop.Key:
		if e.Keysym == 0 || e.Keysym > 0x7fffffff {
			return desktop.ErrUnsupportedInput
		}
		return d.key(ctx, keyEvent{code: int32(e.Keysym)}, e.Down)
	case desktop.Scroll:
		return d.scroll(ctx, e)
	case desktop.Pointer:
		if e.Buttons&0x80 != 0 {
			return desktop.ErrUnsupportedInput
		}
		d.mu.Lock()
		size, logical := d.size, d.logical
		d.mu.Unlock()
		if !e.Position.In(image.Rectangle{Max: size}) {
			return desktop.ErrUnsupportedInput
		}
		if logical == (image.Point{}) {
			return desktop.ErrUnsupportedInput
		}
		x := float64(e.Position.X) * float64(logical.X) / float64(size.X)
		y := float64(e.Position.Y) * float64(logical.Y) / float64(size.Y)
		if err := d.notify(ctx, "NotifyPointerMotionAbsolute", d.node, x, y); err != nil {
			return err
		}
		for i, code := range mouse {
			bit := uint8(1 << i)
			old, want := d.buttons&bit != 0, e.Buttons&bit != 0
			if old == want {
				continue
			}
			state := uint32(0)
			if want {
				state = 1
			}
			if err := d.notify(ctx, "NotifyPointerButton", code, state); err != nil {
				return err
			}
			if want {
				d.buttons |= bit
			} else {
				d.buttons &^= bit
			}
		}
		for i := 3; i < 7; i++ {
			bit := uint8(1 << i)
			if e.Buttons&bit != 0 && d.buttons&bit == 0 {
				axis := uint32(0)
				if i >= 5 {
					axis = 1
				}
				step := int32(1)
				if i == 3 || i == 5 {
					step = -1
				}
				if err := d.notify(ctx, "NotifyPointerAxisDiscrete", axis, step); err != nil {
					return err
				}
			}
		}
		d.buttons = (d.buttons & 7) | (e.Buttons & 0x78)
		return nil
	default:
		return desktop.ErrUnsupportedInput
	}
}
func (d *controlled) reset(ctx context.Context, closing bool) error {
	d.inputMu.Lock()
	defer d.inputMu.Unlock()
	if d.closed {
		return nil
	}
	if closing {
		d.closed = true
	}
	var all []error
	if d.scrollActive {
		if err := d.finishScroll(ctx); err != nil {
			all = append(all, err)
		}
	}
	if touchErr := d.resetTouchesLocked(ctx); touchErr != nil {
		// A timed-out release may have left a live compositor slot. Revoke
		// the session rather than transfer control with uncertain contacts.
		d.fail(touchErr)
		all = append(all, touchErr)
	}
	for k := range d.keys {
		if e := ctx.Err(); e != nil {
			all = append(all, e)
			break
		}
		if e := d.key(ctx, k, false); e != nil {
			all = append(all, e)
		}
	}
	for i, code := range mouse {
		if e := ctx.Err(); e != nil {
			all = append(all, e)
			break
		}
		bit := uint8(1 << i)
		if d.buttons&bit != 0 {
			if e := d.notify(ctx, "NotifyPointerButton", code, uint32(0)); e != nil {
				all = append(all, e)
			} else {
				d.buttons &^= bit
			}
		}
	}
	d.buttons &= 7
	return errors.Join(all...)
}
func (d *controlled) ResetInput(ctx context.Context) error { return d.reset(ctx, false) }
func (d *controlled) Close() error {
	d.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		d.err = errors.Join(d.reset(ctx, true), d.captured.Close())
	})
	return d.err
}

var _ desktop.PhysicalKeySink = (*controlled)(nil)
var _ desktop.InputSink = (*controlled)(nil)

func (d *controlled) ScrollCapabilities() desktop.ScrollUnit { return desktop.ScrollPixels }
func (d *controlled) finishScroll(ctx context.Context) error {
	if !d.scrollActive {
		return nil
	}
	err := d.notifyOptions(ctx, "NotifyPointerAxis", map[string]dbus.Variant{"finish": dbus.MakeVariant(true)}, float64(0), float64(0))
	if err == nil {
		d.scrollActive = false
	}
	return err
}
func (d *controlled) scroll(ctx context.Context, e desktop.Event) error {
	if err := e.ValidateScroll(); err != nil {
		return err
	}
	if e.ScrollUnit != desktop.ScrollPixels {
		return desktop.ErrUnsupportedInput
	}
	d.mu.Lock()
	size, logical := d.size, d.logical
	d.mu.Unlock()
	if !e.Position.In(image.Rectangle{Max: size}) || logical.X <= 0 || logical.Y <= 0 {
		return desktop.ErrUnsupportedInput
	}
	if e.ScrollX != 0 || e.ScrollY != 0 {
		x := float64(e.Position.X) * float64(logical.X) / float64(size.X)
		y := float64(e.Position.Y) * float64(logical.Y) / float64(size.Y)
		if err := d.notify(ctx, "NotifyPointerMotionAbsolute", d.node, x, y); err != nil {
			return err
		}
		d.scrollActive = true
		if err := d.notify(ctx, "NotifyPointerAxis", float64(e.ScrollX), float64(e.ScrollY)); err != nil {
			return err
		}
	}
	if e.ScrollEnd {
		return d.finishScroll(ctx)
	}
	return nil
}
