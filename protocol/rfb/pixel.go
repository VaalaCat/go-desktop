package rfb

import (
	"fmt"
	"math/bits"

	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// PixelFormat mirrors the wire true-color format. BGRA is the fast local layout.
type PixelFormat struct {
	BitsPerPixel, Depth             uint8
	BigEndian, TrueColor            bool
	RedMax, GreenMax, BlueMax       uint16
	RedShift, GreenShift, BlueShift uint8
}

func DefaultPixelFormat() PixelFormat {
	return PixelFormat{BitsPerPixel: 32, Depth: 24, TrueColor: true, RedMax: 255, GreenMax: 255, BlueMax: 255, RedShift: 16, GreenShift: 8, BlueShift: 0}
}
func (p PixelFormat) bytes() int { return int(p.BitsPerPixel) / 8 }
func (p PixelFormat) validate() error {
	if (p.BitsPerPixel != 8 && p.BitsPerPixel != 16 && p.BitsPerPixel != 32) || p.Depth == 0 || p.Depth > p.BitsPerPixel || !p.TrueColor {
		return fmt.Errorf("rfb: unsupported pixel format %+v", p)
	}
	var used uint64
	var depth int
	for _, c := range []struct {
		max   uint16
		shift uint8
	}{{p.RedMax, p.RedShift}, {p.GreenMax, p.GreenShift}, {p.BlueMax, p.BlueShift}} {
		n := bits.Len16(c.max)
		if n == 0 || uint32(c.max) != (1<<n)-1 || int(c.shift)+n > int(p.BitsPerPixel) {
			return fmt.Errorf("rfb: invalid channel mask")
		}
		mask := uint64(c.max) << c.shift
		if used&mask != 0 {
			return fmt.Errorf("rfb: overlapping pixel masks")
		}
		used |= mask
		depth += n
	}
	if depth > int(p.Depth) {
		return fmt.Errorf("rfb: pixel depth smaller than channels")
	}
	return nil
}
func (p PixelFormat) marshal() [16]byte {
	var b [16]byte
	b[0] = p.BitsPerPixel
	b[1] = p.Depth
	if p.BigEndian {
		b[2] = 1
	}
	if p.TrueColor {
		b[3] = 1
	}
	wire.Put16(b[4:], p.RedMax)
	wire.Put16(b[6:], p.GreenMax)
	wire.Put16(b[8:], p.BlueMax)
	b[10] = p.RedShift
	b[11] = p.GreenShift
	b[12] = p.BlueShift
	return b
}
func parseFormat(b []byte) (PixelFormat, error) {
	p := PixelFormat{BitsPerPixel: b[0], Depth: b[1], BigEndian: b[2] != 0, TrueColor: b[3] != 0, RedMax: wire.U16(b[4:]), GreenMax: wire.U16(b[6:]), BlueMax: wire.U16(b[8:]), RedShift: b[10], GreenShift: b[11], BlueShift: b[12]}
	return p, p.validate()
}
func scaleTo(c byte, m uint16) uint32   { return (uint32(c)*uint32(m) + 127) / 255 }
func scaleFrom(c uint32, m uint16) byte { return byte((c*255 + uint32(m)/2) / uint32(m)) }
func (p PixelFormat) encode(dst, src []byte) {
	n := p.bytes()
	if p == DefaultPixelFormat() {
		copy(dst, src)
		return
	}
	for i, j := 0, 0; i < len(src); i, j = i+4, j+n {
		v := scaleTo(src[i+2], p.RedMax)<<p.RedShift | scaleTo(src[i+1], p.GreenMax)<<p.GreenShift | scaleTo(src[i], p.BlueMax)<<p.BlueShift
		for k := 0; k < n; k++ {
			idx := k
			if p.BigEndian {
				idx = n - 1 - k
			}
			dst[j+idx] = byte(v >> (8 * k))
		}
	}
}
func (p PixelFormat) decode(dst, src []byte) {
	n := p.bytes()
	if p == DefaultPixelFormat() {
		copy(dst, src)
		for i := 3; i < len(dst); i += 4 {
			dst[i] = 255
		}
		return
	}
	for i, j := 0, 0; j < len(src); i, j = i+4, j+n {
		var v uint32
		for k := 0; k < n; k++ {
			idx := k
			if p.BigEndian {
				idx = n - 1 - k
			}
			v |= uint32(src[j+idx]) << (8 * k)
		}
		dst[i] = scaleFrom((v>>p.BlueShift)&uint32(p.BlueMax), p.BlueMax)
		dst[i+1] = scaleFrom((v>>p.GreenShift)&uint32(p.GreenMax), p.GreenMax)
		dst[i+2] = scaleFrom((v>>p.RedShift)&uint32(p.RedMax), p.RedMax)
		dst[i+3] = 255
	}
}
