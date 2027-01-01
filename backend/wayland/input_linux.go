//go:build linux && !android

package wayland

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
)

type controller struct {
	mu           sync.Mutex
	d            *captured
	keyboard     *keyboard
	ptrID, kbdID uint32
	textID       uint32
	keys         map[uint32]bool
	heldSymbols  map[uint32]uint32
	physicalHeld map[desktop.KeyUsage]uint32
	buttons      uint8
	scrollAxes   uint8
	closed       bool
	start        time.Time
}

func newController(d *captured) (c *controller, err error) {
	r := d.registry
	w := r.wire
	if !r.has(pointerIface, 2) || !r.has(keyboardIface, 1) || !r.has("wl_seat", 1) {
		return nil, fmt.Errorf("wayland: input requested but compositor lacks output-mapped virtual pointer v2, virtual keyboard v1 or seat")
	}
	c = &controller{d: d, keys: make(map[uint32]bool), heldSymbols: make(map[uint32]uint32), physicalHeld: make(map[desktop.KeyUsage]uint32), start: time.Now()}
	target := c
	defer func() {
		if err != nil {
			target.dispose()
			c = nil
		}
	}()
	if c.keyboard, err = newKeyboard(); err != nil {
		return c, err
	}
	seat, e := r.one("wl_seat", 1, 1)
	if e != nil {
		return c, e
	}
	pm, e := r.one(pointerIface, 2, 2)
	if e != nil {
		return c, e
	}
	km, e := r.one(keyboardIface, 1, 1)
	if e != nil {
		return c, e
	}
	c.ptrID = w.alloc()
	if e = w.send(pm, 2, words(seat, d.outputID, c.ptrID)); e != nil {
		return c, e
	}
	c.kbdID = w.alloc()
	if e = w.send(km, 0, words(seat, c.kbdID)); e != nil {
		return c, e
	}
	if e = c.keyboard.publishKeymap(w, c.kbdID); e != nil {
		return c, e
	}
	// Allocate the dedicated text keyboard during initialization, before
	// the capture dispatch goroutine starts. Never race the wire ID pool.
	c.textID = w.alloc()
	if e = w.send(km, 0, words(seat, c.textID)); e != nil {
		return c, e
	}
	return c, nil
}
func (c *controller) dispose() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keyboard != nil {
		c.keyboard.close()
		c.keyboard = nil
	}
}
func (c *controller) time() uint32 { return uint32(time.Since(c.start) / time.Millisecond) }
func (c *controller) send(id uint32, op uint16, b message) error {
	return c.d.registry.wire.send(id, op, b)
}
func (c *controller) key(code uint32, down bool) error {
	if c.keys[code] == down {
		return nil
	}
	state := uint32(0)
	if down {
		state = 1
	}
	if e := c.send(c.kbdID, 1, words(c.time(), code, state)); e != nil {
		return e
	}
	// XKB code uses evdev + 8. Track only keys synthesized by this controller.
	if down {
		c.keys[code] = true
	} else {
		delete(c.keys, code)
	}
	c.keyboard.updateKey(c.keyboard.state, code+8, state)
	return c.send(c.kbdID, 2, c.keyboard.modifiers())
}
func (c *controller) physical(ctx context.Context, usage desktop.KeyUsage, down bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	if c.closed {
		return fmt.Errorf("wayland: input closed")
	}
	if code, held := c.physicalHeld[usage]; held {
		if down {
			return nil
		}
		err := c.key(code, false)
		if !c.keys[code] {
			delete(c.physicalHeld, usage)
		}
		return err
	}
	if !down {
		return nil
	}
	code, ok := inputcodes.HIDToEvdev(usage)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	if c.keys[code] {
		return desktop.ErrControlBusy
	}
	err := c.key(code, true)
	if c.keys[code] {
		c.physicalHeld[usage] = code
	}
	return err
}

var mouseCodes = [3]uint32{0x110, 0x112, 0x111}

