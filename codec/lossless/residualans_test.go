package lossless

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"io"
	"math/bits"
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func residualFixture(n int) []byte {
	r := rand.New(rand.NewSource(17))
	b := make([]byte, n*3)
	for i := 0; i < n; i++ {
		g := byte(r.Intn(5) - 2)
		b[i*3], b[i*3+1], b[i*3+2] = g+byte(r.Intn(3)-1), g, g+byte(r.Intn(3)-1)
	}
	return b
}

func TestResidualANSExact(t *testing.T) {
	for _, n := range []int{683, 684, 685, 686, 4096, 65536} {
		b := residualFixture(n)
		// Force signed wrap and nonzero rare symbols.
		copy(b, []byte{128, 127, 255, 0, 129, 1})
		p, e := EncodeResidualANS(b)
		if e != nil || len(p) == 0 {
			t.Fatal(n, len(p), e)
		}
		out := make([]byte, len(b))
		if e = DecodeResidualANS(out, p); e != nil || !bytes.Equal(out, b) {
			t.Fatal(n, e)
		}
	}
	// Most symbols are rare but every 8-bit value occurs, including at
	// maximum permitted residual length. Exercise full alphabet and bounds.
	full := make([]byte, ResidualANSMaxBytes/3*3)
	for i := 0; i < 256; i++ {
		full[i*3] = byte(i)
		full[i*3+1] = byte(i * 7)
		full[i*3+2] = byte(i * 11)
	}
	for _, b := range [][]byte{make([]byte, 3072), bytes.Repeat([]byte{5, 255, 128}, 4096), full} {
		p, e := EncodeResidualANS(b)
		out := make([]byte, len(b))
		if e != nil || len(p) == 0 {
			t.Fatal(e)
		}
		if e = DecodeResidualANS(out, p); e != nil || !bytes.Equal(out, b) {
			t.Fatal(e)
		}
	}
}

func TestResidualANSBoundsAndRollback(t *testing.T) {
	b := residualFixture(4096)
	p, e := EncodeResidualANS(b)
	if e != nil || len(p) == 0 {
		t.Fatal(e)
	}
	alien := bytes.Clone(p)
	binary.LittleEndian.PutUint32(alien, 0xffffffff)
	zero := bytes.Clone(p)
	binary.LittleEndian.PutUint32(zero, 0)
	badFreq := bytes.Clone(p)
	badFreq[15], badFreq[16] = 0, 0
	badState := bytes.Clone(p)
	k := int(binary.LittleEndian.Uint16(badState[12:]))
	binary.LittleEndian.PutUint32(badState[14+k*3:], 0)
	malformed := [][]byte{alien, zero, badFreq, badState, p[:len(p)-1], append(bytes.Clone(p), 0)}
	// Length/state validation in the last plane.
	last := bytes.Clone(p)
	start := 12 + int(binary.LittleEndian.Uint32(last)) + int(binary.LittleEndian.Uint32(last[4:]))
	last[start] = 0
	last[start+1] = 0
	malformed = append(malformed, last)
	out := bytes.Repeat([]byte{19}, len(b))
	for i, bad := range malformed {
		before := bytes.Clone(out)
		if e = DecodeResidualANS(out, bad); e == nil || !bytes.Equal(before, out) {
			t.Fatalf("case %d bad packet changed destination: %v", i, e)
		}
	}
	for _, n := range []int{0, 2046, 2048, ResidualANSMaxBytes + 1} {
		if p, e = EncodeResidualANS(make([]byte, n)); e != nil || len(p) != 0 {
			t.Fatal("invalid size accepted", n, e)
		}
	}
	random := make([]byte, len(b))
	rand.New(rand.NewSource(2)).Read(random)
	if p, e = EncodeResidualANS(random); e != nil || len(p) != 0 {
		t.Fatal("incompressible candidate accepted", len(p), e)
	}
}

func TestResidualANSReciprocal(t *testing.T) {
	for f := uint32(1); f < resANSTotal; f++ {
		shift := uint(31 + bits.Len32(f-1))
		s := ansEncoderSymbol{complement: uint16(resANSTotal - f), start: 0, mul: uint32(((uint64(1) << shift) + uint64(f) - 1) / uint64(f)), shift: uint8(shift), limit: f << 19}
		for _, x := range []uint32{resANSBase, s.limit - 1, s.limit, s.limit + 1, resANSUpper - 1} {
			if x < resANSBase || x >= resANSUpper {
				continue
			}
			buf := make([]byte, 2)
			got, pos := ansPut(x, &s, buf, 2)
			if x >= s.limit {
				x >>= 16
				if pos != 0 {
					t.Fatal("renorm", f)
				}
			}
			want := (x/f)*resANSTotal + x%f
			if got != want {
				t.Fatalf("division f=%d x=%d got=%d want=%d", f, x, got, want)
			}
		}
	}
}

