//go:build linux && !android

package x11

import (
	"context"
	"fmt"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb/xproto"
)

func (c *controller) keyHeld(k byte) bool {
	if c.transientHeld[k] {
		return true
	}
	for _, code := range c.held {
		if code == k {
			return true
		}
	}
	for _, code := range c.physicalHeld {
		if code == k {
			return true
		}
	}
	return false
}
func (c *controller) ensureReleased(k byte) error {
	r, e := xproto.QueryKeymap(c.conn).Reply()
	if e != nil {
		return e
	}
	if r == nil || len(r.Keys) != 32 {
		return fmt.Errorf("x11: keyboard state unavailable")
	}
	if r.Keys[k/8]&(1<<(k%8)) != 0 {
		return desktop.ErrControlBusy
	}
	return nil
}
func (c *controller) physical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	if c.closed {
		return fmt.Errorf("x11: controller closed")
	}
	if k, ok := c.physicalHeld[u]; ok {
		if down {
			return nil
		}
		if e := c.fake(xproto.KeyRelease, k, 0, 0); e != nil {
			return e
		}
		delete(c.physicalHeld, u)
		return nil
	}
	if !down {
		return nil
	}
	// Fresh key names on each new press: a layout reconfiguration need
	// not keep the same numeric keycodes. Release uses the pressed code.
	names, e := xkbNames(c.conn, c.xkb)
	if e != nil {
		return e
	}
	k, ok := names[u]
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	if c.keyHeld(k) {
		return desktop.ErrControlBusy
	}
	if e = c.ensureReleased(k); e != nil {
		return e
	}
	if e = c.fake(xproto.KeyPress, k, 0, 0); e != nil {
		return e
	}
	c.physicalHeld[u] = k
	return nil
}
func (d *controlled) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	return d.input.physical(ctx, u, down)
}

var _ desktop.PhysicalKeySink = (*controlled)(nil)
