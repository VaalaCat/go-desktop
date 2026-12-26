package client

import (
	"errors"
	"image"
	"net"

	"github.com/VaalaCat/go-desktop/frame"
)

// RequestResize sends one MS-RDPEDISP single-monitor layout request over
// the negotiated DisplayControl channel. It does not mean the host accepted
// the requested size: the host may ignore it or choose another supported
// mode. Keep pumping ReadFrame and observe the actual frame geometry.
func (c *Client) RequestResize(size image.Point) error {
	w, h := size.X, size.Y
	if w < 200 || w > 8192 || h < 200 || h > 8192 || w&1 != 0 || int64(w)*int64(h) > frame.DefaultMaxPixels {
		return errors.New("rdp: invalid requested display size")
	}
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	if c.closed.Load() {
		return net.ErrClosed
	}
	if e := c.cancelDigitizerLocked(); e != nil {
		return e
	}
	return c.c.Resize(uint16(w), uint16(h))
}
