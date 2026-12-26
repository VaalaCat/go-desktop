package rfb

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"fmt"
	"hash/adler32"
	"image"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestZRLEAllFormatsAndStream(t *testing.T) {
	ps := []PixelFormat{DefaultPixelFormat(), {BitsPerPixel: 32, Depth: 24, TrueColor: true, BigEndian: true, RedMax: 255, GreenMax: 255, BlueMax: 255, RedShift: 24, GreenShift: 16, BlueShift: 8}, {BitsPerPixel: 32, Depth: 24, TrueColor: true, RedMax: 255, GreenMax: 255, BlueMax: 255, RedShift: 24, GreenShift: 16, BlueShift: 8}, {BitsPerPixel: 16, Depth: 16, TrueColor: true, RedMax: 31, GreenMax: 63, BlueMax: 31, RedShift: 11, GreenShift: 5, BlueShift: 0}, {BitsPerPixel: 8, Depth: 8, TrueColor: true, RedMax: 7, GreenMax: 7, BlueMax: 3, RedShift: 5, GreenShift: 2, BlueShift: 0}}
	for _, p := range ps {
		src, _ := frame.New(139, 101, 0)
		rnd := rand.New(rand.NewSource(19))
		for i := 0; i < len(src.Pix); i += 4 {
			x, y := (i/4)%src.Width, (i/4)/src.Width
			if x < 64 && y < 64 {
				src.Pix[i], src.Pix[i+1], src.Pix[i+2] = 3, 20, 191
			} else if y < 64 {
				v := byte((x+y)%4) * 64
				src.Pix[i], src.Pix[i+1], src.Pix[i+2] = v, v, v
			} else {
				src.Pix[i], src.Pix[i+1], src.Pix[i+2] = byte(rnd.Intn(256)), byte(rnd.Intn(256)), byte(rnd.Intn(256))
			}
			src.Pix[i+3] = 255
		}
		out, _ := frame.New(src.Width, src.Height, 0)
		var en zrleEncoder
		var de zrleDecoder
		for i := 0; i < 4; i++ {
			r := src.Bounds()
			if i == 1 {
				r = image.Rect(5, 3, 137, 99)
			}
			var buf bytes.Buffer
			w := bufio.NewWriter(&buf)
			if e := en.encode(w, src, r, p); e != nil {
				t.Fatal(e)
			}
			w.Flush()
			if e := de.decode(&buf, out, r, p); e != nil {
				t.Fatalf("format=%+v rect=%v: %v", p, r, e)
			}
			for y := r.Min.Y; y < r.Max.Y; y++ {
				row := src.Row(y, r.Min.X, r.Dx())
				wire := make([]byte, r.Dx()*p.bytes())
				want := make([]byte, r.Dx()*4)
				p.encode(wire, row)
				p.decode(want, wire)
				if !bytes.Equal(want, out.Row(y, r.Min.X, r.Dx())) {
					t.Fatalf("pixel error row %d format %+v", y, p)
				}
			}
		}
	}
}

// Independent fixture: palette RLE and plain RLE emitted by another zlib
// writer, including runs crossing scanlines and a run of >255 pixels.
func TestZRLEGoldenRLEAndBadData(t *testing.T) {
	var zbuf bytes.Buffer
	z := zlib.NewWriter(&zbuf)
	var d zrleDecoder
	p := DefaultPixelFormat()
	r := image.Rect(0, 0, 20, 20)
	b, _ := frame.New(20, 20, 0)
	send := func(data []byte) error {
		zbuf.Reset()
		z.Write(data)
		z.Flush()
		var wire bytes.Buffer
		binary.Write(&wire, binary.BigEndian, uint32(zbuf.Len()))
		wire.Write(zbuf.Bytes())
		return d.decode(&wire, b, r, p)
	}
	if e := send([]byte{128, 1, 2, 3, 255, 144}); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < len(b.Pix); i += 4 {
		if !bytes.Equal(b.Pix[i:i+4], []byte{1, 2, 3, 255}) {
			t.Fatal("plain RLE")
		}
	}
	if e := send([]byte{130, 1, 2, 3, 7, 8, 9, 0, 129, 255, 143}); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(b.Pix[:8], []byte{1, 2, 3, 255, 7, 8, 9, 255}) {
		t.Fatal(b.Pix[:8])
	}
	for _, s := range [][]byte{{129}, {128, 3, 2, 1, 255, 255}, {130, 1, 2, 3, 7, 8, 9, 2}, {1, 1, 2, 3, 4}} {
		var enc bytes.Buffer
		w := zlib.NewWriter(&enc)
		w.Write(s)
		w.Flush()
		var wire bytes.Buffer
		binary.Write(&wire, binary.BigEndian, uint32(enc.Len()))
		wire.Write(enc.Bytes())
		var bad zrleDecoder
		if e := bad.decode(&wire, b, r, p); e == nil {
			t.Fatalf("bad tile accepted %v", s)
		}
	}
}
func FuzzZRLETile(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4})
	f.Add([]byte{128, 1, 2, 3, 255, 144})
	f.Fuzz(func(t *testing.T, p []byte) {
		b, _ := frame.New(20, 20, 0)
		_ = decodeZRLETile(bytes.NewReader(p), b, b.Bounds(), DefaultPixelFormat())
	})
}