func (c *controller) input(ctx context.Context, e desktop.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.closed {
		return fmt.Errorf("wayland: input closed")
	}
	switch e.Kind {
	case desktop.Key:
		if code, ok := c.heldSymbols[e.Keysym]; ok {
			if e.Down {
				return nil
			}
			if err := c.key(code, false); err != nil {
				return err
			}
			delete(c.heldSymbols, e.Keysym)
			return nil
		}
		if !e.Down {
			return nil
		}
		m, ok := c.keyboard.symbols[e.Keysym]
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		if m.shift && !c.keys[42] && !c.keys[54] {
			return desktop.ErrUnsupportedInput
		}
		if c.keys[m.code] {
			return desktop.ErrControlBusy
		}
		err := c.key(m.code, true)
		if c.keys[m.code] {
			c.heldSymbols[e.Keysym] = m.code
		}
		return err
	case desktop.Scroll:
		return c.scroll(e)
	case desktop.Pointer:
		if e.Buttons&0x80 != 0 {
			return desktop.ErrUnsupportedInput
		}
		c.d.sizeMu.RLock()
		size := c.d.size
		c.d.sizeMu.RUnlock()
		if e.Position.X < 0 || e.Position.Y < 0 || e.Position.X >= size.X || e.Position.Y >= size.Y {
			return desktop.ErrUnsupportedInput
		}
		timestamp := c.time()
		if err := c.send(c.ptrID, 1, words(timestamp, uint32(e.Position.X), uint32(e.Position.Y), uint32(size.X), uint32(size.Y))); err != nil {
			return err
		}
		for i, code := range mouseCodes {
			bit := uint8(1 << i)
			old, want := c.buttons&bit != 0, e.Buttons&bit != 0
			if old == want {
				continue
			}
			state := uint32(0)
			if want {
				state = 1
			}
			if err := c.send(c.ptrID, 2, words(timestamp, code, state)); err != nil {
				return err
			}
			if want {
				c.buttons |= bit
			} else {
				c.buttons &^= bit
			}
		}
		// RFB scroll bits are transient button presses. Emit one discrete wheel
		// step on rising edges, not held repeats or a fake mouse button event.
		for i := 3; i < 7; i++ {
			bit := uint8(1 << i)
			if e.Buttons&bit != 0 && c.buttons&bit == 0 {
				axis := uint32(0)
				if i >= 5 {
					axis = 1
				}
				step := int32(1)
				if i == 3 || i == 5 {
					step = -1
				}
				if err := c.send(c.ptrID, 5, words(0)); err != nil {
					return err
				} // wheel source
				if err := c.send(c.ptrID, 7, words(timestamp, axis, uint32(step*15*256), uint32(step))); err != nil {
					return err
				}
			}
		}
		c.buttons = (c.buttons & 7) | (e.Buttons & 0x78)
		return c.send(c.ptrID, 4, nil)
	default:
		return desktop.ErrUnsupportedInput
	}
}
func (c *controller) reset(ctx context.Context, closing bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if closing {
		c.closed = true
	}
	var all []error
	if c.scrollAxes != 0 {
		if err := c.finishScroll(c.time()); err != nil {
			all = append(all, err)
		}
	}
	for code := range c.keys {
		if e := ctx.Err(); e != nil {
			all = append(all, e)
			break
		}
		if e := c.key(code, false); e != nil {
			all = append(all, e)
		}
	}
	for sym, code := range c.heldSymbols {
		if !c.keys[code] {
			delete(c.heldSymbols, sym)
		}
	}
	for usage, code := range c.physicalHeld {
		if !c.keys[code] {
			delete(c.physicalHeld, usage)
		}
	}
	for i, code := range mouseCodes {
		if e := ctx.Err(); e != nil {
			all = append(all, e)
			break
		}
		bit := uint8(1 << i)
		if c.buttons&bit != 0 {
			if e := c.send(c.ptrID, 2, words(c.time(), code, 0)); e != nil {
				all = append(all, e)
			} else {
				c.buttons &^= bit
			}
		}
	}
	if e := ctx.Err(); e == nil {
		all = append(all, c.send(c.ptrID, 4, nil))
	}
	c.buttons &= 7
	return errors.Join(all...)
}

func (c *controller) finishScroll(timestamp uint32) error {
	for axis := uint32(0); axis < 2; axis++ {
		if c.scrollAxes&(1<<axis) != 0 {
			if err := c.send(c.ptrID, 6, words(timestamp, axis)); err != nil {
				return err
			}
		}
	}
	if err := c.send(c.ptrID, 4, nil); err != nil {
		return err
	}
	c.scrollAxes = 0
	return nil
}
func (c *controller) scroll(e desktop.Event) error {
	if err := e.ValidateScroll(); err != nil {
		return err
	}
	if e.ScrollUnit != desktop.ScrollPixels {
		return desktop.ErrUnsupportedInput
	}
	c.d.sizeMu.RLock()
	size := c.d.size
	c.d.sizeMu.RUnlock()
	if !e.Position.In(image.Rectangle{Max: size}) {
		return desktop.ErrUnsupportedInput
	}
	timestamp := c.time()
	if e.ScrollX != 0 || e.ScrollY != 0 {
		if err := c.send(c.ptrID, 1, words(timestamp, uint32(e.Position.X), uint32(e.Position.Y), uint32(size.X), uint32(size.Y))); err != nil {
			return err
		}
		if err := c.send(c.ptrID, 5, words(1)); err != nil {
			return err
		} // finger source
		for axis, delta := range []int32{e.ScrollY, e.ScrollX} {
			if delta != 0 {
				c.scrollAxes |= 1 << axis
				if err := c.send(c.ptrID, 3, words(timestamp, uint32(axis), uint32(delta*256))); err != nil {
					return err
				}
			}
		}
		if err := c.send(c.ptrID, 4, nil); err != nil {
			return err
		}
	}
	if e.ScrollEnd && c.scrollAxes != 0 {
		return c.finishScroll(timestamp)
	}
	return nil
}