// Short explicitly selected same-input codec benchmark. Uses RGB24 source
// outside timings, exact current Tight RGB residual on 256×256 rectangles.
func TestResidualANSRIVShader(t *testing.T) {
	path := os.Getenv("GO_DESKTOP_RIV_SHADER")
	if path == "" {
		t.Skip("set GO_DESKTOP_RIV_SHADER")
	}
	nframes := 1
	if v := os.Getenv("GO_DESKTOP_RIV_SHADER_FRAMES"); v != "" {
		nframes, _ = strconv.Atoi(v)
	}
	if nframes < 1 || nframes > 6 {
		t.Fatal("frame count")
	}
	f, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	const w, h = 1920, 1080
	raw := make([]byte, w*h*3)
	z1, _ := zlib.NewWriterLevel(io.Discard, zlib.BestSpeed)
	z8, _ := zlib.NewWriterLevel(io.Discard, 8)
	var zbuf bytes.Buffer
	for n := 0; n < nframes; n++ {
		if _, e = io.ReadFull(f, raw); e != nil {
			t.Fatal(e)
		}
		b, _ := frame.New(w, h, 0)
		for i, j := 0, 0; i < len(raw); i, j = i+3, j+4 {
			b.Pix[j], b.Pix[j+1], b.Pix[j+2], b.Pix[j+3] = raw[i+2], raw[i+1], raw[i], 255
		}
		c, _ := frame.New(w, h, 0)
		var totals [3]int
		var enc, dec [3]time.Duration
		dense, selected, likely := 0, 0, 0
		for y := 0; y < h; y += 256 {
			for x := 0; x < w; x += 256 {
				r := image.Rect(x, y, min(x+256, w), min(y+256, h))
				data := make([]byte, r.Dx()*r.Dy()*3)
				EncodeGradient(data, b, r)
				if ResidualANSLikely(data) {
					likely++
				}
				if DenseResidual(data) {
					dense++
				}
				for i, z := range []*zlib.Writer{z1, z8} {
					st := time.Now()
					zbuf.Reset()
					z.Reset(&zbuf)
					_, e = z.Write(data)
					if e != nil {
						t.Fatal(e)
					}
					if e = z.Close(); e != nil {
						t.Fatal(e)
					}
					enc[i] += time.Since(st)
					totals[i] += zbuf.Len()
					out := make([]byte, len(data))
					st = time.Now()
					zr, e := zlib.NewReader(bytes.NewReader(zbuf.Bytes()))
					if e != nil {
						t.Fatal(e)
					}
					_, e = io.ReadFull(zr, out)
					if e == nil {
						var end [1]byte
						n, err := zr.Read(end[:])
						if n != 0 || err != io.EOF {
							t.Fatalf("invalid zlib terminator %d %v", n, err)
						}
					}
					zr.Close()
					dec[i] += time.Since(st)
					if e != nil || !bytes.Equal(out, data) {
						t.Fatal("zlib mismatch", e)
					}
				}
				st := time.Now()
				p, e := EncodeResidualANS(data)
				enc[2] += time.Since(st)
				if e != nil {
					t.Fatal(e)
				}
				if len(p) == 0 {
					t.Fatal("shader rejected", n, r)
				}
				totals[2] += len(p)
				selected++
				out := make([]byte, len(data))
				st = time.Now()
				e = DecodeResidualANS(out, p)
				dec[2] += time.Since(st)
				if e != nil || !bytes.Equal(out, data) {
					t.Fatal("ANS residual mismatch", n, r, e)
				}
				// Validate full reconstructed opaque BGRA outside timings.
				DecodeGradient(c, r, out)
				for yy := r.Min.Y; yy < r.Max.Y; yy++ {
					if !bytes.Equal(c.Row(yy, r.Min.X, r.Dx()), b.Row(yy, r.Min.X, r.Dx())) {
						t.Fatal("BGRA mismatch", n, r, yy)
					}
				}
			}
		}
		t.Logf("shader frame %d rects=%d dense=%d likely=%d zlib1=%d enc=%v dec=%v zlib8=%d enc=%v dec=%v channelANS=%d enc=%v dec=%v", n, selected, dense, likely, totals[0], enc[0], dec[0], totals[1], enc[1], dec[1], totals[2], enc[2], dec[2])
	}
}

