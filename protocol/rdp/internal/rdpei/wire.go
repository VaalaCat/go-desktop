// Package rdpei implements the bounded, transport-independent MS-RDPEI
// input messages used by the RDP dynamic channel. No OS access.
package rdpei

import (
	"encoding/binary"
	"errors"
	"math/bits"
)

const Channel = "Microsoft::Windows::RDS::Input"
const (
	ServerReady  uint16 = 1
	ClientReady  uint16 = 2
	Touch        uint16 = 3
	Suspend      uint16 = 4
	Resume       uint16 = 5
	DismissHover uint16 = 6
	Pen          uint16 = 8
	V100         uint32 = 0x10000
	V101         uint32 = 0x10001
	V200         uint32 = 0x20000
	V300         uint32 = 0x30000
	MaxMessage          = 64 << 10
)
const (
	Down      uint32 = 1
	Update    uint32 = 2
	Up        uint32 = 4
	InRange   uint32 = 8
	InContact uint32 = 16
	Cancelled uint32 = 32
)

var ErrWire = errors.New("rdpei: malformed or unsupported input PDU")

func packet(kind uint16, body []byte) []byte {
	p := make([]byte, 6, 6+len(body))
	binary.LittleEndian.PutUint16(p, kind)
	binary.LittleEndian.PutUint32(p[2:], uint32(6+len(body)))
	return append(p, body...)
}
func Header(p []byte) (uint16, []byte, error) {
	if len(p) < 6 || len(p) > MaxMessage || binary.LittleEndian.Uint32(p[2:]) != uint32(len(p)) {
		return 0, nil, ErrWire
	}
	return binary.LittleEndian.Uint16(p), p[6:], nil
}
func MakeServerReady(pen bool) []byte {
	v := V101
	if pen {
		v = V200
	}
	return packet(ServerReady, binary.LittleEndian.AppendUint32(nil, v))
}
func ReadServerReady(p []byte) (uint32, error) {
	k, b, e := Header(p)
	if e != nil || k != ServerReady || len(b) != 4 && len(b) != 8 {
		return 0, ErrWire
	}
	v := binary.LittleEndian.Uint32(b)
	if v != V100 && v != V101 && v != V200 && v != V300 || len(b) == 8 && v != V300 {
		return 0, ErrWire
	}
	return v, nil
}
func MakeClientReady(version uint32, contacts uint16) []byte {
	flags := uint32(0)
	if version >= V101 {
		flags = 2
	} // no remote timestamp injection
	b := binary.LittleEndian.AppendUint32(nil, flags)
	b = binary.LittleEndian.AppendUint32(b, version)
	b = binary.LittleEndian.AppendUint16(b, contacts)
	return packet(ClientReady, b)
}
func ReadClientReady(p []byte) (uint32, uint16, error) {
	k, b, e := Header(p)
	if e != nil || k != ClientReady || len(b) != 10 {
		return 0, 0, ErrWire
	}
	v := binary.LittleEndian.Uint32(b[4:])
	n := binary.LittleEndian.Uint16(b[8:])
	if v != V100 && v != V101 && v != V200 && v != V300 || n == 0 || n > 256 {
		return 0, 0, ErrWire
	}
	return v, n, nil
}

type Contact struct {
	ID           byte
	X, Y         int32
	Flags        uint32
	Pressure     uint32 // RDPEI 0..1024
	HasPressure  bool
	PenFlags     uint32
	TiltX, TiltY int32
	HasTilt      bool
}

func validFlags(f uint32) bool {
	switch f {
	case Up, Up | Cancelled, Update, Update | Cancelled, Down | InRange | InContact, Update | InRange | InContact, Up | InRange, Update | InRange:
		return true
	}
	return false
}

type reader struct {
	b   []byte
	bad bool
}

