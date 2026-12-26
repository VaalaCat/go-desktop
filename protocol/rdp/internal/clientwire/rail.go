package rdp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/protocol/rdp/rail"
	"github.com/gen2brain/rdp/mcs"
	"image"
)

var railLE = binary.LittleEndian

type railClientState struct {
	alias                      string
	caps                       rail.Capabilities
	handshaken, accepted, open bool
	window                     rail.WindowState
}

func WithRemoteApp(alias string) Option {
	return func(c *Client) { c.rail = &railClientState{alias: alias} }
}
func (c *Client) railChannels() []mcs.ChannelDef {
	// No clipboard, drive, audio, display control or GFX channels on the fixed
	// classic RemoteApp route. Channel requests cannot silently downgrade.
	return []mcs.ChannelDef{{Name: channelRail, Options: channelOptionInitialized | channelOptionEncryptRDP | channelOptionShowProtocol}}
}
func (c *Client) railClientInfo(b []byte) {
	railLE.PutUint32(b[4:], railLE.Uint32(b[4:])|rail.InfoRail)
}
func (c *Client) railConfirmActive(b []byte) []byte {
	caps := rail.Capabilities{RemotePrograms: rail.RemoteProgramsSupported, WindowLevel: rail.WindowLevelSupportedEx}
	if c.rail.caps.RemotePrograms&rail.HandshakeExSupported != 0 {
		caps.RemotePrograms |= rail.HandshakeExSupported
	}
	// The upstream constructor returns a canonical share-control message whose
	// length, lengthCombinedCapabilities and count are explicitly patched.
	countAt := 16 + int(railLE.Uint16(b[12:]))
	for _, cap := range []struct {
		typ  uint16
		body []byte
	}{{rail.CapabilityRemotePrograms, caps.RemoteProgramsBody()}, {rail.CapabilityWindow, caps.WindowBody()}} {
		b = railLE.AppendUint16(b, cap.typ)
		b = railLE.AppendUint16(b, uint16(len(cap.body)+4))
		b = append(b, cap.body...)
		railLE.PutUint16(b[14:], railLE.Uint16(b[14:])+uint16(len(cap.body)+4))
		railLE.PutUint16(b[countAt:], railLE.Uint16(b[countAt:])+1)
	}
	railLE.PutUint16(b, uint16(len(b)))
	return b
}
func (c *Client) railSend(p rail.PDU) error {
	b, e := p.MarshalBinary()
	if e != nil {
		return e
	}
	return c.sendChannel(channelRail, b)
}
func (c *Client) railReceive(b []byte) error {
	for len(b) > 0 {
		p, rest, e := rail.ParsePDU(b)
		if e != nil {
			return e
		}
		b = rest
		switch p.Type {
		case rail.Handshake, rail.HandshakeEx:
			if c.rail.handshaken {
				return rail.ErrMalformed
			}
			h, e := rail.ParseHandshake(p)
			if e != nil {
				return e
			}
			if h.Flags&rail.HandshakeHidef != 0 {
				return errors.New("rdp: Enhanced RemoteApp unsupported")
			}
			c.rail.handshaken = true
			if e := c.railSend((rail.HandshakeMessage{Build: 6001}).PDU()); e != nil {
				return e
			}
			if e := c.railSend(rail.PDU{Type: rail.ClientStatus, Body: make([]byte, 4)}); e != nil {
				return e
			}
			req, e := (rail.ExecuteRequest{ExeOrFile: c.rail.alias}).PDU()
			if e != nil {
				return e
			}
			if e := c.railSend(req); e != nil {
				return e
			}
		case rail.ExecuteResult:
			if !c.rail.handshaken || c.rail.accepted {
				return rail.ErrMalformed
			}
			r, e := rail.ParseExecuteResult(p)
			if e != nil {
				return e
			}
			if r.ExeOrFile != c.rail.alias || r.Flags != 0 {
				return rail.ErrMalformed
			}
			if r.Result != rail.ExecOK {
				return fmt.Errorf("rdp: RemoteApp alias rejected (code %d)", r.Result)
			}
			c.rail.accepted = true
		default: // No unsupported notification, shell, IME or move/resize operation.
		}
	}
	return nil
}
func (c *Client) railOrders(b []byte) error {
	if len(b) < 2 {
		return rail.ErrMalformed
	}
	n := int(railLE.Uint16(b))
	b = b[2:]
	for i := 0; i < n; i++ {
		o, rest, e := rail.ParseWindowOrder(b)
		if e != nil {
			return e
		}
		b = rest
		if o.Window != nil {
			if !c.rail.accepted || c.rail.window.ID == 0 && !o.Window.New || c.rail.window.ID != 0 && c.rail.window.ID != o.Window.ID {
				return errors.New("rdp: multiple or unaccepted RemoteApp windows unsupported")
			}
			w := *o.Window
			r := image.Rect(int(w.X), int(w.Y), int(w.X)+int(w.Width), int(w.Y)+int(w.Height))
			if r.Empty() || !r.In(image.Rect(0, 0, int(c.width), int(c.height))) {
				return errors.New("rdp: RemoteApp window outside backing store")
			}
			c.rail.window = w
			c.rail.open = w.Show != 0 && w.Show != 2
		} else if o.Deleted != 0 {
			if o.Deleted == c.rail.window.ID {
				c.rail.open = false
				return errors.New("rdp: RemoteApp window closed")
			}
		} else if o.Desktop != nil && o.Desktop.Begin {
			c.rail.open = false
		}
	}
	if len(b) != 0 {
		return rail.ErrMalformed
	}
	return nil
}
func (c *Client) RailWindow() (rail.WindowState, bool) {
	if c.rail == nil || !c.rail.open {
		return rail.WindowState{}, false
	}
	return c.rail.window, true
}
