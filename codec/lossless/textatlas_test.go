package lossless

import (
	"bytes"
	"compress/zlib"
	"image"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestTextAtlasExact(t *testing.T) {
	b, _ := frame.New(300, 160, 0)
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			p := b.Row(y, x, 1)
			p[3] = 255
			p[0] = 233
			p[1] = 233
			p[2] = 233
			if x < 30 {
				p[0] = 9
				p[1] = 20
				p[2] = 30
			}
			if y%20 >= 5 && y%20 < 18 && x >= 30 && x%18 < 9 {
				p[0] = byte(x % 18 * 13)
				p[1] = byte(y % 20 * 12)
				p[2] = byte(x % 18 * 7)
			}
		}
	}
	r := image.Rect(4, 2, 292, 158)
	p, e := EncodeTextAtlas(b, r)
	if e != nil || len(p) == 0 {
		t.Fatal(len(p), e)
	}
	dst, _ := frame.New(300, 160, 0)
	for i := range dst.Pix {
		dst.Pix[i] = 42
	}
	for _, bad := range [][]byte{p[:len(p)-1], append(bytes.Clone(p), 0)} {
		before := bytes.Clone(dst.Pix)
		if e = DecodeTextAtlas(dst, r, bad); e == nil || !bytes.Equal(before, dst.Pix) {
			t.Fatal("invalid decode mutated dst", e)
		}
	}
	if e = DecodeTextAtlas(dst, r, p); e != nil {
		t.Fatal(e)
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		if !bytes.Equal(b.Row(y, r.Min.X, r.Dx()), dst.Row(y, r.Min.X, r.Dx())) {
			t.Fatal("pixel mismatch row", y)
		}
	}
	if dst.Pix[0] != 42 {
		t.Fatal("outside modified")
	}
}

// Optional independent first-frame comparison with the real RGB24 RIV sources.
// Each candidate is checked on precisely the same rectangle and bytes; no
// capture, motion or wire framing overhead is measured here.
func TestTextAtlasRIVFirstFrame(t *testing.T) {
	dir := os.Getenv("GO_DESKTOP_RIV_INPUT_DIR")
	if dir == "" {
		t.Skip("set GO_DESKTOP_RIV_INPUT_DIR")
	}
	const w, h = 1920, 1080
	for _, name := range []string{"edit", "drag", "scroll", "plot", "shader"} {
		f, e := os.Open(filepath.Join(dir, name+".rgb"))
		if e != nil {
			t.Fatal(e)
		}
		buf := make([]byte, w*h*3)
		if _, e = io.ReadFull(f, buf); e != nil {
			t.Fatal(e)
		}
		f.Close()
		b, _ := frame.New(w, h, 0)
		for i, j := 0, 0; i < len(buf); i, j = i+3, j+4 {
			b.Pix[j] = buf[i+2]
			b.Pix[j+1] = buf[i+1]
			b.Pix[j+2] = buf[i]
			b.Pix[j+3] = 255
		}
		likely := TextAtlasLikely(b, b.Bounds())
		if likely != (name == "edit" || name == "drag" || name == "scroll") {
			t.Fatalf("unexpected first-frame geometry probe %s=%v", name, likely)
		}
		t.Logf("%s whole-frame atlas probe=%v", name, likely)
		for _, size := range []image.Point{image.Pt(256, 256), image.Pt(1920, 128)} {
			var baseline, atlasTotal, combined, atlasWins, tries int
			var baseTime, atlasTime, decodeTime time.Duration
			var ws RectWorkspace
			for y := 0; y < h; y += size.Y {
				for x := 0; x < w; x += size.X {
					r := image.Rect(x, y, min(x+size.X, w), min(y+size.Y, h))
					try := time.Now()
					p, e := ws.Encode(b, nil, r, RectOptions{Gradient: true, Solid: true, Palette: true, RankPalette: true}, nil)
					baseTime += time.Since(try)
					if e != nil {
						t.Fatal(e)
					}
					baseline += p.Bytes
					combined += p.Bytes
					if p.Mode == RectSolid {
						continue
					}
					try = time.Now()
					a, e := EncodeTextAtlas(b, r)
					atlasTime += time.Since(try)
					tries++
					if e != nil {
						t.Fatal(e)
					}
					if len(a) > 0 {
						atlasTotal += len(a)
					}
					if len(a) > 0 && len(a) < p.Bytes {
						combined += len(a) - p.Bytes
						atlasWins++
						dst, _ := frame.New(w, h, 0)
						start := time.Now()
						if e = DecodeTextAtlas(dst, r, a); e != nil {
							t.Fatal(e)
						}
						decodeTime += time.Since(start)
						for yy := r.Min.Y; yy < r.Max.Y; yy++ {
							if !bytes.Equal(b.Row(yy, r.Min.X, r.Dx()), dst.Row(yy, r.Min.X, r.Dx())) {
								t.Fatal(name, r, "mismatch")
							}
						}
					}
				}
			}
			ws.Close()
			t.Logf("%s %dx%d base=%d baseCPU=%v atlas+base=%d atlasBytes=%d atlasCPU=%v atlasDecode=%v wins=%d/%d", name, size.X, size.Y, baseline, baseTime, combined, atlasTotal, atlasTime, decodeTime, atlasWins, tries)
		}
	}
}

