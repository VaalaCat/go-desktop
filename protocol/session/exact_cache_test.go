package session

import (
	"bytes"
	"context"
	"image"
	"math/rand"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
)

func TestExactFrameCacheIdentityAndBounds(t *testing.T) {
	ctx := context.Background()
	cache := NewExactFrameCache(1 << 20)
	e := FrameEncoder{EnableFill: true, EnableGradient: true}
	src := frameCodecFixture(t, 128, 64, 4)
	f := frame.PixelFrame{Buffer: src, Sequence: 1, Generation: 1}
	a, err := cache.encode(ctx, nil, e, f)
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(a)
	a[0] ^= 255 // The caller owns scratch, never the cached packet.
	b, err := cache.encode(ctx, a[:0], e, f)
	if err != nil || !bytes.Equal(b, original) {
		t.Fatal("scratch corrupted cache", err)
	}
	s := cache.Stats()
	if s.Hits != 1 || s.Misses != 1 || s.Entries != 1 || s.Bytes != len(b) {
		t.Fatal(s)
	}
	applyFrameFixture(t, &FrameDecoder{EnableFill: true, EnableGradient: true}, b, src, 1)
	// Different source object, source generation, sequence, feature set and
	// limits cannot share a packet, even when all raw pixel bytes happen equal.
	for _, test := range []struct {
		f frame.PixelFrame
		e FrameEncoder
	}{
		{frame.PixelFrame{Buffer: src.Clone(), Sequence: 1, Generation: 1}, e},
		{frame.PixelFrame{Buffer: src, Sequence: 1, Generation: 2}, e},
		{frame.PixelFrame{Buffer: src, Sequence: 2, Generation: 1}, e},
		{f, FrameEncoder{EnableFill: true}},
		{f, FrameEncoder{EnableFill: true, EnableGradient: true, MaxPayload: 1 << 18}},
	} {
		p, err := cache.encode(ctx, nil, test.e, test.f)
		if err != nil || len(p) == 0 {
			t.Fatal(err)
		}
	}
	s = cache.Stats()
	if s.Misses != 6 || s.Hits != 1 {
		t.Fatal(s)
	}
	statsCalled := false
	withStats := e
	withStats.OnStats = func(FrameEncodeStats) { statsCalled = true }
	if _, err = cache.encode(ctx, nil, withStats, f); err != nil || !statsCalled {
		t.Fatal("bypassed instrumentation", err)
	}
	f.Buffer = rowReader{src}
	if _, err = cache.encode(ctx, nil, e, f); err != nil {
		t.Fatal(err)
	}
	if cache.Stats().Bypasses != 2 {
		t.Fatal(cache.Stats())
	}
	for i := uint64(10); i < 30; i++ {
		f.Buffer = src
		f.Sequence = i
		if _, err = cache.encode(ctx, nil, e, f); err != nil {
			t.Fatal(err)
		}
	}
	if s = cache.Stats(); s.Entries > maxExactCacheEntries || s.Bytes > 1<<20 {
		t.Fatal(s)
	}
	cache.Clear()
	if s = cache.Stats(); s.Entries != 0 || s.Bytes != 0 {
		t.Fatal(s)
	}
	tiny := NewExactFrameCache(64)
	if _, err = tiny.encode(ctx, nil, e, f); err != nil || tiny.Stats().Bypasses != 1 || tiny.Stats().Bytes != 0 {
		t.Fatal(tiny.Stats(), err)
	}
}

func TestExactCacheSharedBandedSource(t *testing.T) {
	ctx := context.Background()
	s := framestore.NewStore(128 * 64)
	defer s.Close()
	b := frameCodecFixture(t, 128, 64, 13)
	if e := s.PublishBGRA(b.Pix, b.Stride, b.Width, b.Height, time.Now()); e != nil {
		t.Fatal(e)
	}
	f, _, e := s.PixelSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	cache := NewExactFrameCache(1 << 20)
	enc := FrameEncoder{EnableFill: true, EnableGradient: true}
	a, e := cache.encode(ctx, nil, enc, f)
	if e != nil {
		t.Fatal(e)
	}
	x, _, e := s.PixelSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	p, e := cache.encode(ctx, nil, enc, x)
	if e != nil || !bytes.Equal(a, p) || cache.Stats().Hits != 1 {
		t.Fatal(cache.Stats(), e)
	}
}

