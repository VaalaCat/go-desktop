package integration_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

func TestRealRDPNarrowBitmapPreservesNeighbors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	initial := pattern([3]byte{32, 70, 107})
	d, e := memory.New(initial)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	tlsCfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(context.Context, *yard.ConnInfo) error { return nil }, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }})
	if e != nil {
		t.Fatal(e)
	}
	a, b, link := testlink.Pair(ctx, testlink.Profile{}, testlink.Profile{})
	defer link.Close()
	done := make(chan error, 1)
	go func() { done <- s.ServeConn(ctx, a) }()
	defer func() { b.Close(); cancel(); link.Close(); <-done }()
	c, e := client.Connect(ctx, b, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 640, Height: 360, DisableGFX: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	waitExact := func(want *frame.Buffer) {
		t.Helper()
		for ctx.Err() == nil {
			f, e := c.ReadFrame(100 * time.Millisecond)
			if errors.Is(e, client.ErrNoUpdate) {
				continue
			}
			if e != nil {
				t.Fatal(e)
			}
			if bytes.Equal(f.Buffer.Pix, want.Pix) {
				return
			}
		}
		t.Fatal("RDP bitmap did not converge to exact pixels")
	}
	waitExact(initial)
	// One non-aligned changed pixel followed by unchanged adjacent pixels:
	// the compressed bitmap encoder pads the bitmap to four columns.
	// The receiver must not paint those three extra columns.
	change := initial.Clone()
	change.Row(140, 121, 1)[0] ^= 0xff
	if e = d.PublishOwned(change); e != nil {
		t.Fatal(e)
	}
	waitExact(change)
}
