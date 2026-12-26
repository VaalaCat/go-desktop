package rdp

import (
	"fmt"
	"github.com/VaalaCat/go-desktop/protocol/rdp/internal/rdpei"
)

// WithDigitizer enables the standard input dynamic channel only when the
// host explicitly supplies a virtual or physical touch input source.
func WithDigitizer(max uint16) Option {
	return func(c *Client) { c.digitizerMax = min(max, 256) }
}
func (c *Client) handleDigitizer(p []byte) error {
	k, b, e := rdpei.Header(p)
	if e != nil {
		return e
	}
	switch k {
	case rdpei.ServerReady:
		if c.digitizerVersion != 0 {
			return rdpei.ErrWire
		}
		v, e := rdpei.ReadServerReady(p)
		if e != nil {
			return e
		}
		v = min(v, rdpei.V200) // single pen, no multipen feature
		if e = c.dvcSend(rdpei.Channel, rdpei.MakeClientReady(v, c.digitizerMax)); e != nil {
			return e
		}
		c.digitizerVersion = v
	case rdpei.Suspend, rdpei.Resume:
		if len(b) != 0 || c.digitizerVersion == 0 {
			return rdpei.ErrWire
		}
		c.digitizerSuspended = k == rdpei.Suspend
		c.digitizerEpoch++
	default:
		return rdpei.ErrWire
	}
	return nil
}
func (c *Client) DigitizerReady() (max uint16, pen bool, epoch uint64) {
	if c.digitizerVersion == 0 || c.digitizerSuspended || !c.dvcChannelOpen(rdpei.Channel) {
		return 0, false, c.digitizerEpoch
	}
	return c.digitizerMax, c.digitizerVersion >= rdpei.V200, c.digitizerEpoch
}
func (c *Client) SendDigitizer(k uint16, cs []rdpei.Contact) error {
	max, pen, _ := c.DigitizerReady()
	if max == 0 || k == rdpei.Touch && len(cs) > int(max) || k == rdpei.Pen && !pen {
		return fmt.Errorf("rdpei: input channel not ready")
	}
	p, e := rdpei.Encode(k, cs)
	if e != nil {
		return e
	}
	return c.dvcSend(rdpei.Channel, p)
}
