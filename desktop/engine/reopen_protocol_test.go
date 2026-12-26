package engine

import (
	"context"
	"image"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

func TestModeReopenSameRFBConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := newReopenProvider()
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	view := s.Attach(true)
	defer view.Close()
	a, b := net.Pipe()
	server := rfb.NewServer(view, rfb.ServerConfig{AllowNone: true, ReadOnly: true, AllowResize: true})
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(ctx, a) }()
	c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true, EnableExtendedDesktopSize: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if e = c.Request(image.Rect(0, 0, 4, 4), false); e != nil {
		t.Fatal(e)
	}
	if _, e = c.ReadUpdate(); e != nil {
		t.Fatal(e)
	} // initial EDS layout
	if u, e := c.ReadUpdate(); e != nil || u.Buffer.Bounds().Size() != image.Pt(4, 4) {
		t.Fatal(u, e)
	}
	if e = c.ResizeDesktop(image.Pt(8, 6)); e != nil {
		t.Fatal(e)
	}
	if _, e = c.ReadUpdate(); e != nil {
		t.Fatal(e)
	}
	ev, ok := c.LastDesktopSizeEvent()
	if !ok || ev.Status != rfb.DesktopSizeSuccess || ev.Reason != rfb.DesktopSizeRequested || ev.Layout.Size != image.Pt(8, 6) {
		t.Fatal(ev)
	}
	if e = c.Request(image.Rect(0, 0, 8, 6), false); e != nil {
		t.Fatal(e)
	}
	// EDS metadata is a separate update followed by actual pixels.
	if _, e = c.ReadUpdate(); e != nil {
		t.Fatal(e)
	}
	if u, e := c.ReadUpdate(); e != nil || u.Buffer.Bounds().Size() != image.Pt(8, 6) || len(u.Damage) == 0 {
		t.Fatal(u, e)
	}
	if s.CurrentSpec().DisplayID != "2" {
		t.Fatal("capture selection not refreshed")
	}
	c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server still running")
	}
}

func TestModeReopenSameSessionConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := newReopenProvider()
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	view := s.Attach(false)
	defer view.Close()
	a, b := net.Pipe()
	server := session.NewServer(view, session.ServerConfig{TrustedStream: true, AllowDisplayManagement: true, Displays: s})
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(ctx, a) }()
	c, e := session.Connect(ctx, b, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames | session.FeatureDisplays | session.FeatureDisplayManagement})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	f, e := c.NextFrame(ctx)
	if e != nil || f.Buffer.Bounds().Size() != image.Pt(4, 4) {
		t.Fatal(f, e)
	}
	if e = c.SetDisplayMode(ctx, "1", "new"); e != nil {
		t.Fatal(e)
	}
	f, e = c.NextFrame(ctx)
	if e != nil || f.Buffer.Bounds().Size() != image.Pt(8, 6) {
		t.Fatal(f, e)
	}
	c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server still running")
	}
}
