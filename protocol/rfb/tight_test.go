package rfb

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestTightNegotiatedMultipleRects(t *testing.T) {
	for _, p := range []PixelFormat{DefaultPixelFormat(), {BitsPerPixel: 32, Depth: 24, TrueColor: true, BigEndian: true, RedMax: 255, GreenMax: 255, BlueMax: 255, RedShift: 24, GreenShift: 16, BlueShift: 8}, {BitsPerPixel: 16, Depth: 16, TrueColor: true, BigEndian: true, RedMax: 31, GreenMax: 63, BlueMax: 31, RedShift: 11, GreenShift: 5, BlueShift: 0}} {
		src := picture(3001, 550)
		s := connectTest(t, src, ClientConfig{AllowNone: true, PreferTight: true, PixelFormat: &p}, ServerConfig{AllowNone: true}, false)
		u := request(t, s.c, src.Bounds(), false)
		if len(u.Damage) < 2 {
			t.Fatal("expected safe Tight splits")
		}
		check := func(b *frame.Buffer) {
			for y := 0; y < src.Height; y++ {
				wire := make([]byte, src.Width*p.bytes())
				want := make([]byte, src.Width*4)
				p.encode(wire, src.Row(y, 0, src.Width))
				p.decode(want, wire)
				if !bytes.Equal(want, b.Row(y, 0, b.Width)) {
					t.Fatalf("Tight pixels mismatch row %d p=%+v", y, p)
				}
			}
		}
		check(u.Buffer)
		// The same persistent compression stream is used for later rectangles.
		u = request(t, s.c, src.Bounds(), false)
		check(u.Buffer)
	}
}
func TestTightFillPaletteGradient(t *testing.T) {
	p := DefaultPixelFormat()
	var d tightDecoder
	var enc tightEncoder
	for _, kind := range []string{"solid", "two", "three", "noise"} {
		b, _ := frame.New(17, 9, 0)
		for i := 0; i < len(b.Pix); i += 4 {
			v := byte(2)
			switch kind {
			case "two":
				v = byte(i/4%2) * 255
			case "three":
				v = byte(i/4%3) * 85
			case "noise":
				v = byte(i % 251)
			}
			b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = v, v, v, 255
		}
		var wire bytes.Buffer
		wr := bufio.NewWriter(&wire)
		if e := enc.encode(wr, b, b.Bounds(), p); e != nil {
			t.Fatal(e)
		}
		wr.Flush()
		out, _ := frame.New(b.Width, b.Height, 0)
		if e := d.decode(bufio.NewReader(&wire), out, out.Bounds(), p); e != nil {
			t.Fatal(e)
		}
		assertPixels(t, b, out)
	}
	// Gradient deltas with an explicit stream reset. Independently encode
	// four RGB pixels: each component grows by 10 across each axis.
	raw := []byte{10, 20, 30, 10, 10, 10, 10, 10, 10, 0, 0, 0}
	var zbuf bytes.Buffer
	z := zlib.NewWriter(&zbuf)
	z.Write(raw)
	z.Flush()
	var wire bytes.Buffer
	wire.Write([]byte{0x41, 2})
	compactWrite(&wire, zbuf.Len())
	wire.Write(zbuf.Bytes())
	out, _ := frame.New(2, 2, 0)
	if e := d.decode(bufio.NewReader(&wire), out, out.Bounds(), p); e != nil {
		t.Fatal(e)
	}
	want := []byte{30, 20, 10, 255, 40, 30, 20, 255, 40, 30, 20, 255, 50, 40, 30, 255}
	if !bytes.Equal(out.Pix, want) {
		t.Fatalf("gradient %v", out.Pix)
	}
}
func TestTightMalformed(t *testing.T) {
	p := DefaultPixelFormat()
	for _, raw := range [][]byte{{0xff}, {0x40, 3}, {0x40, 1, 0}, {0x90, 1, 0}, {0x00, 5, 1, 2, 3, 4, 5}} {
		b, _ := frame.New(20, 20, 0)
		var d tightDecoder
		if e := d.decode(bufio.NewReader(bytes.NewReader(raw)), b, image.Rect(0, 0, 20, 20), p); e == nil {
			t.Fatalf("bad Tight accepted: %v", raw)
		}
	}
}

func TestDirectBGRAGradientMatchesRGBReference(t *testing.T) {
	src := picture(81, 73)
	for _, r := range []image.Rectangle{image.Rect(0, 0, 1, 1), image.Rect(2, 3, 3, 50), image.Rect(7, 9, 67, 65), src.Bounds()} {
		raw := make([]byte, r.Dx()*r.Dy()*3)
		p := DefaultPixelFormat()
		for y := 0; y < r.Dy(); y++ {
			p.tencode(raw[y*r.Dx()*3:(y+1)*r.Dx()*3], src.Row(r.Min.Y+y, r.Min.X, r.Dx()))
		}
		want, got := make([]byte, len(raw)), make([]byte, len(raw))
		tightGradient(want, raw, r.Dx(), r.Dy())
		tightGradientBGRA(got, src, r)
		if !bytes.Equal(want, got) {
			t.Fatalf("direct gradient differs for %v", r)
		}
		dst, _ := frame.New(src.Width, src.Height, 0)
		decodeTightRGBGradient(dst, r, got)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			if !bytes.Equal(dst.Row(y, r.Min.X, r.Dx()), src.Row(y, r.Min.X, r.Dx())) {
				t.Fatalf("gradient decode differs %v row %d", r, y)
			}
		}
	}
}