func FuzzResidualANSDecode(f *testing.F) {
	b := residualFixture(683)
	p, e := EncodeResidualANS(b)
	if e != nil || len(p) == 0 {
		f.Fatal(e)
	}
	f.Add(p)
	f.Add([]byte{0, 0, 0})
	f.Fuzz(func(t *testing.T, p []byte) {
		if len(p) >= len(b) {
			return
		}
		out := bytes.Repeat([]byte{127}, len(b))
		before := bytes.Clone(out)
		if e := DecodeResidualANS(out, p); e != nil && !bytes.Equal(before, out) {
			t.Fatal("malformed packet changed dst")
		}
	})
}

func BenchmarkResidualANSShaderTile(b *testing.B) {
	path := os.Getenv("GO_DESKTOP_RIV_SHADER")
	if path == "" {
		b.Skip("set GO_DESKTOP_RIV_SHADER")
	}
	f, e := os.Open(path)
	if e != nil {
		b.Fatal(e)
	}
	defer f.Close()
	rgb := make([]byte, 1920*256*3)
	if _, e = io.ReadFull(f, rgb); e != nil {
		b.Fatal(e)
	}
	src, _ := frame.New(256, 256, 0)
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			i := (y*1920 + x + 512) * 3
			j := (y*256 + x) * 4
			src.Pix[j], src.Pix[j+1], src.Pix[j+2], src.Pix[j+3] = rgb[i+2], rgb[i+1], rgb[i], 255
		}
	}
	r := make([]byte, 256*256*3)
	EncodeGradient(r, src, src.Bounds())
	packet, e := EncodeResidualANS(r)
	if e != nil || len(packet) == 0 {
		b.Fatal(e, len(packet))
	}
	dst := make([]byte, len(r))
	b.Run("encode", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			p, e := EncodeResidualANS(r)
			if e != nil || len(p) != len(packet) {
				b.Fatal(e)
			}
		}
	})
	b.Run("decode", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if e := DecodeResidualANS(dst, packet); e != nil {
				b.Fatal(e)
			}
		}
		b.StopTimer()
		if !bytes.Equal(r, dst) {
			b.Fatal("incorrect residual")
		}
	})
}

func TestNativeANSLanesExactAndBounds(t *testing.T) {
	rng := rand.New(rand.NewSource(541))
	for _, n := range []int{1024, 1025, 1026, 1027, 4097} {
		want := make([]byte, n)
		var hist [256]uint32
		for i := range want {
			want[i] = byte(rng.Intn(23))
			hist[want[i]]++
		}
		packet := encodeANSPlane(nil, want, &hist, make([]byte, 2*n))
		k := int(binary.LittleEndian.Uint16(packet))
		model := packet[2 : 2+k*3]
		var table [resANSTotal]uint32
		var at uint32
		for i := 0; i < k; i++ {
			sym, f := model[3*i], uint32(binary.LittleEndian.Uint16(model[3*i+1:]))
			for j := uint32(0); j < f; j++ {
				table[at+j] = uint32(sym)<<24 | f<<resANSScale | j
			}
			at += f
		}
		rest := packet[2+k*3:]
		states := [4]uint32{binary.LittleEndian.Uint32(rest), binary.LittleEndian.Uint32(rest[4:]), binary.LittleEndian.Uint32(rest[8:]), binary.LittleEndian.Uint32(rest[12:])}
		wire := rest[16:]
		native, portable := make([]byte, n), make([]byte, n)
		if valid, used := decodeANSLanesNative(native, wire, &table, &states); !used {
			t.Skip("native ANS decoder unavailable")
		} else if !valid || !bytes.Equal(native, want) {
			t.Fatal("native ANS mismatch", n)
		}
		for trial := 0; trial < 128; trial++ {
			bad := bytes.Clone(wire)
			if trial%4 == 0 {
				bad = bad[:len(bad)-2]
			} else if trial%4 == 1 {
				bad = append(bad, 0, 0)
			} else {
				bad[rng.Intn(len(bad))] ^= byte(1 + rng.Intn(255))
			}
			valid, _ := decodeANSLanesNative(native, bad, &table, &states)
			err := decodeANSLanesPortable(portable, bad, &table, states)
			if valid != (err == nil) || valid && !bytes.Equal(native, portable) {
				t.Fatalf("native/portable acceptance mismatch n=%d trial=%d", n, trial)
			}
		}
	}
}

