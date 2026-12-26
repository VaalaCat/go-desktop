package rdp

import (
	"fmt"

	"github.com/VaalaCat/go-desktop/protocol/rdp/internal/rdpei"
)

// Digitizer is initialized only for an authorized, writable desktop.
// Touch and Pen are called on the channel receive path, in frame order.
type Digitizer struct {
	MaxTouches uint16
	Touch      func([]rdpei.Contact) error
	Pen        func(rdpei.Contact) error
	Reset      func()
}
type inputChannel struct {
	d               *Digitizer
	openedOK, ready bool
	pen             bool
	max             uint16
}

func (h *inputChannel) maxMessage() int { return rdpei.MaxMessage }
func (h *inputChannel) opened(ch *dvChannel) error {
	if h.openedOK {
		return rdpei.ErrWire
	}
	h.openedOK = true
	return ch.send(rdpei.MakeServerReady(h.d.Pen != nil))
}
func (h *inputChannel) closed() {
	h.ready = false
	if h.d.Reset != nil {
		h.d.Reset()
	}
}
func (h *inputChannel) data(ch *dvChannel, p []byte) error {
	k, body, e := rdpei.Header(p)
	if e != nil {
		return e
	}
	if !h.openedOK {
		return rdpei.ErrWire
	}
	if !h.ready {
		if k != rdpei.ClientReady {
			return rdpei.ErrWire
		}
		v, n, e := rdpei.ReadClientReady(p)
		if e != nil {
			return e
		}
		h.max = min(n, h.d.MaxTouches)
		h.pen = v >= rdpei.V200 && h.d.Pen != nil
		h.ready = true
		return nil
	}
	if k == rdpei.DismissHover && len(body) == 1 {
		return nil
	} // hover-only touch is not injected
	if k != rdpei.Touch && k != rdpei.Pen {
		return rdpei.ErrWire
	}
	if k == rdpei.Pen && !h.pen {
		return rdpei.ErrWire
	}
	_, frames, e := rdpei.Decode(p)
	if e != nil {
		return e
	}
	for _, f := range frames {
		if k == rdpei.Touch {
			if len(f) > int(h.max) {
				return rdpei.ErrWire
			}
			e = h.d.Touch(f)
		} else {
			e = h.d.Pen(f[0])
		}
		if e != nil {
			h.closed()
			return fmt.Errorf("rdpei: native input: %w", e)
		}
	}
	return nil
}