func (r *reader) byte() byte {
	if len(r.b) == 0 {
		r.bad = true
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}
func (r *reader) number(countBits uint, signed bool) (uint64, bool) {
	b := r.byte()
	n := int(b >> (8 - countBits))
	valueBits := 8 - countBits
	if signed {
		valueBits--
	}
	negative := signed && b&(1<<valueBits) != 0
	v := uint64(b & byte((1<<valueBits)-1))
	for range n {
		v = v<<8 | uint64(r.byte())
	}
	return v, negative
}
func (r *reader) u(countBits uint) uint64 { v, _ := r.number(countBits, false); return v }
func (r *reader) s(countBits uint) int32 {
	v, negative := r.number(countBits, true)
	if negative {
		return -int32(v)
	}
	return int32(v)
}
func appendNumber(b []byte, n uint64, countBits uint, signed, negative bool) []byte {
	width := 8 - countBits
	if signed {
		width--
	}
	k := 0
	if bits.Len64(n) > int(width) {
		k = (bits.Len64(n) - int(width) + 7) / 8
	}
	first := byte(k<<(8-countBits)) | byte(n>>(8*k))
	if negative {
		first |= 1 << width
	}
	b = append(b, first)
	for j := k - 1; j >= 0; j-- {
		b = append(b, byte(n>>(8*j)))
	}
	return b
}
func appendU(b []byte, n uint64, c uint) []byte { return appendNumber(b, n, c, false, false) }
func appendS(b []byte, n int32, c uint) []byte {
	if n < 0 {
		return appendNumber(b, uint64(-int64(n)), c, true, true)
	}
	return appendNumber(b, uint64(n), c, true, false)
}

// Encode emits a single logical input frame. The adapter supplies native
// capture-coordinate contacts; no timing reinjection is requested.
func Encode(kind uint16, contacts []Contact) ([]byte, error) {
	if kind != Touch && kind != Pen || len(contacts) == 0 || len(contacts) > 256 || kind == Pen && len(contacts) != 1 {
		return nil, ErrWire
	}
	b := []byte{0, 1} // encodeTime, frameCount
	b = appendU(b, uint64(len(contacts)), 1)
	b = append(b, 0) // frame offset, no batched timing
	var seen [256]bool
	for _, c := range contacts {
		if seen[c.ID] || !validFlags(c.Flags) || c.X < -0x1fffffff || c.X > 0x1fffffff || c.Y < -0x1fffffff || c.Y > 0x1fffffff || c.HasPressure && c.Pressure > 1024 || kind == Pen && (c.ID != 0 || c.PenFlags > 7 || c.HasTilt && (c.TiltX < -90 || c.TiltX > 90 || c.TiltY < -90 || c.TiltY > 90)) {
			return nil, ErrWire
		}
		seen[c.ID] = true
		fields := uint64(0)
		if kind == Touch {
			if c.HasPressure {
				fields = 4
			}
		} else {
			fields = 1
			if c.HasPressure {
				fields |= 2
			}
			if c.HasTilt {
				fields |= 24
			}
		}
		b = append(b, c.ID)
		b = appendU(b, fields, 1)
		b = appendS(b, c.X, 2)
		b = appendS(b, c.Y, 2)
		b = appendU(b, uint64(c.Flags), 2)
		if kind == Pen {
			b = appendU(b, uint64(c.PenFlags), 2)
		}
		if c.HasPressure {
			b = appendU(b, uint64(c.Pressure), 2)
		}
		if kind == Pen && c.HasTilt {
			b = appendS(b, c.TiltX, 1)
			b = appendS(b, c.TiltY, 1)
		}
	}
	return packet(kind, b), nil
}

// Decode validates the complete PDU before returning any contacts. Rotation,
// orientation and touch rectangle metadata are consumed and validated but
// not exposed by the desktop model. Input timing is intentionally not replayed.
func Decode(p []byte) (uint16, [][]Contact, error) {
	k, b, e := Header(p)
	if e != nil || k != Touch && k != Pen {
		return 0, nil, ErrWire
	}
	r := reader{b: b}
	r.u(2) // encodeTime
	n := int(r.u(1))
	if r.bad || n < 1 || n > 64 {
		return 0, nil, ErrWire
	}
	frames := make([][]Contact, 0, n)
	total := 0
	for range n {
		count := int(r.u(1))
		r.u(3)
		total += count
		if r.bad || count < 1 || count > 256 || total > 1024 || k == Pen && count != 1 {
			return 0, nil, ErrWire
		}
		var seen [256]bool
		cs := make([]Contact, 0, count)
		for range count {
			c := Contact{ID: r.byte()}
			f := r.u(1)
			c.X, c.Y = r.s(2), r.s(2)
			c.Flags = uint32(r.u(2))
			if seen[c.ID] || !validFlags(c.Flags) {
				return 0, nil, ErrWire
			}
			seen[c.ID] = true
			if k == Touch {
				if f & ^uint64(7) != 0 {
					return 0, nil, ErrWire
				}
				if f&1 != 0 {
					for range 4 {
						r.s(1)
					}
				}
				if f&2 != 0 && r.u(2) > 359 {
					return 0, nil, ErrWire
				}
				if f&4 != 0 {
					c.HasPressure = true
					c.Pressure = uint32(r.u(2))
				}
			} else {
				if f & ^uint64(31) != 0 || c.ID != 0 {
					return 0, nil, ErrWire
				}
				if f&1 != 0 {
					c.PenFlags = uint32(r.u(2))
					if c.PenFlags > 7 {
						return 0, nil, ErrWire
					}
				}
				if f&2 != 0 {
					c.HasPressure = true
					c.Pressure = uint32(r.u(2))
				}
				if f&4 != 0 && r.u(1) > 359 {
					return 0, nil, ErrWire
				}
				if f&8 != 0 {
					c.HasTilt = true
					c.TiltX = r.s(1)
				}
				if f&16 != 0 {
					c.HasTilt = true
					c.TiltY = r.s(1)
				}
				if c.TiltX < -90 || c.TiltX > 90 || c.TiltY < -90 || c.TiltY > 90 {
					return 0, nil, ErrWire
				}
			}
			if r.bad || c.HasPressure && c.Pressure > 1024 {
				return 0, nil, ErrWire
			}
			cs = append(cs, c)
		}
		frames = append(frames, cs)
	}
	if r.bad || len(r.b) != 0 {
		return 0, nil, ErrWire
	}
	return k, frames, nil
}