// Cache population finishes before sending the packet. An unrelated viewer
// uses its own picture stream and input, even while the first cannot write.
func TestExactCacheIndependentPeerStreams(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		b := frameCodecFixture(t, 320, 180, 42)
		d, _ := memory.NewOwned(b)
		defer d.Close()
		cache := NewExactFrameCache(2 << 20)
		open := func(gated bool) (*Client, *pictureGateConn, func()) {
			a, z := net.Pipe()
			pa, pz := net.Pipe()
			var g *pictureGateConn
			var pic net.Conn = pa
			if gated {
				g = &pictureGateConn{Conn: pa, entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
				pic = g
			}
			done := make(chan error, 1)
			go func() {
				done <- NewServer(d, ServerConfig{TrustedStream: true, AllowInput: true, ExactCache: cache}).ServeLanes(ctx, Lanes{Control: a, Picture: pic})
			}()
			c, e := ConnectLanes(ctx, Lanes{Control: z, Picture: pz}, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput})
			if e != nil {
				t.Fatal(e)
			}
			return c, g, func() { c.Close(); a.Close(); <-done }
		}
		a, gate, closeA := open(true)
		defer closeA()
		fast, _, closeFast := open(false)
		defer closeFast()
		slow := make(chan error, 1)
		go func() {
			f, e := a.NextFrame(ctx)
			if e == nil && !bytes.Equal(f.Buffer.Pix, b.Pix) {
				e = ErrFramePayload
			}
			slow <- e
		}()
		select {
		case <-gate.entered:
		case <-ctx.Done():
			t.Fatal("slow picture did not gate")
		}
		f, e := fast.NextFrame(ctx)
		if e != nil || !bytes.Equal(f.Buffer.Pix, b.Pix) {
			t.Fatal(e)
		}
		if s := cache.Stats(); s.Hits != 1 || s.Misses != 1 {
			t.Fatal(s)
		}
		ev := desktop.Event{Kind: desktop.Key, Keysym: 65, Down: true}
		if e = fast.Input(ctx, ev); e != nil {
			t.Fatal(e)
		}
		select {
		case x := <-d.Events():
			if x != ev {
				t.Fatal(x)
			}
		case <-ctx.Done():
			t.Fatal("fast control held by slow peer")
		}
		close(gate.release)
		if e = <-slow; e != nil {
			t.Fatal(e)
		}
		next := b.Clone()
		next.Pix[0] ^= 255
		if e = d.PublishOwned(next); e != nil {
			t.Fatal(e)
		}
		for _, c := range []*Client{a, fast} {
			f, e := c.NextFrame(ctx)
			if e != nil || !bytes.Equal(f.Buffer.Pix, next.Pix) {
				t.Fatal("per-peer delta damaged", e)
			}
		}
		if s := cache.Stats(); s.Hits != 1 || s.Misses != 1 {
			t.Fatal("unexpected shared delta", s)
		}
	})
}

func TestExactCacheConcurrentJoin(t *testing.T) {
	b := frameCodecFixture(t, 640, 360, 81)
	f := frame.PixelFrame{Buffer: b, Sequence: 1}
	c := NewExactFrameCache(4 << 20)
	e := FrameEncoder{EnableGradient: true, EnableResidualANS: true}
	var wg sync.WaitGroup
	packets := make([][]byte, 6)
	for i := range packets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := c.encode(context.Background(), nil, e, f)
			if err != nil {
				t.Error(err)
			}
			packets[i] = p
		}()
	}
	wg.Wait()
	for _, p := range packets {
		if !bytes.Equal(packets[0], p) {
			t.Fatal("joined output differs")
		}
	}
	if s := c.Stats(); s.Hits != 5 || s.Misses != 1 {
		t.Fatal(s)
	}
}

func BenchmarkExactKeyframeReuse(b *testing.B) {
	p, _ := frame.New(1280, 720, 0)
	rng := rand.New(rand.NewSource(7))
	rng.Read(p.Pix)
	// Uniform background and high-color region approximate mixed desktop.
	for y := 0; y < p.Height; y++ {
		for x := 0; x < p.Width; x++ {
			i := y*p.Stride + 4*x
			p.Pix[i+3] = 255
			if !image.Pt(x, y).In(image.Rect(420, 120, 1000, 600)) {
				p.Pix[i], p.Pix[i+1], p.Pix[i+2] = 40, 50, 60
			}
		}
	}
	f := frame.PixelFrame{Buffer: p, Sequence: 1}
	enc := FrameEncoder{EnableGradient: true, EnableFill: true, EnablePalette: true, EnableResidualANS: true}
	for _, cached := range []bool{false, true} {
		name := "independent"
		var c *ExactFrameCache
		if cached {
			name = "shared"
			c = NewExactFrameCache(8 << 20)
			if _, e := c.encode(context.Background(), nil, enc, f); e != nil {
				b.Fatal(e)
			}
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			var dst []byte
			for b.Loop() {
				var e error
				dst, e = c.encode(context.Background(), dst[:0], enc, f)
				if e != nil {
					b.Fatal(e)
				}
			}
		})
	}
}
