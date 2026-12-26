package rfb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

func picture(w, h int) *frame.Buffer {
	b, _ := frame.New(w, h, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*b.Stride + x*4
			b.Pix[i] = byte(x * 7)
			b.Pix[i+1] = byte(y * 5)
			b.Pix[i+2] = byte(x + y)
			b.Pix[i+3] = 255
		}
	}
	return b
}

// Deliberately not a net.Conn: fragmented reads/writes exercise generic streams.
type fragmented struct {
	io.ReadWriteCloser
	chunk int
}

func (f fragmented) Read(p []byte) (int, error) {
	return f.ReadWriteCloser.Read(p[:min(len(p), f.chunk)])
}
func (f fragmented) Write(p []byte) (int, error) {
	return f.ReadWriteCloser.Write(p[:min(len(p), f.chunk)])
}

type connected struct {
	c      *Client
	d      *memory.Desktop
	done   chan error
	ctx    context.Context
	cancel context.CancelFunc
}

func connectTest(t *testing.T, b *frame.Buffer, cfg ClientConfig, sc ServerConfig, fragment bool) *connected {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	d, e := memory.New(b)
	if e != nil {
		t.Fatal(e)
	}
	s := NewServer(d, sc)
	a, z := net.Pipe()
	var aa, zz io.ReadWriteCloser = a, z
	if fragment {
		aa = fragmented{a, 7}
		zz = fragmented{z, 5}
	}
	done := make(chan error, 1)
	go func() { done <- s.ServeConn(ctx, aa) }()
	c, e := Connect(ctx, zz, cfg)
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	t.Cleanup(func() {
		_ = c.Close()
		cancel()
		_ = d.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("server goroutine leaked")
		}
	})
	return &connected{c: c, d: d, done: done, ctx: ctx, cancel: cancel}
}
func request(t *testing.T, c *Client, r image.Rectangle, inc bool) frame.Update {
	t.Helper()
	if e := c.Request(r, inc); e != nil {
		t.Fatal(e)
	}
	u, e := c.ReadUpdate()
	if e != nil {
		t.Fatal(e)
	}
	return u
}
func assertPixels(t *testing.T, want, got *frame.Buffer) {
	t.Helper()
	if got == nil || want.Width != got.Width || want.Height != got.Height || !bytes.Equal(want.Pix, got.Pix) {
		t.Fatal("decoded pixels differ")
	}
}
func receiveEvent(t *testing.T, d *memory.Desktop) desktop.Event {
	t.Helper()
	select {
	case e := <-d.Events():
		return e
	case <-time.After(time.Second):
		t.Fatal("input did not arrive")
		return desktop.Event{}
	}
}

