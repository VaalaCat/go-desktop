package integration_test

import (
	"context"
	"errors"
	"image"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

type digitizerFixture struct {
	*memory.Desktop
	mu       sync.Mutex
	geometry desktop.InputGeometry
	touches  []desktop.TouchFrame
	pens     []desktop.PenEvent
}

func (d *digitizerFixture) ResetInput(context.Context) error { return nil }
func (d *digitizerFixture) PointerCapabilities() desktop.PointerCapabilities {
	return desktop.PointerCapabilities{MaxTouches: 4, TouchPressure: true, Pen: true, PenPressure: true, PenHover: true, PenTilt: true}
}
func (d *digitizerFixture) InputGeometry(context.Context) (desktop.InputGeometry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.geometry, nil
}
func (d *digitizerFixture) Touch(_ context.Context, f desktop.TouchFrame) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.Geometry != d.geometry {
		return desktop.ErrStaleInputGeometry
	}
	f.Contacts = append([]desktop.TouchContact(nil), f.Contacts...)
	d.touches = append(d.touches, f)
	return nil
}
func (d *digitizerFixture) Pen(_ context.Context, p desktop.PenEvent) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.Geometry != d.geometry {
		return desktop.ErrStaleInputGeometry
	}
	d.pens = append(d.pens, p)
	return nil
}
func TestRDPEIActualTLSContactLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m, e := memory.New(gfxFixture(t, 1))
	if e != nil {
		t.Fatal(e)
	}
	d := &digitizerFixture{Desktop: m, geometry: desktop.InputGeometry{Generation: 7, Size: image.Pt(640, 360)}}
	cfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: cfg, Authorize: func(context.Context, *yard.ConnInfo) error { return nil }, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, AllowInput: true})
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
		r, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(ctx, r)
		}
		done <- e
	}()
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	c, e := client.Connect(ctx, conn, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 640, Height: 360, MaxTouchContacts: 4})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	var g desktop.InputGeometry
	for {
		_, e = c.ReadFrame(30 * time.Millisecond)
		if e != nil && !errors.Is(e, client.ErrNoUpdate) {
			t.Fatal(e)
		}
		g, e = c.InputGeometry(ctx)
		if e == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("digitizer not negotiated", e)
		}
	}
	if caps := c.PointerCapabilities(); caps.MaxTouches != 4 || !caps.Pen {
		t.Fatalf("caps %+v", caps)
	}
	touch := func(points ...desktop.TouchContact) {
		t.Helper()
		if e := c.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: points}); e != nil {
			t.Fatal(e)
		}
	}
	touch(desktop.TouchContact{ID: 1000, Phase: desktop.ContactDown, Position: image.Pt(41, 51), HasPressure: true, Pressure: 32768}, desktop.TouchContact{ID: 2000, Phase: desktop.ContactDown, Position: image.Pt(101, 151)})
	touch(desktop.TouchContact{ID: 1000, Phase: desktop.ContactMove, Position: image.Pt(60, 70)}, desktop.TouchContact{ID: 2000, Phase: desktop.ContactMove, Position: image.Pt(120, 170)})
	touch(desktop.TouchContact{ID: 1000, Phase: desktop.ContactUp, Position: image.Pt(60, 70)})
	touch(desktop.TouchContact{ID: 2000, Phase: desktop.ContactCancel, Position: image.Pt(120, 170)})
	pen := func(phase desktop.ContactPhase) {
		t.Helper()
		if e := c.Pen(ctx, desktop.PenEvent{Geometry: g, ID: 42, Phase: phase, Position: image.Pt(200, 220), HasPressure: true, Pressure: 32768, HasTilt: true, TiltX: -20, TiltY: 30, Barrel: true}); e != nil {
			t.Fatal(e)
		}
	}
	pen(desktop.ContactHover)
	pen(desktop.ContactDown)
	pen(desktop.ContactMove)
	pen(desktop.ContactUp)
	pen(desktop.ContactLeave)
	// Reject stale displayed geometry before even writing a PDU.
	stale := g
	stale.Generation++
	if e := c.Touch(ctx, desktop.TouchFrame{Geometry: stale, Contacts: []desktop.TouchContact{{ID: 3, Phase: desktop.ContactDown, Position: image.Pt(20, 20)}}}); !errors.Is(e, desktop.ErrStaleInputGeometry) {
		t.Fatal("stale accepted", e)
	}
	// A final active contact is canceled by the server on connection close.
	touch(desktop.TouchContact{ID: 3000, Phase: desktop.ContactDown, Position: image.Pt(10, 20)})
	for {
		d.mu.Lock()
		got := len(d.touches) >= 5 && len(d.pens) >= 5
		d.mu.Unlock()
		if got {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no observed contacts")
		case <-time.After(5 * time.Millisecond):
		}
	}
	c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server not closed")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.touches) != 6 || len(d.pens) != 5 {
		t.Fatalf("touch/pen counts %d/%d", len(d.touches), len(d.pens))
	}
	a, b := d.touches[0].Contacts, d.touches[1].Contacts
	if len(a) != 2 || len(b) != 2 || a[0].ID == a[1].ID || a[0].ID != b[0].ID || a[1].ID != b[1].ID || a[0].Phase != desktop.ContactDown || b[0].Position != image.Pt(60, 70) || b[1].Position != image.Pt(120, 170) {
		t.Fatalf("invalid contacts %v %v", a, b)
	}
	if lift := d.touches[2].Contacts; len(lift) != 2 || lift[1].ID != b[1].ID || lift[1].Phase != desktop.ContactMove || lift[1].Position != b[1].Position {
		t.Fatalf("other contact not kept active across lift: %+v", lift)
	}
	if d.touches[2].Contacts[0].Phase != desktop.ContactUp || d.touches[3].Contacts[0].Phase != desktop.ContactCancel || d.touches[5].Contacts[0].Phase != desktop.ContactCancel {
		t.Fatalf("missing releases %+v", d.touches)
	}
	if p := d.pens[2]; p.Phase != desktop.ContactMove || !p.HasPressure || p.Pressure < 32700 || p.Pressure > 32800 || !p.HasTilt || p.TiltX != -20 || p.TiltY != 30 || !p.Barrel {
		t.Fatalf("pen lost attributes %+v", p)
	}
	t.Log("standard RDPEI over actual TLS/DVC: two simultaneous contacts, independent movement, lift and cancel, pen pressure/tilt/hover, stale geometry rejection and disconnect cancel; simulated native application")
}

