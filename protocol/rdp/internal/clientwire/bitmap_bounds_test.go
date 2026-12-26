package rdp

import (
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

func TestBitmapDestinationClipsPaddedRows(t *testing.T) {
	c := &Client{fb: image.NewRGBA(image.Rect(0, 0, 8, 4))}
	for y := 0; y < 4; y++ {
		for x := 0; x < 8; x++ {
			c.fb.SetRGBA(x, y, color.RGBA{20, 40, 60, 255})
		}
	}
	// Four-pixel aligned source, but the wire only updates one pixel.
	// Use distinct row values to also verify the stride and orientation.
	payload := []byte{1, 0, 1, 0}
	for _, v := range []uint16{2, 1, 2, 2, 4, 2, 32, 0, 32} {
		payload = binary.LittleEndian.AppendUint16(payload, v)
	}
	for _, b := range []byte{100, 120} {
		for range 4 {
			payload = append(payload, b, 40, 50, 255)
		}
	}
	if n, e := c.applyBitmapUpdate(payload); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	for y := 0; y < 4; y++ {
		for x := 0; x < 8; x++ {
			want := color.RGBA{20, 40, 60, 255}
			if x == 2 && y == 1 {
				want = color.RGBA{50, 40, 120, 255}
			}
			if x == 2 && y == 2 {
				want = color.RGBA{50, 40, 100, 255}
			}
			if got := c.fb.RGBAAt(x, y); got != want {
				t.Fatalf("pixel %d,%d = %v want %v", x, y, got, want)
			}
		}
	}
}
