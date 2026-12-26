package rfb

import (
	"bufio"
	"bytes"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestSmallFillUsesCompactEncodings(t *testing.T) {
	b := picture(100, 100)
	for _, tight := range []bool{true, false} {
		cfg := ClientConfig{AllowNone: true, DisableTight: !tight, DisableZRLE: tight, PreferTight: tight}
		s := connectTest(t, b, cfg, ServerConfig{AllowNone: true}, true)
		assertPixels(t, b, request(t, s.c, b.Bounds(), false).Buffer)
		next := b.Clone()
		for y := 10; y < 22; y++ {
			row := next.Row(y, 10, 12)
			for i := 0; i < len(row); i += 4 {
				row[i], row[i+1], row[i+2], row[i+3] = 1, 7, 99, 255
			}
		}
		if e := s.d.Publish(next); e != nil {
			t.Fatal(e)
		}
		assertPixels(t, next, request(t, s.c, next.Bounds(), true).Buffer)
		var wire bytes.Buffer
		w := bufio.NewWriter(&wire)
		if e := writeUpdate(w, next, nil, []image.Rectangle{image.Rect(10, 10, 22, 22)}, DefaultPixelFormat(), &zrleEncoder{}, !tight, &tightEncoder{}, tight, tight, cursorDelta{}, 4096, nil); e != nil {
			t.Fatal(e)
		}
		if n := wire.Len(); n > 100 {
			t.Fatalf("small solid too expensive: %v %d bytes", tight, n)
		}
	}
}
func TestGradientFilterIsLosslessAndSeparateStream(t *testing.T) {
	const w, h = 256, 160
	var enc tightEncoder
	var dec tightDecoder
	for n := 0; n < 3; n++ {
		b, _ := frame.New(w, h, 0)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				i := (y*w + x) * 4
				b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = byte(x+y+n*7), byte(y*2+x/3), byte(x/2+y/2+n*3), 255
			}
		}
		var out bytes.Buffer
		writer := bufio.NewWriter(&out)
		if e := enc.encode(writer, b, b.Bounds(), DefaultPixelFormat()); e != nil {
			t.Fatal(e)
		}
		writer.Flush()
		raw := out.Bytes()
		// General and dense gradients use independent standard Tight streams
		// (IDs 1 and 3); neither should share the raw or palette dictionary.
		if len(raw) < 2 || (raw[0] != 0x50 && raw[0] != 0x70) || raw[1] != 2 {
			t.Fatalf("gradient not selected %v", raw[:min(3, len(raw))])
		}
		if len(raw) > w*h*3/4 {
			t.Fatalf("gradient unexpectedly large %d", len(raw))
		}
		got, _ := frame.New(w, h, 0)
		if e := dec.decode(bufio.NewReader(&out), got, got.Bounds(), DefaultPixelFormat()); e != nil {
			t.Fatal(e)
		}
		assertPixels(t, b, got)
	}
}
func TestSparseHintsDoNotScanGap(t *testing.T) {
	b := picture(200, 200)
	base, _ := newBaseline(200, 200, 0)
	base.setFull(b)
	next := b.Clone()
	next.Row(2, 2, 1)[0] ^= 255
	next.Row(197, 197, 1)[0] ^= 255
	hs := []image.Rectangle{image.Rect(2, 2, 3, 3), image.Rect(197, 197, 198, 198), image.Rect(1, 1, 4, 4)}
	rects := base.dirtyHints(next, next.Bounds(), hs, 64, 64)
	if len(rects) != 2 {
		t.Fatal(rects)
	}
	for _, r := range rects {
		if r.Dx() != 1 || r.Dy() != 1 {
			t.Fatal("hint gap included", r)
		}
	}
}

func TestTightExternalFixture(t *testing.T) {
	out := os.Getenv("GO_DESKTOP_TIGHT_FIXTURE")
	if out == "" {
		t.Skip("external decoder fixture not requested")
	}
	if e := os.MkdirAll(out, 0700); e != nil {
		t.Fatal(e)
	}
	var enc tightEncoder
	for n := 0; n < 4; n++ {
		b, _ := frame.New(256, 160, 0)
		rgba := make([]byte, len(b.Pix))
		for y := 0; y < b.Height; y++ {
			for x := 0; x < b.Width; x++ {
				i := (y*b.Width + x) * 4
				if n%2 == 0 {
					b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = byte(x+y+n*7), byte(y*2+x/3), byte(x/2+y/2+n*3), 255
				} else {
					v := byte((x*13 + y*7 + n*31) ^ x*y)
					b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = v, byte(v*5), byte(x^y), 255
				}
				rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = b.Pix[i+2], b.Pix[i+1], b.Pix[i], 255
			}
		}
		var wire bytes.Buffer
		wr := bufio.NewWriter(&wire)
		if e := enc.encode(wr, b, b.Bounds(), DefaultPixelFormat()); e != nil {
			t.Fatal(e)
		}
		wr.Flush()
		if e := os.WriteFile(filepath.Join(out, fmt.Sprintf("%d.wire", n)), wire.Bytes(), 0600); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(out, fmt.Sprintf("%d.rgba", n)), rgba, 0600); e != nil {
			t.Fatal(e)
		}
	}
}
