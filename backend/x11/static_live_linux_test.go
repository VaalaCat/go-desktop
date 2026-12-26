//go:build linux && !android

package x11_test

import (
	"context"
	"image"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func processCPU(t *testing.T) time.Duration {
	t.Helper()
	var r syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &r); err != nil {
		t.Fatal(err)
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}

// This is a native X11 source, not the memory provider; CPU includes the Go
// server, client, XGB and test process, but excludes the X server itself.
func TestOwnedX11StaticPendingUpdate(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("isolated X server required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	x, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x)
	paint := func(col uint32) {
		t.Helper()
		if e := xproto.ChangeWindowAttributesChecked(x, root.Root, xproto.CwBackPixel, []uint32{col}).Check(); e != nil {
			t.Fatal(e)
		}
		if e := xproto.ClearAreaChecked(x, false, root.Root, 0, 0, 0, 0).Check(); e != nil {
			t.Fatal(e)
		}
	}
	paint(0x143858)
	d, e := x11.NewProvider(x11.Options{Display: display, AllowInput: true}).Open(ctx, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	first, _, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	// No consumer. The default safety timer still reads at 1Hz but must
	// publish no new immutable frames for unchanged pixels.
	start := processCPU(t)
	wall := time.Now()
	time.Sleep(1250 * time.Millisecond)
	noConsumerCPU := processCPU(t) - start
	elapsed := time.Since(wall)
	next, _, e := d.Snapshot(ctx)
	if e != nil || next.Sequence != first.Sequence {
		t.Fatalf("static source changed seq %d -> %d: %v", first.Sequence, next.Sequence, e)
	}
	t.Logf("actual X11 static without viewer %.3fs: process CPU %.2fms, no source publication", elapsed.Seconds(), float64(noConsumerCPU)/float64(time.Millisecond))
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	go func() { _ = rfb.NewServer(d, rfb.ServerConfig{AllowNone: true}).ServeConn(ctx, a) }()
	c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	bounds := image.Rect(0, 0, int(root.WidthInPixels), int(root.HeightInPixels))
	if e = c.Request(bounds, false); e != nil {
		t.Fatal(e)
	}
	u, e := c.ReadUpdate()
	if e != nil {
		t.Fatal(e)
	}
	if p := u.Buffer.Row(5, 5, 1); p[0] != 0x58 || p[1] != 0x38 || p[2] != 0x14 {
		t.Fatalf("initial native pixel %v", p)
	}
	if e = c.Request(bounds, true); e != nil {
		t.Fatal(e)
	}
	type result struct {
		u   frame.Update
		err error
	}
	got := make(chan result, 1)
	go func() { u, e := c.ReadUpdate(); got <- result{u, e} }()
	start = processCPU(t)
	wall = time.Now()
	select {
	case r := <-got:
		t.Fatalf("unexpected static RFB response: %v", r.err)
	case <-time.After(1250 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cpu := processCPU(t) - start
	elapsed = time.Since(wall)
	t.Logf("actual X11/RFB pending incremental request %.3fs: process CPU %.2fms, zero frame replies", elapsed.Seconds(), float64(cpu)/float64(time.Millisecond))
	paint(0x316f41)
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if p := r.u.Buffer.Row(5, 5, 1); p[0] != 0x41 || p[1] != 0x6f || p[2] != 0x31 {
			t.Fatalf("changed native pixel %v", p)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	t.Log("subsequent native redraw satisfied pending RFB request with exact pixels")
}
