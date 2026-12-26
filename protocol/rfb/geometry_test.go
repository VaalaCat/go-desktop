package rfb

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
)

func geometryFixture(w, h int, mode string) *frame.Buffer {
	f, _ := frame.New(w, h, 0)
	rng := rand.New(rand.NewPCG(1, 19))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := f.Row(y, x, 1)
			v := uint32(0xffe8e9ea)
			switch mode {
			case "dense":
				v = 0xff000000 | (rng.Uint32() & 0xffffff)
			case "solid":
				v = 0xff223344
			case "island":
				v = 0xffe8e9ea
				if x > w/2-101 && x < w/2+100 && y > h/2-91 && y < h/2+92 {
					v = 0xff000000 | (rng.Uint32() & 0xffffff)
				}
			default:
				// Broad nonaligned fills surrounding a multicolor image.
				switch {
				case y < 53:
					v = 0xff1a2940
				case x < 131:
					v = 0xffdadee2
				case x > w/2-63 && x < w-159 && y > h/3+7 && y < h/2+71:
					v = 0xff000000 | (rng.Uint32() & 0xffffff)
				case x > 153 && x < w/2-73 && y > 72 && y < h-60 && (y%27) < 9 && (x%63) < 47:
					v = 0xff192533
				}
			}
			binary.LittleEndian.PutUint32(p, v)
		}
	}
	return f
}

func decodeGeometryWire(t *testing.T, data []byte, out *frame.Buffer, zd *zrleDecoder, td *tightDecoder) map[int32]int {
	t.Helper()
	r := bufio.NewReader(bytes.NewReader(data))
	var head [4]byte
	if _, e := io.ReadFull(r, head[:]); e != nil || head[0] != 0 {
		t.Fatalf("header %x %v", head, e)
	}
	count := int(binary.BigEndian.Uint16(head[2:]))
	encs := make(map[int32]int)
	p := DefaultPixelFormat()
	for i := 0; i < count; i++ {
		var h [12]byte
		if _, e := io.ReadFull(r, h[:]); e != nil {
			t.Fatal(e)
		}
		x, y, w, hh := int(binary.BigEndian.Uint16(h[:])), int(binary.BigEndian.Uint16(h[2:])), int(binary.BigEndian.Uint16(h[4:])), int(binary.BigEndian.Uint16(h[6:]))
		rec := image.Rect(x, y, x+w, y+hh)
		enc := int32(binary.BigEndian.Uint32(h[8:]))
		encs[enc]++
		switch enc {
		case EncodingZRLE:
			if e := zd.decode(r, out, rec, p); e != nil {
				t.Fatal(e)
			}
		case EncodingTight:
			if e := td.decode(r, out, rec, p); e != nil {
				t.Fatal(e)
			}
		case EncodingRaw:
			for yy := rec.Min.Y; yy < rec.Max.Y; yy++ {
				if _, e := io.ReadFull(r, out.Row(yy, x, w)); e != nil {
					t.Fatal(e)
				}
			}
		default:
			t.Fatalf("unexpected wire encoding %d", enc)
		}
	}
	if _, e := r.ReadByte(); e != io.EOF {
		t.Fatalf("trailing body %v", e)
	}
	return encs
}

func TestGeometryNegotiatedExact(t *testing.T) {
	first := geometryFixture(1024, 640, "ui")
	next := scroll(first, 13)
	third := geometryFixture(1024, 640, "solid")
	for _, cfg := range []struct {
		name          string
		tight, prefer bool
	}{
		{"strict-zrle", false, false},
		{"normal-lossless", true, false},
		{"tight-preferred", true, true},
	} {
		t.Run(cfg.name, func(t *testing.T) {
			// Actual server and client, plus a separate wire enumeration below.
			s := connectTest(t, first, ClientConfig{AllowNone: true, DisableTight: !cfg.tight, PreferTight: cfg.prefer, DisableCopyRect: true}, ServerConfig{AllowNone: true}, false)
			assertPixels(t, first, request(t, s.c, first.Bounds(), false).Buffer)
			for _, f := range []*frame.Buffer{next, third} {
				if err := s.d.Publish(f); err != nil {
					t.Fatal(err)
				}
				assertPixels(t, f, request(t, s.c, f.Bounds(), true).Buffer)
			}
			var zd zrleDecoder
			var td tightDecoder
			var ze zrleEncoder
			var te tightEncoder
			out, _ := frame.New(first.Width, first.Height, 0)
			for _, f := range []*frame.Buffer{first, next, third, first} {
				var network bytes.Buffer
				w := bufio.NewWriter(&network)
				rects := []image.Rectangle{f.Bounds()}
				if cfg.prefer {
					rects = splitTight(rects, 4096)
				}
				if err := writeUpdate(w, f, nil, rects, DefaultPixelFormat(), &ze, true, &te, cfg.tight, cfg.prefer, cursorDelta{}, 4096, nil); err != nil {
					t.Fatal(err)
				}
				actual := decodeGeometryWire(t, network.Bytes(), out, &zd, &td)
				assertPixels(t, f, out)
				if !cfg.tight && (actual[EncodingZRLE] == 0 || len(actual) != 1) {
					t.Fatalf("strict ZRLE wire negotiation violated: %v", actual)
				}
				if cfg.tight && f == first && actual[EncodingTight] == 0 {
					t.Fatalf("normal lossless never used Tight fill: %v", actual)
				}
				t.Logf("wire %v %d bytes", actual, network.Len())
			}
		})
	}
}

