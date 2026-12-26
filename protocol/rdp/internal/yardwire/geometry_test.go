package rdp

import (
	"encoding/binary"
	"fmt"
	"image"
	"math/rand/v2"
	"testing"

	clientwire "github.com/VaalaCat/go-desktop/protocol/rdp/internal/clientwire"
)

func geomFixture(w, h int, mode string) *Frame {
	f := &Frame{Width: w, Height: h, Stride: w * 4, Pix: make([]byte, w*h*4)}
	rng := rand.New(rand.NewPCG(7, 1))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint32(0xffe9eaec)
			switch mode {
			case "dense":
				v = 0xff000000 | (rng.Uint32() & 0xffffff)
			case "solid":
				v = 0xff223344
			default:
				switch {
				case y < 53:
					v = 0xff203040
				case x < 131:
					v = 0xffc9c9c9
				case y > h/3 && y < h/2 && x > w/2 && x < w-159:
					v = 0xff000000 | (rng.Uint32() & 0xffffff)
				case y > 72 && y < h-60 && x > 153 && x < w/2-73 && (y%27) < 9 && (x%63) < 47:
					v = 0xff223344
				}
			}
			binary.LittleEndian.PutUint32(f.Pix[y*f.Stride+x*4:], v)
		}
	}
	return f
}

func TestGFXSolidFillSequence(t *testing.T) {
	first := geomFixture(640, 361, "ui")
	comp := clientwire.NewCompositor()
	dec := clientwire.NewGFXDecoder(comp)
	defer dec.Close()
	// Create/reset/map as normal GFX setup, followed by two actual encoded
	// StartFrame/EndFrame sequences. Clientwire expects one complete PDU.
	w := &writer{}
	w.u32(uint32(first.Width))
	w.u32(uint32(first.Height))
	w.u32(0)
	if err := dec.Decode(gfxPDU(gfxResetGraphics, w.b)); err != nil {
		t.Fatal(err)
	}
	w = &writer{}
	w.u16(gfxSurfaceID)
	w.u16(uint16(first.Width))
	w.u16(uint16(first.Height))
	w.u8(gfxPixelFormatXRGB)
	if err := dec.Decode(gfxPDU(gfxCreateSurface, w.b)); err != nil {
		t.Fatal(err)
	}
	w = &writer{}
	w.u16(gfxSurfaceID)
	w.u16(0)
	w.u32(0)
	w.u32(0)
	if err := dec.Decode(gfxPDU(gfxMapSurfaceToOutput, w.b)); err != nil {
		t.Fatal(err)
	}
	next := &Frame{Width: first.Width, Height: first.Height, Stride: first.Stride, Pix: append([]byte(nil), first.Pix...)}
	// A change in two distant tiles, with no overdraw across the gap.
	for _, pt := range []image.Point{{319, 81}, {12, 328}} {
		binary.LittleEndian.PutUint32(next.Pix[pt.Y*next.Stride+pt.X*4:], 0xffbb1122)
	}
	var prev *Frame
	for i, f := range []*Frame{first, next} {
		pdus, st := buildGFXFrame(f, nil, changedPlanarRects(prev, f), false, photoPlanar, uint32(i), true)
		if st.solidTiles == 0 {
			t.Fatal("no solid fill used")
		}
		nFill := 0
		for len(pdus) > 0 {
			n := int(binary.LittleEndian.Uint32(pdus[4:]))
			if n < 8 || n > len(pdus) {
				t.Fatal("bad PDU size")
			}
			if binary.LittleEndian.Uint16(pdus) == gfxSolidFill {
				nFill++
			}
			if err := dec.Decode(pdus[:n]); err != nil {
				t.Fatal(err)
			}
			pdus = pdus[n:]
		}
		if nFill == 0 {
			t.Fatal("missing standard fill command")
		}
		got, w, h := comp.Picture()
		if w != f.Width || h != f.Height {
			t.Fatal("wrong surface")
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				i, j := (y*w+x)*4, y*f.Stride+x*4
				if got[i] != f.Pix[j+2] || got[i+1] != f.Pix[j+1] || got[i+2] != f.Pix[j] || got[i+3] != 255 {
					t.Fatalf("wrong decoded pixel %d,%d (sequence %d)", x, y, st.solidTiles)
				}
			}
		}
		prev = f
	}
}

func TestChangedPlanarRectBounds(t *testing.T) {
	prev := geomFixture(131, 98, "dense")
	cur := &Frame{Width: prev.Width, Height: prev.Height, Stride: prev.Stride, Pix: append([]byte(nil), prev.Pix...)}
	// Same tile opposite interior points and an odd right-edge column.
	for _, pt := range []image.Point{{7, 9}, {55, 20}, {130, 97}} {
		cur.Pix[pt.Y*cur.Stride+pt.X*4] ^= 255
	}
	want := []image.Rectangle{image.Rect(7, 9, 56, 21), image.Rect(130, 97, 131, 98)}
	got := changedPlanarRects(prev, cur)
	if len(got) != len(want) {
		t.Fatalf("rects %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rect %v != %v", got[i], want[i])
		}
	}
	full := changedTiles(prev, cur)
	if full[0] != image.Rect(0, 0, 64, 64) || full[1] != image.Rect(128, 64, 131, 98) {
		t.Fatalf("RFX alignment changed %v", full)
	}
}

func BenchmarkGeometryGFX1080p(b *testing.B) {
	for _, scene := range []string{"ui", "dense", "solid", "small-edit", "scroll"} {
		base := geomFixture(1920, 1080, scene)
		next := base
		var prev *Frame
		switch scene {
		case "small-edit", "scroll":
			prev = base
			next = &Frame{Width: base.Width, Height: base.Height, Stride: base.Stride, Pix: append([]byte(nil), base.Pix...)}
			if scene == "small-edit" {
				for y := 317; y < 343; y++ {
					for x := 551; x < 567; x++ {
						binary.LittleEndian.PutUint32(next.Pix[y*next.Stride+x*4:], 0xff554433)
					}
				}
			} else {
				copy(next.Pix, base.Pix[base.Stride*13:])
			}
		}
		for _, enabled := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/geometry=%v", scene, enabled), func(b *testing.B) {
				b.ReportAllocs()
				var wireBytes, solidTiles int64
				for b.Loop() {
					var rs []image.Rectangle
					if enabled {
						rs = changedPlanarRects(prev, next)
					} else {
						rs = changedTiles(prev, next)
					}
					pdus, st := buildGFXFrame(next, nil, rs, false, photoPlanar, 1, enabled)
					wireBytes += int64(len(pdus))
					solidTiles += int64(st.solidTiles)
				}
				b.ReportMetric(float64(wireBytes)/float64(b.N), "gfx-B/op")
				b.ReportMetric(float64(solidTiles)/float64(b.N), "solid-tiles/op")
			})
		}
	}
}
