package rfb

import (
	"bufio"
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

// All four standard Tight streams interleave without resets or dictionary
// cross-contamination. Export exact codec payloads for an independent noVNC
// decoder fixture when explicitly requested.
func TestEnhancedTightStreamRoundtrip(t *testing.T) {
	const w, h = 640, 360
	texture := compressionFrames("texture", 3)
	noise := compressionFrames("noise", 2)
	rng := rand.New(rand.NewSource(89))
	palette, _ := frame.New(w, h, 0)
	for i := 0; i < w*h; i++ {
		c := byte(rng.Intn(256))
		if i < 256 {
			c = byte(i)
		}
		palette.Pix[i*4], palette.Pix[i*4+1], palette.Pix[i*4+2], palette.Pix[i*4+3] = c, c*17, c*37, 255
	}
	general := texture[1].Clone()
	for y := 0; y < h; y += 11 {
		row := general.Row(y, 0, w)
		rng.Read(row)
		for i := 3; i < len(row); i += 4 {
			row[i] = 255
		}
	}
	mono, _ := frame.New(w, h, 0)
	solid, _ := frame.New(w, h, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			c := byte((x/7 + y/3) % 2 * 200)
			mono.Pix[i], mono.Pix[i+1], mono.Pix[i+2], mono.Pix[i+3] = c, c, 0, 255
			solid.Pix[i], solid.Pix[i+1], solid.Pix[i+2], solid.Pix[i+3] = 4, 87, 180, 255
		}
	}
	fixtures := []struct {
		name string
		f    *frame.Buffer
		mode byte
	}{
		{"dense", texture[0], 7}, {"palette256", palette, 6}, {"raw", noise[0], 0}, {"general-gradient", general, 5},
		{"mono", mono, 6}, {"solid", solid, 8}, {"dense-again", texture[2], 7}, {"palette-again", palette, 6}, {"raw-again", noise[1], 0}, {"general-gradient-again", general, 5},
	}
	var enc tightEncoder
	var dec tightDecoder
	dst, _ := frame.New(w, h, 0)
	for i, v := range fixtures {
		var wire bytes.Buffer
		wr := bufio.NewWriter(&wire)
		if e := enc.encode(wr, v.f, v.f.Bounds(), DefaultPixelFormat()); e != nil {
			t.Fatal(e)
		}
		wr.Flush()
		data := wire.Bytes()
		if got := data[0] >> 4; got != v.mode {
			t.Fatalf("%s control stream=%x wanted=%x", v.name, got, v.mode)
		}
		if v.name == "palette256" && data[2] != 255 {
			t.Fatalf("expected 256-palette count byte, got %d", data[2])
		}
		if err := dec.decode(bufio.NewReader(bytes.NewReader(data)), dst, dst.Bounds(), DefaultPixelFormat()); err != nil {
			t.Fatalf("decode %s: %v", v.name, err)
		}
		if !bytes.Equal(dst.Pix, v.f.Pix) {
			t.Fatalf("%s pixel mismatch", v.name)
		}
		if dir := os.Getenv("GO_DESKTOP_TIGHT_EXPORT_DIR"); dir != "" {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.wire", i)), data, 0600); err != nil {
				t.Fatal(err)
			}
			want := append([]byte(nil), v.f.Pix...)
			for j := 0; j < len(want); j += 4 {
				want[j], want[j+2] = want[j+2], want[j]
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.rgba", i)), want, 0600); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s stream mode %d wire %d exact", v.name, v.mode, len(data))
	}
}
