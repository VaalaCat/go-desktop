package cursor

import (
	"errors"
	"image/color"
	"testing"
)

func TestWin32Shape(t *testing.T) {
	// Alpha-bearing premultiplied red at 50% opacity.
	im, e := Win32Shape([]byte{0, 0, 128, 128, 0, 255, 0, 255}, make([]byte, 8), 2, 1)
	if e != nil || im.NRGBAAt(0, 0) != (color.NRGBA{R: 255, A: 128}) || im.NRGBAAt(1, 0) != (color.NRGBA{G: 255, A: 255}) {
		t.Fatalf("alpha conversion %v %+v", e, im)
	}
	// Monochrome cursor: black, white, transparent using AND/XOR masks.
	mask := []byte{0, 0, 0, 0, 0, 0, 0, 0, 255, 255, 255, 0, 0, 0, 0, 0, 255, 255, 255, 0, 0, 0, 0, 0}
	im, e = Win32Shape(nil, mask, 3, 1)
	if e != nil || im.NRGBAAt(0, 0) != (color.NRGBA{A: 255}) || im.NRGBAAt(1, 0) != (color.NRGBA{R: 255, G: 255, B: 255, A: 255}) || im.NRGBAAt(2, 0).A != 0 {
		t.Fatalf("mono conversion %v %+v", e, im)
	}
	mask[20] = 255
	if _, e = Win32Shape(nil, mask, 3, 1); !errors.Is(e, ErrXORCursor) {
		t.Fatalf("inverting mask silently accepted: %v", e)
	}
	// Standard non-alpha BGR color with mask selecting transparency.
	im, e = Win32Shape([]byte{5, 10, 15, 0, 0, 0, 0, 0}, []byte{0, 0, 0, 0, 255, 255, 255, 0}, 2, 1)
	if e != nil || im.NRGBAAt(0, 0) != (color.NRGBA{R: 15, G: 10, B: 5, A: 255}) || im.NRGBAAt(1, 0).A != 0 {
		t.Fatalf("color mask conversion %v %+v", e, im)
	}
}