func TestGeometryLimitAndDense(t *testing.T) {
	dense := geometryFixture(640, 480, "dense")
	if p := planGeometry(dense, []image.Rectangle{dense.Bounds()}, 16, true, true); p != nil {
		t.Fatalf("dense partition: %v", p)
	}
	ui := geometryFixture(1280, 720, "ui")
	r := ui.Bounds()
	if p := planGeometry(ui, []image.Rectangle{r}, 1, true, true); len(p) > 1 {
		t.Fatal("rectangle budget exceeded")
	}
	if p := planGeometry(ui, []image.Rectangle{r}, 16, false, false); p != nil {
		t.Fatal("unnegotiated compressed geometry")
	}
}

func BenchmarkGeometryUpdate1080p(b *testing.B) {
	for _, scene := range []string{"ui", "island", "dense", "solid", "scroll-repair"} {
		f := geometryFixture(1920, 1080, scene)
		r := f.Bounds()
		if scene == "scroll-repair" {
			r = image.Rect(0, 1067, 1920, 1080)
		}
		for _, profile := range []struct {
			name          string
			tight, prefer bool
		}{
			{"zrle-only", false, false}, {"normal", true, false}, {"tight-preferred", true, true},
		} {
			for _, enabled := range []bool{false, true} {
				b.Run(fmt.Sprintf("%s/%s/geometry=%v", scene, profile.name, enabled), func(b *testing.B) {
					var ze zrleEncoder
					var te tightEncoder
					var data bytes.Buffer
					w := bufio.NewWriter(&data)
					limit := 0
					if enabled {
						limit = 4096
					}
					rs := []image.Rectangle{r}
					if profile.prefer {
						rs = splitTight(rs, 4096)
					}
					// Prime codec state, then measure continuing stream.
					if err := writeUpdate(w, f, nil, rs, DefaultPixelFormat(), &ze, true, &te, profile.tight, profile.prefer, cursorDelta{}, limit, nil); err != nil {
						b.Fatal(err)
					}
					b.ReportAllocs()
					n := int64(0)
					for b.Loop() {
						data.Reset()
						if err := writeUpdate(w, f, nil, rs, DefaultPixelFormat(), &ze, true, &te, profile.tight, profile.prefer, cursorDelta{}, limit, nil); err != nil {
							b.Fatal(err)
						}
						n += int64(data.Len())
					}
					b.ReportMetric(float64(n)/float64(b.N), "wire-B/op")
				})
			}
		}
	}
}

func TestNativeSmallPaletteMatchesReference(t *testing.T) {
	for _, kind := range []string{"ui", "dense", "solid"} {
		f := geometryFixture(139, 103, kind)
		var fast, reference zrleEncoder
		for y := 0; y < f.Height; y += 64 {
			for x := 0; x < f.Width; x += 64 {
				r := image.Rect(x, y, min(x+64, f.Width), min(y+64, f.Height))
				a := fast.encodeTileMode(f, r, DefaultPixelFormat(), true)
				b := reference.encodeTileMode(f, r, DefaultPixelFormat(), false)
				if !bytes.Equal(a, b) {
					t.Fatalf("palette bytes differ for %s %v: %d != %d", kind, r, len(a), len(b))
				}
			}
		}
	}
	for colors := 2; colors <= 17; colors++ {
		f, _ := frame.New(64, 64, 0)
		for y := 0; y < 64; y++ {
			for x := 0; x < 64; x++ {
				v := uint32(((x/4 + y/3) % colors) * 0x10103)
				// Alpha is ignored by default CPIXEL, by both paths.
				binary.LittleEndian.PutUint32(f.Row(y, x, 1), v|uint32(x)<<24)
			}
		}
		var a, b zrleEncoder
		fast := a.encodeTileMode(f, f.Bounds(), DefaultPixelFormat(), true)
		ref := b.encodeTileMode(f, f.Bounds(), DefaultPixelFormat(), false)
		if !bytes.Equal(fast, ref) {
			t.Fatalf("%d palette differs", colors)
		}
	}
}

