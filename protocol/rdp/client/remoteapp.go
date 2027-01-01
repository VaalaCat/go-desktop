package client

import (
	"context"
	"errors"
	"image"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/rail"
)

// RemoteAppClient consumes standard classic RemoteApp windows, without any UI
// dependencies. The private RDP backing store is never exposed to callers.
// This adapter currently supports one rectangular, visible live window.
type RemoteAppClient struct {
	c       *Client
	current atomic.Pointer[rail.WindowState]
}

// RemoteAppFrame describes the window and its cropped, immutable pixel frame.
// Window.ID is a connection-local protocol ID, not a native host handle.
type RemoteAppFrame struct {
	Window rail.WindowState
	Frame  frame.Frame
}

// ConnectRemoteApp uses the same pinned transport/security configuration as
// Connect, but requests a published application alias through the RAIL channel.
// It explicitly rejects desktop/GFX/clipboard fallback. ReadFrame verifies
// the server accepted the alias and supplied a supported window.
func ConnectRemoteApp(ctx context.Context, conn net.Conn, cfg ClientConfig, alias string) (*RemoteAppClient, error) {
	reject := func(e error) (*RemoteAppClient, error) {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, e
	}
	if !strings.HasPrefix(alias, "||") || len(alias) <= 2 {
		return reject(errors.New("rdp: RemoteApp requires a published ||alias"))
	}
	if _, e := (rail.ExecuteRequest{ExeOrFile: alias}).PDU(); e != nil {
		return reject(e)
	}
	if cfg.H264Decoder != nil || cfg.EnableClipboard || cfg.EnableFileClipboard || cfg.MaxTouchContacts != 0 || cfg.EnableCursor {
		return reject(errors.New("rdp: classic RemoteApp extensions unsupported"))
	}
	c, e := connect(ctx, conn, cfg, alias)
	if e != nil {
		return nil, e
	}
	return &RemoteAppClient{c: c}, nil
}

// ReadFrame pumps a single reader and returns only pixels inside the received
// authorized window bounds, not the underlying desktop frame.
func (r *RemoteAppClient) ReadFrame(wait time.Duration) (RemoteAppFrame, error) {
	c := r.c
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	n, e := c.c.PumpFrame(wait)
	if e != nil {
		r.current.Store(nil)
		return RemoteAppFrame{}, e
	}
	w, ok := c.c.RailWindow()
	if !ok {
		r.current.Store(nil)
	} else if old := r.current.Load(); old != nil && *old != w {
		r.current.Store(nil)
	}
	if n == 0 || !ok {
		return RemoteAppFrame{}, ErrNoUpdate
	}
	im := c.c.Framebuffer()
	rect := image.Rect(int(w.X), int(w.Y), int(w.X)+int(w.Width), int(w.Y)+int(w.Height))
	if im == nil || rect.Empty() || !rect.In(im.Bounds()) {
		r.current.Store(nil)
		return RemoteAppFrame{}, errors.New("rdp: RemoteApp pixels outside backing store")
	}
	// Use a subimage slice and copy only the requested window rows.
	sub := im.SubImage(rect).(*image.RGBA)
	b, e := copyRGBA(sub.Pix, sub.Stride, rect.Dx(), rect.Dy())
	if e != nil {
		r.current.Store(nil)
		return RemoteAppFrame{}, e
	}
	r.current.Store(&w)
	c.seq++
	return RemoteAppFrame{w, frame.Frame{Buffer: b, Sequence: c.seq, Time: time.Now()}}, nil
}

// SendInput accepts window-local coordinates and checks the current announced
// window identity before forwarding. No global desktop input route is offered.
func (r *RemoteAppClient) SendInput(windowID uint32, ev desktop.Event) error {
	c := r.c
	w := r.current.Load()
	if c.closed.Load() || w == nil || w.ID != windowID {
		return desktop.ErrTargetUnavailable
	}
	if ev.Kind == desktop.Pointer || ev.Kind == desktop.Scroll {
		if !ev.Position.In(image.Rect(0, 0, int(w.Width), int(w.Height))) {
			return desktop.ErrUnsupportedInput
		}
		ev.Position = ev.Position.Add(image.Pt(int(w.X), int(w.Y)))
		ev.FrameSize = image.Point{}
	}
	return c.SendInput(ev)
}
func (r *RemoteAppClient) NLA() bool    { return r.c.NLA() }
func (r *RemoteAppClient) Close() error { r.current.Store(nil); return r.c.Close() }