func TestNativeANSEncoderExactStream(t *testing.T) {
	// Exercise every nontrivial normalized frequency, both complementary
	// symbols, each residual lane tail, and exact reverse-word boundaries.
	rng := rand.New(rand.NewSource(417))
	plane := make([]byte, 1027)
	nativeWords, portableWords := make([]byte, 2*len(plane)), make([]byte, 2*len(plane))
	for freq := uint32(1); freq < resANSTotal; freq++ {
		n := 1024 + int(freq%4)
		for i := 0; i < n; i++ {
			plane[i] = byte(rng.Intn(2))
		}
		var table [256]ansEncoderSymbol
		for i, f := range []uint32{freq, resANSTotal - freq} {
			shift := uint(31 + bits.Len32(f-1))
			var start uint32
			if i == 1 {
				start = freq
			}
			table[i] = ansEncoderSymbol{start: start, complement: uint16(resANSTotal - f), limit: f << 19, mul: uint32(((uint64(1) << shift) + uint64(f) - 1) / uint64(f)), shift: uint8(shift)}
		}
		var nativeStates [4]uint32
		p, used := encodeANSLanesNative(plane[:n], nativeWords[:2*n], &table, &nativeStates)
		if !used {
			t.Skip("BMI2 ANS encoder unavailable")
		}
		q, portableStates := encodeANSLanesPortable(plane[:n], portableWords[:2*n], &table)
		if p != q || nativeStates != portableStates || !bytes.Equal(nativeWords[p:2*n], portableWords[q:2*n]) {
			t.Fatalf("native ANS stream mismatch for frequency %d", freq)
		}
	}
}

func TestResidualANSRectStreamingAndWorkspace(t *testing.T) {
	r := image.Rect(9, 7, 74, 58)
	wantResidual := residualFixture(r.Dx() * r.Dy())
	packet, err := EncodeResidualANS(wantResidual)
	if err != nil || len(packet) == 0 {
		t.Fatal(err)
	}
	buf := make([]byte, 0, len(wantResidual))
	reused, err := EncodeResidualANSInto(buf, wantResidual)
	if err != nil || !bytes.Equal(reused, packet) || &reused[0] != &buf[:cap(buf)][0] {
		t.Fatal("ANS packet reuse changed bytes or ownership")
	}
	old, _ := frame.New(89, 71, 0)
	for i := range old.Pix {
		old.Pix[i] = 73
	}
	want := old.Clone()
	var prev []byte
	stride := r.Dx() * 3
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := want.Row(y, r.Min.X, r.Dx())
		off := (y - r.Min.Y) * stride
		DecodeGradientRow(row, prev, wantResidual[off:off+stride])
		prev = row
	}
	got := old.Clone()
	if err = DecodeResidualANSRect(got, r, packet); err != nil || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatal("streamed residual image mismatch", err)
	}
	bad := bytes.Clone(packet)
	last := 12 + int(binary.LittleEndian.Uint32(bad)) + int(binary.LittleEndian.Uint32(bad[4:]))
	bad[last], bad[last+1] = 0, 0
	got = old.Clone()
	if err = DecodeResidualANSRect(got, r, bad); err == nil || !bytes.Equal(got.Pix, old.Pix) {
		t.Fatal("late malformed plane changed candidate", err)
	}
}

func TestResidualNativeChannelRestoration(t *testing.T) {
	// Every signed R/G pair, with a different B residual; extra tail.
	const n = 65536 + 7
	g, r, b := make([]byte, n), make([]byte, n), make([]byte, n)
	want := make([]byte, n*3)
	for i := 0; i < n; i++ {
		g[i], r[i], b[i] = byte(i), byte(i>>8), byte(i*7+i>>8)
		red := r[i] + g[i]
		want[i*3], want[i*3+1], want[i*3+2] = red, g[i], b[i]+residualAverage(red, g[i])
	}
	got := make([]byte, len(want))
	restoreResidualRow(got, g, r, b)
	if !bytes.Equal(got, want) {
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("restore mismatch byte %d: got %d want %d", i, got[i], want[i])
			}
		}
	}
}