func BenchmarkNativeSmallPalette(b *testing.B) {
	for _, scene := range []string{"ui", "dense", "palette16"} {
		f := geometryFixture(640, 360, scene)
		if scene == "palette16" {
			f = compressionFrames("ui16", 1)[0]
		}
		var rs []image.Rectangle
		for y := 0; y < f.Height; y += 64 {
			for x := 0; x < f.Width; x += 64 {
				rs = append(rs, image.Rect(x, y, min(x+64, f.Width), min(y+64, f.Height)))
			}
		}
		for _, mode := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/native=%v", scene, mode), func(b *testing.B) {
				var enc zrleEncoder
				b.ReportAllocs()
				var n int64
				for b.Loop() {
					for _, r := range rs {
						n += int64(len(enc.encodeTileMode(f, r, DefaultPixelFormat(), mode)))
					}
				}
				b.ReportMetric(float64(n)/float64(b.N), "filtered-B/op")
			})
		}
	}
}

// Persistent partial-row snapshots exercise two independent scratch lanes
// during solid detection and the no-intermediate native palette path.
func TestGeometryPersistentRows(t *testing.T) {
	first := geometryFixture(1024, 640, "ui")
	next := first.Clone()
	damage := image.Rect(317, 151, 382, 241)
	for y := damage.Min.Y; y < damage.Max.Y; y++ {
		for x := damage.Min.X; x < damage.Max.X; x++ {
			binary.LittleEndian.PutUint32(next.Row(y, x, 1), 0xff556677)
		}
	}
	reader := framestore.DecodedSnapshot(first, next, []image.Rectangle{damage}, nil)
	if _, ok := reader.(frame.ScratchPixelReader); !ok {
		t.Fatal("fixture must use persistent scratch rows")
	}
	for _, tight := range []bool{false, true} {
		var data bytes.Buffer
		w := bufio.NewWriter(&data)
		var ze zrleEncoder
		var te tightEncoder
		if err := writeUpdate(w, reader, nil, []image.Rectangle{reader.Bounds()}, DefaultPixelFormat(), &ze, true, &te, tight, false, cursorDelta{}, 4096, nil); err != nil {
			t.Fatal(err)
		}
		out, _ := frame.New(next.Width, next.Height, 0)
		var zd zrleDecoder
		var td tightDecoder
		decodeGeometryWire(t, data.Bytes(), out, &zd, &td)
		assertPixels(t, next, out)
	}
}

func TestStrictZRLEIslandPartition(t *testing.T) {
	f := geometryFixture(1920, 1080, "island")
	parts := planGeometry(f, []image.Rectangle{f.Bounds()}, 4096, true, false)
	if len(parts) < 2 {
		t.Fatalf("expected mixed-tile partition; got %v", parts)
	}
	var a, b bytes.Buffer
	for _, x := range []struct {
		out    *bytes.Buffer
		budget int
	}{{&a, 0}, {&b, 4096}} {
		var ze zrleEncoder
		w := bufio.NewWriter(x.out)
		if err := writeUpdate(w, f, nil, []image.Rectangle{f.Bounds()}, DefaultPixelFormat(), &ze, true, nil, false, false, cursorDelta{}, x.budget, nil); err != nil {
			t.Fatal(err)
		}
		dst, _ := frame.New(f.Width, f.Height, 0)
		var zd zrleDecoder
		var td tightDecoder
		encs := decodeGeometryWire(t, x.out.Bytes(), dst, &zd, &td)
		assertPixels(t, f, dst)
		if encs[EncodingZRLE] == 0 || len(encs) != 1 {
			t.Fatal(encs)
		}
	}
	if b.Len() >= a.Len() {
		t.Fatalf("island geometry wire bytes not improved: %d -> %d", a.Len(), b.Len())
	}
	t.Logf("strict ZRLE embedded image: %d -> %d wire bytes; %d exact rectangles", a.Len(), b.Len(), len(parts))
}