func TestRoundTripFragmentedDeltaInputResize(t *testing.T) {
	b := picture(64, 48)
	s := connectTest(t, b, ClientConfig{AllowNone: true}, ServerConfig{AllowNone: true, TileSize: 16}, true)
	u := request(t, s.c, b.Bounds(), false)
	assertPixels(t, b, u.Buffer)
	if len(u.Damage) != 1 || u.Damage[0] != b.Bounds() {
		t.Fatalf("unexpected initial damage: %v", u.Damage)
	}
	// Leave an incremental request pending on an idle source. Input must
	// still be processed while no image data is sent.
	if e := s.c.Request(b.Bounds(), true); e != nil {
		t.Fatal(e)
	}
	type result struct {
		u frame.Update
		e error
	}
	updates := make(chan result, 1)
	go func() { u, e := s.c.ReadUpdate(); updates <- result{u, e} }()
	key := desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}
	if e := s.c.SendInput(key); e != nil {
		t.Fatal(e)
	}
	if got := receiveEvent(t, s.d); got != key {
		t.Fatalf("key mismatch: %+v", got)
	}
	mouse := desktop.Event{Kind: desktop.Pointer, Position: image.Pt(5, 6), Buttons: 1}
	if e := s.c.SendInput(mouse); e != nil {
		t.Fatal(e)
	}
	if got := receiveEvent(t, s.d); got != mouse {
		t.Fatalf("pointer mismatch: %+v", got)
	}
	select {
	case <-updates:
		t.Fatal("idle framebuffer emitted update")
	case <-time.After(30 * time.Millisecond):
	}
	next := b.Clone()
	next.Row(5, 5, 1)[0] ^= 255
	if e := s.d.Publish(next); e != nil {
		t.Fatal(e)
	}
	got := <-updates
	if got.e != nil {
		t.Fatal(got.e)
	}
	assertPixels(t, next, got.u.Buffer)
	if len(got.u.Damage) != 1 || got.u.Damage[0] != image.Rect(5, 5, 6, 6) {
		t.Fatalf("dirty tile: %+v", got.u.Damage)
	}
	changed := picture(80, 32)
	if e := s.d.Publish(changed); e != nil {
		t.Fatal(e)
	}
	u = request(t, s.c, b.Bounds(), true)
	if !u.Resized || u.Buffer.Bounds() != changed.Bounds() {
		t.Fatal("resize notification missing")
	}
	u = request(t, s.c, changed.Bounds(), false)
	assertPixels(t, changed, u.Buffer)
	_ = s.c.Close()
	if got := receiveEvent(t, s.d); got.Kind != desktop.Key || got.Keysym != 'a' || got.Down {
		t.Fatalf("key release mismatch: %+v", got)
	}
	if got := receiveEvent(t, s.d); got.Kind != desktop.Pointer || got.Buttons != 0 {
		t.Fatalf("pointer release mismatch: %+v", got)
	}
}
func TestPartialBaseline(t *testing.T) {
	b := picture(32, 32)
	s := connectTest(t, b, ClientConfig{AllowNone: true}, ServerConfig{AllowNone: true, TileSize: 16}, false)
	a := image.Rect(0, 0, 4, 4)
	u := request(t, s.c, a, false)
	if len(u.Damage) != 1 || u.Damage[0] != a {
		t.Fatal(u.Damage)
	}
	other := image.Rect(4, 4, 8, 8)
	u = request(t, s.c, other, true)
	if len(u.Damage) != 1 || u.Damage[0] != other {
		t.Fatal(u.Damage)
	}
	for y := 4; y < 8; y++ {
		if !bytes.Equal(b.Row(y, 4, 4), u.Buffer.Row(y, 4, 4)) {
			t.Fatal("partial pixels mismatch")
		}
	}
}
func TestPixelFormats(t *testing.T) {
	formats := []PixelFormat{
		{BitsPerPixel: 16, Depth: 16, TrueColor: true, RedMax: 31, GreenMax: 63, BlueMax: 31, RedShift: 11, GreenShift: 5},
		{BitsPerPixel: 16, Depth: 16, TrueColor: true, BigEndian: true, RedMax: 31, GreenMax: 63, BlueMax: 31, RedShift: 11, GreenShift: 5},
		{BitsPerPixel: 8, Depth: 8, TrueColor: true, RedMax: 7, GreenMax: 7, BlueMax: 3, RedShift: 5, GreenShift: 2},
	}
	for _, f := range formats {
		t.Run(fmt.Sprint(f.BitsPerPixel, f.BigEndian), func(t *testing.T) {
			b := picture(11, 7)
			s := connectTest(t, b, ClientConfig{AllowNone: true, PixelFormat: &f}, ServerConfig{AllowNone: true}, false)
			u := request(t, s.c, b.Bounds(), false)
			for i := 0; i < len(b.Pix); i += 4 {
				expected := []byte{scaleFrom(scaleTo(b.Pix[i], f.BlueMax), f.BlueMax), scaleFrom(scaleTo(b.Pix[i+1], f.GreenMax), f.GreenMax), scaleFrom(scaleTo(b.Pix[i+2], f.RedMax), f.RedMax), 255}
				if !bytes.Equal(expected, u.Buffer.Pix[i:i+4]) {
					t.Fatalf("pixel mismatch %v != %v", expected, u.Buffer.Pix[i:i+4])
				}
			}
		})
	}
}
func TestNoAuthDisabled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	b := picture(2, 2)
	d, _ := memory.New(b)
	a, z := net.Pipe()
	err := NewServer(d, ServerConfig{}).ServeConn(ctx, a)
	_ = z.Close()
	if !errors.Is(err, ErrSecurity) {
		t.Fatal(err)
	}
	a, z = net.Pipe()
	defer a.Close()
	_, err = Connect(ctx, z, ClientConfig{})
	if !errors.Is(err, ErrSecurity) {
		t.Fatal(err)
	}
}
func TestSlowViewerDoesNotBlockFastViewer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	b := picture(32, 32)
	d, _ := memory.New(b)
	s := NewServer(d, ServerConfig{AllowNone: true})
	newClient := func() *Client {
		a, z := net.Pipe()
		go s.ServeConn(ctx, a)
		c, e := Connect(ctx, z, ClientConfig{AllowNone: true})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	slow := newClient()
	if e := slow.Request(b.Bounds(), false); e != nil {
		t.Fatal(e)
	}
	fast := newClient()
	assertPixels(t, b, request(t, fast, b.Bounds(), false).Buffer)
	next := b.Clone()
	next.Pix[0] ^= 255
	_ = d.Publish(next)
	assertPixels(t, next, request(t, fast, b.Bounds(), true).Buffer)
	_ = slow.Close()
}

