package rdp

import (
	"encoding/binary"
	"errors"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/rail"
)

// Demand Active is the server's authoritative framebuffer geometry. A
// client-requested size is a preference, not an allocation instruction.
// This also covers server-initiated changes, not just our own resize request.
func (c *Client) applyDemandActiveCapabilities(b []byte) error {
	bad := errors.New("rdp: malformed Demand Active capabilities or desktop geometry")
	le := binary.LittleEndian
	if len(b) < 12 {
		return bad
	}
	source, combined := int(le.Uint16(b[4:])), int(le.Uint16(b[6:]))
	if combined < 4 || 8+source+combined > len(b) {
		return bad
	}
	b = b[8+source : 8+source+combined]
	n := int(le.Uint16(b))
	b = b[4:]
	var width, height uint16
	var horizontalWheel, inputSeen bool
	var rc rail.Capabilities
	for i := 0; i < n; i++ {
		if len(b) < 4 {
			return bad
		}
		typ, size := le.Uint16(b), int(le.Uint16(b[2:]))
		if size < 4 || size > len(b) {
			return bad
		}
		payload := b[4:size]
		b = b[size:]
		switch typ {
		case 2: // TS_BITMAP_CAPABILITYSET
			if len(payload) < 12 || width != 0 {
				return bad
			}
			width, height = le.Uint16(payload[8:]), le.Uint16(payload[10:])
			if width == 0 || height == 0 || int64(width)*int64(height) > frame.DefaultMaxPixels {
				return bad
			}
		case 13: // TS_INPUT_CAPABILITYSET
			if len(payload) < 2 || inputSeen {
				return bad
			}
			inputSeen = true
			horizontalWheel = le.Uint16(payload)&0x0100 != 0
		case rail.CapabilityRemotePrograms, rail.CapabilityWindow:
			if c.rail != nil {
				if e := rc.Parse(typ, payload); e != nil {
					return e
				}
			}
		}
	}
	if len(b) != 0 || width == 0 {
		return bad
	}
	if c.rail != nil {
		if rc.RemotePrograms&rail.RemoteProgramsSupported == 0 || rc.WindowLevel != rail.WindowLevelSupportedEx {
			return errors.New("rdp: peer lacks classic RemoteApp capabilities")
		}
		c.rail.caps = rc
	}
	c.width, c.height = width, height
	c.hwheel.Store(horizontalWheel)
	return nil
}