func TestRDPEIReadOnlyDoesNotExposeDigitizer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, e := memory.New(gfxFixture(t, 1))
	if e != nil {
		t.Fatal(e)
	}
	d := &digitizerFixture{Desktop: m, geometry: desktop.InputGeometry{Generation: 7, Size: image.Pt(640, 360)}}
	cfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: cfg, Authorize: func(context.Context, *yard.ConnInfo) error { return nil }, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }})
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
		r, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(ctx, r)
		}
		done <- e
	}()
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	c, e := client.Connect(ctx, conn, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 640, Height: 360, MaxTouchContacts: 4})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	for i := 0; i < 8; i++ {
		_, e = c.ReadFrame(20 * time.Millisecond)
		if e != nil && !errors.Is(e, client.ErrNoUpdate) {
			t.Fatal(e)
		}
	}
	if caps := c.PointerCapabilities(); caps.MaxTouches != 0 || caps.Pen {
		t.Fatalf("readonly negotiated digitizer: %+v", caps)
	}
	if e = c.Touch(ctx, desktop.TouchFrame{Geometry: d.geometry, Contacts: []desktop.TouchContact{{ID: 1, Phase: desktop.ContactDown, Position: image.Pt(4, 4)}}}); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal("readonly touch result", e)
	}
	c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server did not close")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.touches)+len(d.pens) != 0 {
		t.Fatal("readonly injection")
	}
}