// Independent golden-wire server fixture (no project's server/encoder).
func TestClientGoldenCopyRectAndLimits(t *testing.T) {
	a, z := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		defer a.Close()
		write := func(p []byte) error { _, e := a.Write(p); return e }
		read := func(n int) error { _, e := io.ReadFull(a, make([]byte, n)); return e }
		steps := []func() error{
			func() error { return write([]byte("RFB 003.008\n")) },
			func() error { return read(12) }, func() error { return write([]byte{1, 1}) }, func() error { return read(1) },
			func() error { return write([]byte{0, 0, 0, 0}) }, func() error { return read(1) },
			func() error {
				return write([]byte{0, 3, 0, 1, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0, 0, 0, 0, 1, 'X'})
			},
			func() error { return read(20 + 24) },
			func() error { return read(10) },
			func() error {
				return write([]byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 3, 0, 1, 0, 0, 0, 0, 1, 2, 3, 0, 4, 5, 6, 0, 7, 8, 9, 0})
			},
			func() error { return read(10) },
			func() error { return write([]byte{0, 0, 0, 1, 0, 1, 0, 0, 0, 2, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0}) },
			func() error { return read(10) },
			// Out-of-bounds rectangle; client must reject before reading pixels.
			func() error { return write([]byte{0, 0, 0, 1, 0, 2, 0, 0, 0, 2, 0, 1, 0, 0, 0, 0}) },
		}
		for _, step := range steps {
			if e := step(); e != nil {
				errc <- e
				return
			}
		}
		errc <- nil
	}()
	c, e := Connect(ctx, z, ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	r := image.Rect(0, 0, 3, 1)
	u := request(t, c, r, false)
	if !bytes.Equal(u.Buffer.Pix, []byte{1, 2, 3, 255, 4, 5, 6, 255, 7, 8, 9, 255}) {
		t.Fatal(u.Buffer.Pix)
	}
	u = request(t, c, r, true)
	if !bytes.Equal(u.Buffer.Pix, []byte{1, 2, 3, 255, 1, 2, 3, 255, 4, 5, 6, 255}) {
		t.Fatal(u.Buffer.Pix)
	}
	if e = c.Request(r, true); e != nil {
		t.Fatal(e)
	}
	if _, e = c.ReadUpdate(); e == nil {
		t.Fatal("invalid rectangle accepted")
	}
	if e = <-errc; e != nil {
		t.Fatal(e)
	}
}
func TestWireLimits(t *testing.T) {
	l := Limits{MaxEncodings: 2, MaxText: 4}.normalized()
	for _, b := range [][]byte{{2, 0, 0, 3}, {6, 0, 0, 0, 0, 0, 0, 5}, {99}} {
		if _, e := readClientMessage(bytes.NewReader(b), l); e == nil {
			t.Fatalf("accepted %x", b)
		}
	}
}
func FuzzClientMessage(f *testing.F) {
	f.Add([]byte{3, 1, 0, 0, 0, 0, 0, 20, 0, 20})
	f.Add([]byte{6, 0, 0, 0, 255, 255, 255, 255})
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = readClientMessage(bytes.NewReader(b), Limits{MaxEncodings: 64, MaxText: 1024}.normalized())
	})
}
func FuzzPixelFormat(f *testing.F) {
	b := DefaultPixelFormat().marshal()
	f.Add(b[:])
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) != 16 {
			return
		}
		p, e := parseFormat(b)
		if e != nil {
			return
		}
		x := make([]byte, p.bytes()*4)
		out := make([]byte, 16)
		p.encode(x, []byte{1, 2, 3, 255, 4, 5, 6, 255, 7, 8, 9, 255, 0, 1, 2, 255})
		p.decode(out, x)
		if out[3] != 255 {
			t.Fatal("bad alpha")
		}
	})
}
func TestEncodingHeader(t *testing.T) {
	h := rectHeader(image.Rect(1, 2, 4, 6), EncodingDesktopSize)
	if !bytes.Equal(h[:8], []byte{0, 1, 0, 2, 0, 3, 0, 4}) || int32(binary.BigEndian.Uint32(h[8:])) != EncodingDesktopSize {
		t.Fatal(h)
	}
}
func BenchmarkDamage1080p(b *testing.B) {
	src := picture(1920, 1080)
	base, _ := newBaseline(1920, 1080, 0)
	base.update(src, src.Bounds())
	b.Run("idle", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(src.Pix)))
		for i := 0; i < b.N; i++ {
			if d := base.dirty(src, src.Bounds(), 64, 4096); len(d) != 0 {
				b.Fatal(d)
			}
		}
	})
	change := src.Clone()
	change.Pix[0] ^= 255
	b.Run("one-tile", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(src.Pix)))
		for i := 0; i < b.N; i++ {
			if d := base.dirty(change, src.Bounds(), 64, 4096); len(d) != 1 {
				b.Fatal(d)
			}
		}
	})
}
