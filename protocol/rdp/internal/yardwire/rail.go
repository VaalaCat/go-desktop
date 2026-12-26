package rdp

import (
	"encoding/binary"
	"errors"
	"io"
	"sync/atomic"

	"github.com/VaalaCat/go-desktop/protocol/rdp/rail"
)

const railWindowID = 1

// RemoteApp selects an already-open, authorized source. Title must read only
// the granted target, after NewSession has authenticated and opened it.
type RemoteApp struct {
	Alias string
	Title func() string
}
type railHandler struct {
	c                                                 *conn
	vc                                                *vchannel
	confirmed, extended, handshaken, status, executed bool
	ready                                             atomic.Bool
}

func (r *railHandler) send(p rail.PDU) error {
	b, e := p.MarshalBinary()
	if e != nil {
		return e
	}
	return r.c.writeVChannel(r.vc, b)
}
func (r *railHandler) orders(orders ...[]byte) error {
	b := binary.LittleEndian.AppendUint16(nil, uint16(len(orders)))
	for _, o := range orders {
		b = append(b, o...)
	}
	return r.c.sendUpdates([]fastPathUpdate{{code: fpUpdateOrders, data: b}})
}
func (r *railHandler) start() error {
	if !r.confirmed {
		return errors.New("rdp: unconfirmed RemoteApp")
	}
	r.vc.handler = r.receive
	return r.send((rail.HandshakeMessage{Build: 6001, Extended: r.extended}).PDU())
}
func (r *railHandler) receive(b []byte) error {
	for len(b) > 0 {
		p, rest, e := rail.ParsePDU(b)
		if e != nil {
			return e
		}
		b = rest
		if err := r.handle(p); err != nil {
			return err
		}
	}
	return nil
}
func (r *railHandler) handle(p rail.PDU) error {
	if !r.handshaken && p.Type != rail.Handshake {
		return errors.New("rdp: RAIL order before handshake")
	}
	switch p.Type {
	case rail.Handshake:
		if r.handshaken {
			return rail.ErrMalformed
		}
		h, e := rail.ParseHandshake(p)
		if e != nil || h.Extended {
			return rail.ErrMalformed
		}
		r.handshaken = true
		begin, e := (rail.DesktopOrder{Hooked: true, Begin: true}).MarshalBinary()
		if e != nil {
			return e
		}
		complete, e := (rail.DesktopOrder{Complete: true}).MarshalBinary()
		if e != nil {
			return e
		}
		return r.orders(begin, complete)
	case rail.ClientStatus:
		if len(p.Body) != 4 {
			return rail.ErrMalformed
		}
		r.status = true
	case rail.Execute:
		if !r.status {
			return rail.ErrMalformed
		}
		req, e := rail.ParseExecute(p)
		if e != nil {
			return e
		}
		code := rail.ExecNotAllowed
		if permitsPublishedAlias(r.c.s.RemoteApp.Alias, r.executed, req) {
			code = rail.ExecOK
		}
		var window []byte
		if code == rail.ExecOK {
			title := r.c.s.RemoteApp.Alias
			if r.c.s.RemoteApp.Title != nil {
				if v := r.c.s.RemoteApp.Title(); v != "" {
					title = v
				}
			}
			sp := r.c.sp
			if sp.width <= 0 || sp.height <= 0 || sp.width > 32767 || sp.height > 32767 {
				return rail.ErrMalformed
			}
			w := rail.WindowState{ID: railWindowID, Style: 0x90000000, ExtendedStyle: 0x40000, Show: 5, Title: title, Width: uint16(sp.width), Height: uint16(sp.height), New: true}
			window, e = w.MarshalBinary()
			if e != nil {
				w.Title = r.c.s.RemoteApp.Alias
				window, e = w.MarshalBinary()
			}
			if e != nil {
				return e
			}
		}
		response, e := (rail.ExecuteResponse{Flags: req.Flags, Result: code, ExeOrFile: req.ExeOrFile}).PDU()
		if e != nil {
			return e
		}
		if e = r.send(response); e != nil {
			return e
		}
		if code != rail.ExecOK {
			return nil
		}
		r.executed = true
		desktop, e := (rail.DesktopOrder{Active: railWindowID, ZOrder: []uint32{railWindowID}}).MarshalBinary()
		if e != nil {
			return e
		}
		if e = r.orders(window, desktop); e != nil {
			return e
		}
		r.ready.Store(true)
		r.c.poke()
	case rail.SystemCommand:
		if len(p.Body) != 6 {
			return rail.ErrMalformed
		}
		if r.ready.Load() && binary.LittleEndian.Uint32(p.Body) == railWindowID && binary.LittleEndian.Uint16(p.Body[4:]) == 0xf060 {
			return io.EOF
		} // close remote view, not host app
	case rail.Activate:
		if len(p.Body) != 5 {
			return rail.ErrMalformed
		}
	case rail.WindowMove:
		if len(p.Body) != 12 {
			return rail.ErrMalformed
		}
	// Fixed source geometry; ignore host window management requests.
	default:
		r.c.vlogf("RAIL ignored client order %#x (%d bytes)", p.Type, len(p.Body))
	}
	return nil
}

// Never interpret untrusted Execute fields as OS paths, arguments, app IDs,
// environment expansions or launch commands. This adapter publishes one
// already-authorized live source, not an application launcher.
func permitsPublishedAlias(alias string, alreadyOpened bool, req rail.ExecuteRequest) bool {
	return !alreadyOpened && req.ExeOrFile == alias && req.WorkingDir == "" && req.Arguments == "" && req.Flags&^uint16(9) == 0
}
