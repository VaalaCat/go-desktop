package lossless

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/frame"
	"testing"
)

func TestRankPaletteExactAndBounds(t *testing.T) {
	b, _ := frame.New(256, 256, 0)
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i+3] = 255
		// Sparse UI text with >512 antialiasing color combinations.
		if i%16 == 0 {
			k := i / 16 % 1300
			b.Pix[i] = byte(k)
			b.Pix[i+1] = byte(k >> 8)
			b.Pix[i+2] = byte(k * 13)
		}
	}
	packet, e := EncodeRankPalette(b, b.Bounds())
	if e != nil || len(packet) == 0 {
		t.Fatal(len(packet), e)
	}
	out, _ := frame.New(b.Width, b.Height, 0)
	if e = DecodeRankPalette(out, out.Bounds(), packet); e != nil || !bytes.Equal(b.Pix, out.Pix) {
		t.Fatal(e)
	}
	for _, bad := range [][]byte{packet[:len(packet)-1], append(bytes.Clone(packet), 1)} {
		if e = DecodeRankPalette(out, out.Bounds(), bad); e == nil {
			t.Fatal("accepted malformed stream")
		}
	}
}
