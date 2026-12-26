package integration_test

import (
	"bytes"
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
	"image"
	"math/rand"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// Full textured frame makes a lossy progressive path fail this exact check.
// Exercise actual negotiated GFX, not silently accepting a legacy fallback.
func gfxFixture(t *testing.T, phase int) *frame.Buffer {
	t.Helper()
	b, e := frame.New(640, 360, 0)
	if e != nil {
		t.Fatal(e)
	}
	for y := 0; y < b.Height; y++ {
		row := b.Row(y, 0, b.Width)
		for x := 0; x < b.Width; x++ {
			i := x * 4
			row[i], row[i+1], row[i+2], row[i+3] = byte(x*3+y+phase*7), byte(y*5+x+phase*11), byte(x^y^phase*13), 255
		}
	}
	return b
}
func TestRealRDPGFXLossless(t *testing.T) {
	testRealRDPGFXLossless(t, gfxFixture(t, 1), gfxFixture(t, 2))
}

func TestRealRDPGFXSolidAndDirty(t *testing.T) {
	first := pattern([3]byte{23, 45, 67})
	texture := gfxFixture(t, 3)
	for y := 91; y < 143; y++ {
		copy(first.Row(y, 301, 93), texture.Row(y, 301, 93))
	}
	next := first.Clone()
	copy(next.Row(109, 329, 1), []byte{100, 22, 33, 255})
	copy(next.Row(257, 88, 1), []byte{111, 222, 33, 255})
	testRealRDPGFXLossless(t, first, next)
}

type motionHintDesktop struct {
	*memory.Desktop
	damage image.Rectangle
}

func (m motionHintDesktop) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, e := m.Desktop.Snapshot(ctx)
	if e == nil && f.Sequence == 2 {
		f.DamageBase = 1
		f.Damage = []image.Rectangle{m.damage}
	}
	return f, ch, e
}

type countedRDPConn struct {
	net.Conn
	received atomic.Int64
}

func (c *countedRDPConn) Read(b []byte) (int, error) {
	n, e := c.Conn.Read(b)
	c.received.Add(int64(n))
	return n, e
}

func TestRealRDPGFXSharedWindowMove(t *testing.T) {
	rng := rand.New(rand.NewSource(1749))
	bg, _ := frame.New(1024, 768, 0)
	panel, _ := frame.New(480, 320, 0)
	for _, b := range []*frame.Buffer{bg, panel} {
		rng.Read(b.Pix)
		for i := 3; i < len(b.Pix); i += 4 {
			b.Pix[i] = 255
		}
	}
	render := func(p image.Point) *frame.Buffer {
		b := bg.Clone()
		for y := 0; y < panel.Height; y++ {
			copy(b.Row(p.Y+y, p.X, panel.Width), panel.Row(y, 0, panel.Width))
		}
		return b
	}
	pos, off := image.Pt(100, 120), image.Pt(11, 3)
	r := image.Rectangle{Min: pos, Max: pos.Add(panel.Bounds().Size())}
	testRealRDPGFXLossless(t, render(pos), render(pos.Add(off)), r.Union(r.Add(off)))
}

func testRealRDPGFXLossless(t *testing.T, first, second *frame.Buffer, hint ...image.Rectangle) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	d, e := memory.New(first)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	var source desktop.Desktop = d
	if len(hint) > 0 {
		source = motionHintDesktop{d, hint[0]}
	}
	tlsCfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, LosslessGFX: true, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return errors.New("fixture authorization rejected")
		}
		return nil
	}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return source, nil }})
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(ctx, fragmentConn{c})
		}
		done <- e
	}()
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	counted := &countedRDPConn{Conn: conn}
	c, e := client.Connect(ctx, fragmentConn{counted}, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: first.Width, Height: first.Height, EnableGFX: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	wait := func(want *frame.Buffer) *frame.Buffer {
		t.Helper()
		for ctx.Err() == nil {
			f, e := c.ReadFrame(150 * time.Millisecond)
			if errors.Is(e, client.ErrNoUpdate) {
				continue
			}
			if e != nil {
				t.Fatal(e)
			}
			if f.Buffer.Bounds() == first.Bounds() && bytes.Equal(want.Pix, f.Buffer.Pix) {
				if !c.GFXActive() {
					t.Fatal("exact frame was legacy; actual GFX was required")
				}
				return f.Buffer
			}
		}
		t.Fatal("no exact GFX frame before timeout")
		return nil
	}
	retained := wait(first)
	before := counted.received.Load()
	if e = d.Publish(second); e != nil {
		t.Fatal(e)
	}
	_ = wait(second)
	if len(hint) > 0 {
		wire := counted.received.Load() - before
		t.Logf("actual negotiated GFX window move TLS bytes: %d", wire)
		if wire > 150000 {
			t.Fatalf("window motion did not reduce RDP GFX wire: %d", wire)
		}
	}
	if !bytes.Equal(retained.Pix, first.Pix) {
		t.Fatal("old GFX frame mutated after next pump")
	}
	t.Log("PASS real negotiated RDP GFX lossless planar, full exact texture, next update and immutable prior frame over fragmented TLS")
	c.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RDP GFX server did not close")
	}
}
