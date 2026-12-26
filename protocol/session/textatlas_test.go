package session

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/frame"
	"testing"
)

func TestTextAtlasWireNegotiationAndExact(t *testing.T) {
	width, height := 1024, 640
	b, _ := frame.New(width, height, 0)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			p := b.Row(y, x, 1)
			copy(p, []byte{233, 233, 233, 255})
			if x < 30 {
				copy(p, []byte{9, 20, 30, 255})
			}
			if y%23 >= 5 && y%23 < 18 && x >= 30 && x%18 < 9 {
				p[0], p[1], p[2] = byte(x%18*13), byte(y%23*12), byte(x%18*7)
			}
		}
	}
	e := FrameEncoder{EnableTextAtlas: true, EnableGradient: true, EnablePalette: true, EnableRankPalette: true}
	payload, err := e.Encode(frame.PixelFrame{Buffer: b, Sequence: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if testWireMode(payload, 0) != frameTextAtlas {
		t.Fatal("text strips not selected", testWireMode(payload, 0))
	}
	d := FrameDecoder{EnableGradient: true, EnablePalette: true, EnableRankPalette: true}
	if _, err = d.Apply(payload); err == nil {
		t.Fatal("unnegotiated text atlas accepted")
	}
	d.EnableTextAtlas = true
	got, err := d.Apply(payload)
	if err != nil || !bytes.Equal(got.Buffer.Pix, b.Pix) {
		t.Fatal(err)
	}
}