func scroll(b *frame.Buffer, dy int) *frame.Buffer {
	next := b.Clone()
	for y := 0; y < b.Height; y++ {
		sy := y + dy
		if sy >= 0 && sy < b.Height {
			copy(next.Row(y, 0, b.Width), b.Row(sy, 0, b.Width))
		} else {
			for i := 0; i < len(next.Row(y, 0, b.Width)); i += 4 {
				p := next.Row(y, 0, b.Width)
				p[i], p[i+1], p[i+2], p[i+3] = 22, 44, 66, 255
			}
		}
	}
	return next
}
func TestCopyRectScrollAndFallback(t *testing.T) {
	const w, h = 640, 480
	old, _ := frame.New(w, h, 0)
	rng := rand.New(rand.NewSource(42))
	rng.Read(old.Pix)
	for i := 3; i < len(old.Pix); i += 4 {
		old.Pix[i] = 255
	}
	for _, dy := range []int{32, -32, 1, -255} {
		for _, copyEnabled := range []bool{true, false} {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			d, _ := memory.New(old)
			a, z := net.Pipe()
			go NewServer(d, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
			stream := &readCounter{ReadWriteCloser: z}
			c, e := Connect(ctx, stream, ClientConfig{AllowNone: true, DisableZRLE: true, DisableTight: true, DisableCopyRect: !copyEnabled})
			if e != nil {
				t.Fatal(e)
			}
			assertPixels(t, old, request(t, c, old.Bounds(), false).Buffer)
			next := scroll(old, dy)
			d.Publish(next)
			before := stream.bytes.Load()
			assertPixels(t, next, request(t, c, next.Bounds(), true).Buffer)
			delta := stream.bytes.Load() - before
			if copyEnabled && dy != -255 && delta > int64(w*absTest(dy)*4+w*64*4+512) {
				t.Fatalf("copy not effective dy=%d bytes=%d", dy, delta)
			}
			t.Logf("scroll dy=%d copy=%v bytes=%d", dy, copyEnabled, delta)
			c.Close()
			d.Close()
			cancel()
		}
	}
}
func absTest(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
func TestZRLEWireBandwidth(t *testing.T) {
	b, _ := frame.New(1920, 1080, 0)
	for y := 0; y < b.Height; y++ {
		row := b.Row(y, 0, b.Width)
		for x := 0; x < b.Width; x++ {
			i := x * 4
			v := byte(25)
			if (y/32)%4 == 1 && x > 100 && x < 1300 {
				v = 235
			}
			row[i], row[i+1], row[i+2], row[i+3] = v, v, v, 255
		}
	}
	for _, zrle := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		d, _ := memory.New(b)
		a, z := net.Pipe()
		go NewServer(d, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
		stream := &readCounter{ReadWriteCloser: z}
		c, e := Connect(ctx, stream, ClientConfig{AllowNone: true, DisableZRLE: !zrle, DisableTight: true})
		if e != nil {
			t.Fatal(e)
		}
		n := stream.bytes.Load()
		assertPixels(t, b, request(t, c, b.Bounds(), false).Buffer)
		full := stream.bytes.Load() - n
		t.Logf("1080p textlike zrle=%v full=%d bytes", zrle, full)
		if zrle && full > 100000 {
			t.Fatal("unexpectedly large text-like update")
		}
		c.Close()
		d.Close()
		cancel()
	}
}
func BenchmarkZRLE1080p(b *testing.B) {
	for _, kind := range []string{"textlike", "noise"} {
		src, _ := frame.New(1920, 1080, 0)
		if kind == "noise" {
			rand.New(rand.NewSource(1)).Read(src.Pix)
		} else {
			for y := 0; y < src.Height; y++ {
				row := src.Row(y, 0, src.Width)
				for x := 0; x < src.Width; x++ {
					v := byte(25)
					if y/32%4 == 1 && x > 100 && x < 1300 {
						v = 235
					}
					row[x*4], row[x*4+1], row[x*4+2] = v, v, v
				}
			}
		}
		for i := 3; i < len(src.Pix); i += 4 {
			src.Pix[i] = 255
		}
		b.Run(kind+"/encode", func(b *testing.B) {
			var enc zrleEncoder
			w := bufio.NewWriterSize(bytes.NewBuffer(nil), 64*1024)
			var out bytes.Buffer
			w.Reset(&out)
			b.ReportAllocs()
			b.SetBytes(int64(len(src.Pix)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				out.Reset()
				if e := enc.encode(w, src, src.Bounds(), DefaultPixelFormat()); e != nil {
					b.Fatal(e)
				}
				w.Flush()
			}
		})
	}
}

// Concatenate alternating short and fast segments into a single RFC1950
// zlib stream, append a final empty block and Adler-32 only for this independent
// standard-library validation. RFB itself does not finish the zlib stream.
func TestZRLEAdaptiveCompressionMaintainsOneStream(t *testing.T) {
	var en zrleEncoder
	var de zrleDecoder
	var stream, filtered bytes.Buffer
	p := DefaultPixelFormat()
	p.RedShift, p.BlueShift = 0, 16 // match noVNC negotiated RGB cpixels
	box := image.Rect(0, 0, 256, 128)
	src, _ := frame.New(256, 128, 0)
	dst, _ := frame.New(256, 128, 0)
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 10; i++ {
		switch i % 5 {
		case 0:
			for j := 0; j < len(src.Pix); j += 4 {
				src.Pix[j], src.Pix[j+1], src.Pix[j+2], src.Pix[j+3] = byte(i), 53, 77, 255
			}
		case 1:
			rng.Read(src.Pix)
			for j := 3; j < len(src.Pix); j += 4 {
				src.Pix[j] = 255
			}
		case 2:
			for y := 0; y < src.Height; y++ {
				for x := 0; x < src.Width; x++ {
					j := (y*src.Width + x) * 4
					src.Pix[j], src.Pix[j+1], src.Pix[j+2], src.Pix[j+3] = byte((x+i*7)^y), byte(y*2+i*3), byte(x/2+y/3+i*11), 255
				}
			}
		case 3, 4:
			for y := 0; y < src.Height; y++ {
				for x := 0; x < src.Width; x++ {
					j := (y*src.Width + x) * 4
					k := (y%64*64 + x%64) / 16
					if i%5 == 3 {
						k %= 32
					}
					src.Pix[j], src.Pix[j+1], src.Pix[j+2], src.Pix[j+3] = byte(k), byte(k*7), byte(k*11), 255
				}
			}
		}
		// Expected filtered stream is produced independently of deflate state.
		var tileEncoder zrleEncoder
		for y := 0; y < 128; y += 64 {
			for x := 0; x < 256; x += 64 {
				filtered.Write(tileEncoder.encodeTile(src, image.Rect(x, y, x+64, y+64), p))
			}
		}
		var buf bytes.Buffer
		w := bufio.NewWriter(&buf)
		if e := en.encode(w, src, box, p); e != nil {
			t.Fatal(e)
		}
		w.Flush()
		if dir := os.Getenv("GO_DESKTOP_ZRLE_EXPORT_DIR"); dir != "" {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.wire", i)), buf.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			want := append([]byte(nil), src.Pix...)
			for j := 0; j < len(want); j += 4 {
				want[j], want[j+2] = want[j+2], want[j]
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.rgba", i)), want, 0600); err != nil {
				t.Fatal(err)
			}
		}
		payload := buf.Bytes()[4:]
		stream.Write(payload)
		if i%5 == 0 && len(payload) > 20 {
			t.Fatalf("small solid rect compressed to %d bytes", len(payload))
		}
		if i%5 == 2 && en.huffman == nil {
			t.Fatal("Huffman mode not selected for locally skewed raw texture")
		}
		if i%5 == 3 {
			enc := tileEncoder.encodeTile(src, image.Rect(0, 0, 64, 64), p)
			if enc[0] < 130 {
				t.Fatalf("expected palette RLE for 32 colors, got %d", enc[0])
			}
		}
		if i%5 == 4 {
			enc := tileEncoder.encodeTile(src, image.Rect(0, 0, 64, 64), p)
			if enc[0] != 128 {
				t.Fatalf("expected plain RLE for >127 colors, got %d", enc[0])
			}
		}
		if e := de.decode(&buf, dst, box, p); e != nil {
			t.Fatal(e)
		}
		if !bytes.Equal(dst.Pix, src.Pix) {
			t.Fatalf("pixels mismatch at mode switch %d", i)
		}
	}
	stream.Write([]byte{1, 0, 0, 255, 255})
	binary.Write(&stream, binary.BigEndian, adler32.Checksum(filtered.Bytes()))
	z, e := zlib.NewReader(&stream)
	if e != nil {
		t.Fatal(e)
	}
	pixels, e := io.ReadAll(z)
	if e != nil {
		t.Fatal(e)
	}
	z.Close()
	if !bytes.Equal(pixels, filtered.Bytes()) {
		t.Fatal("independent zlib decompression mismatch")
	}
}