func atlasTestCompress(t testing.TB, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zlib.NewWriter(&b)
	if _, e := z.Write(raw); e != nil {
		t.Fatal(e)
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func TestTextAtlasMalformedTransactional(t *testing.T) {
	// Two possible exact colors, one dictionary column, 64×64 target.
	prefix := []byte{0, 2, 0, 1, 0, 0, 0, 255, 255, 255, 255, 255, 1, 1}
	valid := bytes.Clone(prefix)
	for i := 0; i < 64; i++ {
		valid = append(valid, 1)
		valid = append(valid, make([]byte, 64)...)
	}
	dst, _ := frame.New(64, 64, 0)
	if e := DecodeTextAtlas(dst, dst.Bounds(), atlasTestCompress(t, valid)); e != nil {
		t.Fatal(e)
	}
	badCount := bytes.Clone(valid)
	badCount[0] = 255
	badLength := bytes.Clone(valid)
	badLength[12] = 25
	badRank := bytes.Clone(valid)
	badRank[13] = 2
	badColumn := bytes.Clone(valid)
	badColumn[15] = 1
	// Fail on last scanline to verify no partial paint from earlier valid rows.
	lateBad := bytes.Clone(valid)
	lateBad[len(lateBad)-1] = 1
	invalid := [][]byte{badCount, badLength, badRank, badColumn, lateBad,
		valid[:len(valid)-1], append(bytes.Clone(valid), 0),
		append(bytes.Clone(prefix), 0, 65, 0), // RLE overflow
		append(bytes.Clone(prefix), 0, 0, 0),  // zero RLE
		append(bytes.Clone(prefix), 0, 1, 2),  // bad RLE color
		append(bytes.Clone(prefix), 25),       // oversized band
	}
	for i, raw := range invalid {
		before := bytes.Clone(dst.Pix)
		if e := DecodeTextAtlas(dst, dst.Bounds(), atlasTestCompress(t, raw)); e == nil || !bytes.Equal(before, dst.Pix) {
			t.Fatalf("bad fixture %d accepted or committed: %v", i, e)
		}
	}
	// Valid compressed payload but invalid destination stride must be rejected.
	wrong := *dst
	wrong.Stride = 1
	if e := DecodeTextAtlas(&wrong, dst.Bounds(), atlasTestCompress(t, valid)); e == nil {
		t.Fatal("invalid stride accepted")
	}
}

func FuzzTextAtlasDecode(f *testing.F) {
	f.Add([]byte{0, 1, 0, 0, 0, 0, 0, 255, 0, 64, 0})
	f.Add([]byte{0, 2, 0, 1, 0, 0, 0, 255, 255, 255, 255, 255, 1, 1, 1, 0})
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 16384 {
			return
		}
		dst, _ := frame.New(64, 64, 0)
		for i := range dst.Pix {
			dst.Pix[i] = 123
		}
		before := bytes.Clone(dst.Pix)
		e := DecodeTextAtlas(dst, dst.Bounds(), atlasTestCompress(t, raw))
		if e != nil && !bytes.Equal(before, dst.Pix) {
			t.Fatal("malformed atlas changed destination")
		}
	})
}
