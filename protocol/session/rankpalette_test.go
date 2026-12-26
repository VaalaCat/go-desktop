package session

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/frame"
	"testing"
)

func TestRankPaletteNegotiatedAndExact(t *testing.T) {
	b, _ := frame.New(256, 256, 0)
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i+3] = 255
		if i%16 == 0 {
			k := i / 16 % 1300
			b.Pix[i] = byte(k)
			b.Pix[i+1] = byte(k >> 8)
			b.Pix[i+2] = byte(k * 13)
		}
	}
	enc := FrameEncoder{EnableRankPalette: true}
	data, e := enc.Encode(frame.PixelFrame{Buffer: b, Sequence: 1}, 0)
	if e != nil || testWireMode(data, 0) != frameRankPalette {
		t.Fatal(e)
	}
	old := FrameDecoder{}
	if _, e = old.Apply(data); e == nil {
		t.Fatal("unnegotiated rank")
	}
	d := FrameDecoder{EnableRankPalette: true}
	f, e := d.Apply(data)
	if e != nil || !bytes.Equal(f.Buffer.Pix, b.Pix) {
		t.Fatal(e)
	}
}
