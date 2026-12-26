package rfb

import (
	"context"
	"image"
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestSharedWindowMoveCopyRectWire(t *testing.T) {
	rng := rand.New(rand.NewSource(1749))
	bg, _ := frame.New(1024, 768, 0)
	panel, _ := frame.New(480, 320, 0)
	for _, b := range []*frame.Buffer{bg, panel} {
		rng.Read(b.Pix)
		for i := 3; i < len(b.Pix); i += 4 {
			b.Pix[i] = 255
		}
	}
	render := func(pos image.Point) *frame.Buffer {
		b := bg.Clone()
		for y := 0; y < panel.Height; y++ {
			copy(b.Row(pos.Y+y, pos.X, panel.Width), panel.Row(y, 0, panel.Width))
		}
		return b
	}
	start := image.Pt(100, 120)
	off := image.Pt(11, 3)
	first, next := render(start), render(start.Add(off))
	r := image.Rectangle{Min: start, Max: start.Add(panel.Bounds().Size())}
	damage := r.Union(r.Add(off))
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	s := &hintSource{f: frame.Frame{Buffer: first, Sequence: 1}, ch: make(chan struct{})}
	a, z := net.Pipe()
	go NewServer(s, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
	stream := &readCounter{ReadWriteCloser: z}
	c, e := Connect(ctx, stream, ClientConfig{AllowNone: true, DisableTight: true, DisableZRLE: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	assertPixels(t, first, request(t, c, first.Bounds(), false).Buffer)
	s.mu.Lock()
	s.f = frame.Frame{Buffer: next, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{damage}}
	close(s.ch)
	s.ch = make(chan struct{})
	s.mu.Unlock()
	before := stream.bytes.Load()
	assertPixels(t, next, request(t, c, next.Bounds(), true).Buffer)
	delta := stream.bytes.Load() - before
	t.Logf("diagonal exact wire=%d bytes compared with %d raw moved-window bytes", delta, panel.Width*panel.Height*4)
	if delta >= int64(panel.Width*panel.Height*4/4) {
		t.Fatal("verified CopyRect did not substantially reduce wire bytes")
	}
}
