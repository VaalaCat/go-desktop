package rfb

import (
	"context"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
)

type readCounter struct {
	io.ReadWriteCloser
	bytes atomic.Int64
}

func (c *readCounter) Read(p []byte) (int, error) {
	n, e := c.ReadWriteCloser.Read(p)
	c.bytes.Add(int64(n))
	return n, e
}

// This counts RFB bytes (not TCP or WS framing). It tests a synthetic pixel
// change, not real desktop CPU usage or video compression.
func TestWireBandwidth1080p(t *testing.T) {
	idleWindow := 30 * time.Millisecond
	if raw := os.Getenv("GO_DESKTOP_IDLE_WINDOW"); raw != "" {
		d, e := time.ParseDuration(raw)
		if e != nil || d <= 0 || d > 5*time.Minute {
			t.Fatal("invalid idle window")
		}
		idleWindow = d
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second+idleWindow)
	defer cancel()
	b := picture(1920, 1080)
	d, _ := memory.New(b)
	defer d.Close()
	a, z := net.Pipe()
	go NewServer(d, ServerConfig{AllowNone: true, TileSize: 64}).ServeConn(ctx, a)
	stream := &readCounter{ReadWriteCloser: z}
	c, e := Connect(ctx, stream, ClientConfig{AllowNone: true, DisableZRLE: true, DisableTight: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	before := stream.bytes.Load()
	assertPixels(t, b, request(t, c, b.Bounds(), false).Buffer)
	full := stream.bytes.Load() - before
	if full != int64(1920*1080*4+16) {
		t.Fatalf("unexpected raw wire bytes %d", full)
	}
	before = stream.bytes.Load()
	if e = c.Request(b.Bounds(), true); e != nil {
		t.Fatal(e)
	}
	type readResult struct {
		u   frame.Update
		err error
	}
	read := make(chan readResult, 1)
	next := b.Clone()
	next.Pix[0] ^= 255
	go func() { u, e := c.ReadUpdate(); read <- readResult{u, e} }()
	time.Sleep(idleWindow)
	idle := stream.bytes.Load() - before
	if idle != 0 {
		t.Fatalf("idle sent %d bytes", idle)
	}
	if e = d.Publish(next); e != nil {
		t.Fatal(e)
	}
	r := <-read
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.u.Damage) != 1 || r.u.Damage[0].Dx() != 1 || r.u.Damage[0].Dy() != 1 {
		t.Fatalf("unexpected dirty region %v", r.u.Damage)
	}
	assertPixels(t, next, r.u.Buffer)
	delta := stream.bytes.Load() - before
	if delta != 4+16 {
		t.Fatalf("unexpected delta wire bytes %d", delta)
	}
	t.Logf("RFB wire: 1080p full=%d bytes, %s idle=%d bytes, one changed pixel (exact bounds)=%d bytes", full, idleWindow, idle, delta)
}
