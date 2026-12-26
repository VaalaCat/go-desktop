//go:build linux && !android

package x11

import (
	"context"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
	"sync"
)

type mapped struct {
	key   byte
	shift bool
}
type controller struct {
	mu                       sync.Mutex
	conn                     *xgb.Conn
	root                     xproto.Window
	codes                    map[uint32]mapped
	held                     map[uint32]byte
	physicalHeld             map[desktop.KeyUsage]byte
	transientHeld            map[byte]bool
	xkb                      byte
	buttons                  uint8
	closed                   bool
	allowTemporaryTextKeymap bool
	textKeymap               map[byte]keyLease
}

func newController(c *xgb.Conn, root xproto.Window) (*controller, error) {
	setup := xproto.Setup(c)
	n := int(setup.MaxKeycode) - int(setup.MinKeycode) + 1
	if n <= 0 || n > 255 {
		return nil, fmt.Errorf("x11: invalid keyboard range")
	}
	m, e := xproto.GetKeyboardMapping(c, setup.MinKeycode, byte(n)).Reply()
	if e != nil {
		return nil, e
	}
	if m == nil || m.KeysymsPerKeycode == 0 {
		return nil, fmt.Errorf("x11: keyboard mapping unavailable")
	}
	codes := make(map[uint32]mapped)
	stride := int(m.KeysymsPerKeycode)
	for i := 0; i < n; i++ {
		for j := 0; j < min(stride, 2); j++ {
			if i*stride+j >= len(m.Keysyms) {
				return nil, fmt.Errorf("x11: invalid keyboard mapping")
			}
			sym := uint32(m.Keysyms[i*stride+j])
			if sym != 0 {
				if old, ok := codes[sym]; !ok || old.shift && j == 0 {
					codes[sym] = mapped{key: byte(int(setup.MinKeycode) + i), shift: j == 1}
				}
			}
		}
	}
	opcode, _ := xkbOpen(c)
	return &controller{conn: c, root: root, codes: codes, held: make(map[uint32]byte), physicalHeld: make(map[desktop.KeyUsage]byte), transientHeld: make(map[byte]bool), xkb: opcode}, nil
}
func (c *controller) fake(typ, detail byte, x, y int16) error {
	return xtest.FakeInputChecked(c.conn, typ, detail, 0, c.root, x, y, 0).Check()
}
func (c *controller) input(ctx context.Context, e desktop.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("x11: controller closed")
	}
	if x := ctx.Err(); x != nil {
		return x
	}
	switch e.Kind {
	case desktop.Key:
		if key, ok := c.held[e.Keysym]; ok {
			if e.Down {
				return c.fake(xproto.KeyPress, key, 0, 0)
			}
			if x := c.fake(xproto.KeyRelease, key, 0, 0); x != nil {
				return x
			}
			delete(c.held, e.Keysym)
			return nil
		}
		if !e.Down {
			return nil
		}
		m, ok := c.codes[e.Keysym]
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		if m.shift {
			_, l := c.held[0xffe1]
			_, r := c.held[0xffe2]
			_, pl := c.physicalHeld[desktop.KeyUsageLeftShift]
			_, pr := c.physicalHeld[desktop.KeyUsageRightShift]
			if !l && !r && !pl && !pr {
				return desktop.ErrUnsupportedInput
			}
		}
		if c.keyHeld(m.key) {
			return desktop.ErrControlBusy
		}
		if x := c.ensureReleased(m.key); x != nil {
			return x
		}
		if x := c.fake(xproto.KeyPress, m.key, 0, 0); x != nil {
			return x
		}
		c.held[e.Keysym] = m.key
		return nil
	case desktop.Pointer:
		g, x := xproto.GetGeometry(c.conn, xproto.Drawable(c.root)).Reply()
		if x != nil {
			return x
		}
		if g == nil || e.Position.X < 0 || e.Position.Y < 0 || e.Position.X >= min(int(g.Width), 32768) || e.Position.Y >= min(int(g.Height), 32768) {
			return desktop.ErrUnsupportedInput
		}
		if x = c.fake(xproto.MotionNotify, 0, int16(e.Position.X), int16(e.Position.Y)); x != nil {
			return x
		}
		for i := 0; i < 7; i++ {
			bit := uint8(1 << i)
			old, want := c.buttons&bit != 0, e.Buttons&bit != 0
			if old == want {
				continue
			}
			typ := byte(xproto.ButtonRelease)
			if want {
				typ = xproto.ButtonPress
			}
			if x = c.fake(typ, byte(i+1), 0, 0); x != nil {
				return x
			}
			if want {
				c.buttons |= bit
			} else {
				c.buttons &^= bit
			}
		}
		return nil
	default:
		return desktop.ErrUnsupportedInput
	}
}
func (c *controller) reset(ctx context.Context, closeNow bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if closeNow {
		c.closed = true
	}
	var errs []error
	for sym, k := range c.held {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if e := c.fake(xproto.KeyRelease, k, 0, 0); e != nil {
			errs = append(errs, e)
		} else {
			delete(c.held, sym)
		}
	}
	for u, k := range c.physicalHeld {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if e := c.fake(xproto.KeyRelease, k, 0, 0); e != nil {
			errs = append(errs, e)
		} else {
			delete(c.physicalHeld, u)
		}
	}
	for k := range c.transientHeld {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if e := c.fake(xproto.KeyRelease, k, 0, 0); e != nil {
			errs = append(errs, e)
		} else {
			delete(c.transientHeld, k)
		}
	}
	for i := 0; i < 7; i++ {
		bit := uint8(1 << i)
		if c.buttons&bit != 0 {
			if e := c.fake(xproto.ButtonRelease, byte(i+1), 0, 0); e != nil {
				errs = append(errs, e)
			} else {
				c.buttons &^= bit
			}
		}
	}
	// Only restore after releasing our own transient keys. If an external
	// remap occurred, restoreTextKeymap refuses to overwrite it.
	if len(c.transientHeld) == 0 {
		errs = append(errs, c.restoreTextKeymap())
	} else if len(c.textKeymap) > 0 {
		errs = append(errs, fmt.Errorf("x11: cannot release text keymap while synthesized key held"))
	}
	return errors.Join(errs...)
}
