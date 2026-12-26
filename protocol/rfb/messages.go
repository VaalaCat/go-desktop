package rfb

import (
	"fmt"
	"image"
	"io"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

const (
	msgPixelFormat byte = 0
	msgEncodings   byte = 2
	msgRequest     byte = 3
	msgKey         byte = 4
	msgPointer     byte = 5
	msgCutText     byte = 6
	msgContinuous  byte = 150
)

type clientMessage struct {
	keycode     uint32
	textID      uint32
	typeText    string
	layout      DesktopLayout
	kind        byte
	format      PixelFormat
	encodings   []int32
	rect        image.Rectangle
	incremental bool
	enable      bool
	event       desktop.Event
	clipboard   *clipExtended
}

func readClientMessage(r io.Reader, l Limits, extendedClipboard ...bool) (clientMessage, error) {
	var m clientMessage
	var h [19]byte
	if e := wire.Read(r, h[:1]); e != nil {
		return m, e
	}
	m.kind = h[0]
	switch m.kind {
	case msgQEMU, msgGoDesktopTypeText:
		e := readKeyboardMessage(r, &m, l)
		return m, e
	case msgSetDesktopSize:
		if e := wire.Read(r, h[:7]); e != nil {
			return m, e
		}
		w, hh := int(wire.U16(h[1:3])), int(wire.U16(h[3:5]))
		layout, e := readScreens(r, image.Pt(w, hh), int(h[5]))
		m.layout = layout
		return m, e
	case msgPixelFormat:
		if e := wire.Read(r, h[:19]); e != nil {
			return m, e
		}
		p, e := parseFormat(h[3:])
		m.format = p
		return m, e
	case msgEncodings:
		if e := wire.Read(r, h[:3]); e != nil {
			return m, e
		}
		n := int(wire.U16(h[1:]))
		if n > l.MaxEncodings {
			return m, fmt.Errorf("rfb: too many encodings %d", n)
		}
		m.encodings = make([]int32, n)
		for i := range m.encodings {
			if e := wire.Read(r, h[:4]); e != nil {
				return m, e
			}
			m.encodings[i] = int32(wire.U32(h[:]))
		}
		return m, nil
	case msgRequest:
		if e := wire.Read(r, h[:9]); e != nil {
			return m, e
		}
		m.incremental = h[0] != 0
		x, y, w, hh := int(wire.U16(h[1:])), int(wire.U16(h[3:])), int(wire.U16(h[5:])), int(wire.U16(h[7:]))
		m.rect = image.Rect(x, y, x+w, y+hh)
		return m, nil
	case msgContinuous:
		if e := wire.Read(r, h[:9]); e != nil {
			return m, e
		}
		m.enable = h[0] != 0
		x, y, w, hh := int(wire.U16(h[1:])), int(wire.U16(h[3:])), int(wire.U16(h[5:])), int(wire.U16(h[7:]))
		m.rect = image.Rect(x, y, x+w, y+hh)
		return m, nil
	case msgKey:
		if e := wire.Read(r, h[:7]); e != nil {
			return m, e
		}
		m.event = desktop.Event{Kind: desktop.Key, Down: h[0] != 0, Keysym: wire.U32(h[3:])}
		return m, nil
	case msgPointer:
		if e := wire.Read(r, h[:5]); e != nil {
			return m, e
		}
		m.event = desktop.Event{Kind: desktop.Pointer, Buttons: h[0], Position: image.Pt(int(wire.U16(h[1:])), int(wire.U16(h[3:])))}
		return m, nil
	case msgCutText:
		if e := wire.Read(r, h[:3]); e != nil {
			return m, e
		}
		s, ext, e := readCutText(r, l, extendedClipboard...)
		m.event = desktop.Event{Kind: desktop.Clipboard, Text: s}
		m.clipboard = ext
		return m, e
	default:
		return m, fmt.Errorf("rfb: unsupported client message %d", m.kind)
	}
}
func rectHeader(r image.Rectangle, enc int32) [12]byte {
	var h [12]byte
	wire.Put16(h[:], uint16(r.Min.X))
	wire.Put16(h[2:], uint16(r.Min.Y))
	wire.Put16(h[4:], uint16(r.Dx()))
	wire.Put16(h[6:], uint16(r.Dy()))
	wire.Put32(h[8:], uint32(enc))
	return h
}
