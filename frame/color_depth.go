package frame

import (
	"encoding/binary"
	"sync"
)

// ColorDepth is the number of color bits per pixel in a transmitted view.
// Pixels remain opaque BGRA8 regardless of the selected depth.
type ColorDepth int

const (
	ColorDepthOriginal ColorDepth = 32
	ColorDepthRGB565   ColorDepth = 16
	ColorDepthOffice   ColorDepth = 8
	ColorDepthEconomy  ColorDepth = 4
)

func (d ColorDepth) Valid() bool {
	switch d {
	case ColorDepthOriginal, ColorDepthRGB565, ColorDepthOffice, ColorDepthEconomy:
		return true
	}
	return false
}

// ReduceColors returns the original reader or an independent reduced-color image.
// The depth must be valid and the source must be an immutable BGRA8 snapshot.
func (d ColorDepth) ReduceColors(src PixelReader) (PixelReader, error) {
	if d == ColorDepthOriginal {
		return src, nil
	}
	size := src.Bounds().Size()
	dst, err := New(size.X, size.Y, 0)
	if err != nil {
		return nil, err
	}
	var table *[1 << 18]uint32
	switch d {
	case ColorDepthOffice:
		table = officeColors()
	case ColorDepthEconomy:
		table = economyColors()
	}
	for y := 0; y < size.Y; y++ {
		out := dst.Row(y, 0, size.X)
		in := scratchRow(src, y, 0, size.X, out)
		if table == nil {
			reduceRGB565(out, in)
		} else {
			reducePalette(out, in, table)
		}
	}
	return dst, nil
}

func reduceRGB565(dst, src []byte) {
	for len(src) >= 8 {
		x := binary.LittleEndian.Uint64(src) & 0x00f8fcf800f8fcf8
		x |= (x>>5)&0x0007000700070007 | (x>>6)&0x0000030000000300 | 0xff000000ff000000
		binary.LittleEndian.PutUint64(dst, x)
		src, dst = src[8:], dst[8:]
	}
	if len(src) != 0 {
		b, g, r := src[0]&0xf8, src[1]&0xfc, src[2]&0xf8
		dst[0], dst[1], dst[2], dst[3] = b|b>>5, g|g>>6, r|r>>5, 255
	}
}

func reducePalette(dst, src []byte, table *[1 << 18]uint32) {
	for len(src) != 0 {
		x := binary.LittleEndian.Uint32(src)
		binary.LittleEndian.PutUint32(dst, table[(x>>6&0x3f000)|(x>>4&0xfc0)|(x>>2&63)])
		src, dst = src[4:], dst[4:]
	}
}

type displayRGB struct{ r, g, b int }

func colorLookup(selectColor func(displayRGB) displayRGB) *[1 << 18]uint32 {
	out := new([1 << 18]uint32)
	for i := range out {
		r, g, b := i>>12, i>>6&63, i&63
		q := selectColor(displayRGB{r<<2 | r>>4, g<<2 | g>>4, b<<2 | b>>4})
		out[i] = 0xff000000 | uint32(q.r<<16|q.g<<8|q.b)
	}
	return out
}

func colorDistance(a, b displayRGB) int {
	r, g, blue := a.r-b.r, a.g-b.g, a.b-b.b
	return 3*r*r + 6*g*g + 2*blue*blue
}

var officeColors = sync.OnceValue(func() *[1 << 18]uint32 {
	// A 6³ color cube plus 40 distinct grays, with extra stops near white.
	grays := [40]int{0, 8, 16, 25, 33, 41, 49, 58, 66, 74, 82, 90, 99, 107, 115, 123, 132, 140, 148, 156, 165, 173, 181, 189, 197, 206, 214, 222, 226, 230, 232, 238, 239, 242, 246, 247, 248, 250, 253, 255}
	var nearestGray [256]int
	for i := range nearestGray {
		best := 1 << 30
		for _, g := range grays {
			if delta := (g - i) * (g - i); delta < best {
				best, nearestGray[i] = delta, g
			}
		}
	}
	return colorLookup(func(c displayRGB) displayRGB {
		corner := func(v int) int { return (v + 25) / 51 * 51 }
		q := displayRGB{corner(c.r), corner(c.g), corner(c.b)}
		g := nearestGray[(3*c.r+6*c.g+2*c.b+5)/11]
		gray := displayRGB{g, g, g}
		if colorDistance(c, gray) < colorDistance(c, q) {
			return gray
		}
		return q
	})
})

var economyColors = sync.OnceValue(func() *[1 << 18]uint32 {
	palette := [16]displayRGB{{255, 255, 255}, {247, 247, 247}, {241, 241, 241}, {231, 231, 231}, {117, 117, 117}, {31, 34, 42}, {0, 0, 0}, {197, 204, 218}, {75, 120, 181}, {129, 185, 246}, {234, 130, 175}, {224, 198, 135}, {127, 189, 160}, {60, 137, 83}, {184, 87, 69}, {86, 73, 133}}
	return colorLookup(func(c displayRGB) displayRGB {
		best := 1 << 30
		var color displayRGB
		for _, q := range palette {
			if delta := colorDistance(c, q); delta < best {
				best, color = delta, q
			}
		}
		return color
	})
})
