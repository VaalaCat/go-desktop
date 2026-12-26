package rfb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

const EncodingExtendedDesktopSize int32 = -308
const msgSetDesktopSize byte = 251

type DesktopSizeReason uint16
type DesktopSizeStatus uint16

const (
	DesktopSizeServer DesktopSizeReason = iota
	DesktopSizeRequested
	DesktopSizeOtherClient
)
const (
	DesktopSizeSuccess DesktopSizeStatus = iota
	DesktopSizeProhibited
	DesktopSizeResources
	DesktopSizeInvalidLayout
	DesktopSizeForwarded
)

// ScreenLayout represents a viewport of the exported framebuffer, not a
// promise that an OS physical monitor with that ID exists.
type ScreenLayout struct {
	ID     uint32
	Bounds image.Rectangle
	Flags  uint32
}
type DesktopLayout struct {
	Size    image.Point
	Screens []ScreenLayout
}
type DesktopSizeEvent struct {
	Reason   DesktopSizeReason
	Status   DesktopSizeStatus
	Layout   DesktopLayout
	Sequence uint64
}

func (l DesktopLayout) clone() DesktopLayout {
	l.Screens = append([]ScreenLayout(nil), l.Screens...)
	return l
}
func (l DesktopLayout) Validate(maxPixels int) error {
	if maxPixels <= 0 {
		maxPixels = frame.DefaultMaxPixels
	}
	if l.Size.X <= 0 || l.Size.Y <= 0 || l.Size.X > 65535 || l.Size.Y > 65535 || int64(l.Size.X)*int64(l.Size.Y) > int64(maxPixels) || len(l.Screens) == 0 || len(l.Screens) > 255 {
		return fmt.Errorf("rfb: invalid desktop layout dimensions or screen count")
	}
	full := image.Rectangle{Max: l.Size}
	ids := make(map[uint32]bool, len(l.Screens))
	for _, screen := range l.Screens {
		if screen.Bounds.Empty() || !screen.Bounds.In(full) || ids[screen.ID] {
			return fmt.Errorf("rfb: invalid desktop screen geometry or duplicate ID")
		}
		ids[screen.ID] = true
	}
	return nil
}
func singleLayout(size image.Point) DesktopLayout {
	return DesktopLayout{Size: size, Screens: []ScreenLayout{{ID: 0, Bounds: image.Rectangle{Max: size}}}}
}
func readScreens(r io.Reader, size image.Point, n int) (DesktopLayout, error) {
	l := DesktopLayout{Size: size, Screens: make([]ScreenLayout, n)}
	var b [16]byte
	for i := range l.Screens {
		if e := wire.Read(r, b[:]); e != nil {
			return DesktopLayout{}, e
		}
		x, y, w, h := int(wire.U16(b[4:6])), int(wire.U16(b[6:8])), int(wire.U16(b[8:10])), int(wire.U16(b[10:12]))
		l.Screens[i] = ScreenLayout{ID: wire.U32(b[:4]), Bounds: image.Rect(x, y, x+w, y+h), Flags: wire.U32(b[12:])}
	}
	return l, nil
}
func putScreens(b []byte, screens []ScreenLayout) {
	for i, s := range screens {
		p := b[i*16:]
		wire.Put32(p[:4], s.ID)
		wire.Put16(p[4:6], uint16(s.Bounds.Min.X))
		wire.Put16(p[6:8], uint16(s.Bounds.Min.Y))
		wire.Put16(p[8:10], uint16(s.Bounds.Dx()))
		wire.Put16(p[10:12], uint16(s.Bounds.Dy()))
		wire.Put32(p[12:16], s.Flags)
	}
}
func writeExtendedDesktopSize(w *bufio.Writer, reason DesktopSizeReason, status DesktopSizeStatus, layout DesktopLayout) error {
	b := make([]byte, 4+12+4+16*len(layout.Screens))
	b[3] = 1
	wire.Put16(b[4:6], uint16(reason))
	wire.Put16(b[6:8], uint16(status))
	wire.Put16(b[8:10], uint16(layout.Size.X))
	wire.Put16(b[10:12], uint16(layout.Size.Y))
	encoding := EncodingExtendedDesktopSize
	wire.Put32(b[12:16], uint32(encoding))
	b[16] = byte(len(layout.Screens))
	putScreens(b[20:], layout.Screens)
	if e := wire.Write(w, b); e != nil {
		return e
	}
	return w.Flush()
}

// DesktopLayout returns the most recently accepted negotiated layout.
func (c *Client) DesktopLayout() (DesktopLayout, bool) {
	c.desktopSizeMu.RLock()
	defer c.desktopSizeMu.RUnlock()
	return c.desktopLayout.clone(), c.desktopSizeReceived
}

// LastDesktopSizeEvent exposes metadata notifications, including rejected or
// forwarded requests. Sequence increments on every received EDS rectangle.
func (c *Client) LastDesktopSizeEvent() (DesktopSizeEvent, bool) {
	c.desktopSizeMu.RLock()
	defer c.desktopSizeMu.RUnlock()
	event := c.desktopSizeEvent
	event.Layout = event.Layout.clone()
	return event, c.desktopSizeReceived
}

// SetDesktopSize asynchronously requests a standard native layout change.
// The caller observes the result through ReadUpdate/ReadSurfaceUpdate and
// LastDesktopSizeEvent. It is illegal before a server EDS advertisement.
func (c *Client) SetDesktopSize(layout DesktopLayout) error {
	if !c.extendedDesktopSize {
		return fmt.Errorf("rfb: ExtendedDesktopSize not requested")
	}
	if _, ok := c.DesktopLayout(); !ok {
		return fmt.Errorf("rfb: SetDesktopSize not negotiated")
	}
	if e := layout.Validate(c.limits.MaxPixels); e != nil {
		return e
	}
	b := make([]byte, 8+16*len(layout.Screens))
	b[0] = msgSetDesktopSize
	wire.Put16(b[2:4], uint16(layout.Size.X))
	wire.Put16(b[4:6], uint16(layout.Size.Y))
	b[6] = byte(len(layout.Screens))
	putScreens(b[8:], layout.Screens)
	return c.send(b)
}
func (l DesktopLayout) isSingleScreen() bool {
	return len(l.Screens) == 1 && l.Screens[0].Bounds == (image.Rectangle{Max: l.Size})
}

func (c *Client) ResizeDesktop(size image.Point) error {
	layout, ok := c.DesktopLayout()
	if !ok || !layout.isSingleScreen() {
		return fmt.Errorf("rfb: no negotiated single-screen layout")
	}
	layout.Size = size
	layout.Screens[0].Bounds = image.Rectangle{Max: size}
	return c.SetDesktopSize(layout)
}
func (c *Client) readExtendedDesktopSize(reason, status, w, h int, pixelsSeen bool) (bool, error) {
	if !c.extendedDesktopSize {
		return false, fmt.Errorf("rfb: unsolicited ExtendedDesktopSize")
	}
	var n [4]byte
	if e := wire.Read(c.read, n[:]); e != nil {
		return false, e
	}
	l, e := readScreens(c.read, image.Pt(w, h), int(n[0]))
	if e != nil {
		return false, e
	}
	event := DesktopSizeEvent{Reason: DesktopSizeReason(reason), Status: DesktopSizeStatus(status), Layout: l}
	apply := event.Reason != DesktopSizeRequested || event.Status == DesktopSizeSuccess
	if event.Reason != DesktopSizeRequested {
		event.Status = DesktopSizeSuccess
	}
	resized := false
	if apply {
		if e = l.Validate(c.limits.MaxPixels); e != nil {
			return false, e
		}
		if l.Size != c.framebufferBounds().Size() {
			if pixelsSeen {
				return false, fmt.Errorf("rfb: ExtendedDesktopSize changed dimensions after framebuffer data")
			}
			if c.nativeMode {
				if e = validateVideoSize(l.Size, c.limits.MaxPixels); e != nil {
					return false, e
				}
				c.videoMu.Lock()
				c.nativeVideo.close()
				c.videoMu.Unlock()
				c.nativeBounds = image.Rectangle{Max: l.Size}
			} else {
				b, e := frame.New(l.Size.X, l.Size.Y, c.limits.MaxPixels)
				if e != nil {
					return false, e
				}
				c.videoMu.Lock()
				c.video.resetAll()
				c.videoMu.Unlock()
				c.buffer = b
			}
			resized = true
		}
	}
	c.desktopSizeMu.Lock()
	event.Sequence = c.desktopSizeEvent.Sequence + 1
	if apply {
		c.desktopLayout = l.clone()
		c.desktopSizeReceived = true
	}
	c.desktopSizeEvent = event
	if c.desktopSizeReply != nil && event.Reason == DesktopSizeRequested {
		c.desktopSizeReply <- event
		c.desktopSizeReply = nil
	}
	c.desktopSizeMu.Unlock()
	c.lastReadExtended = true
	return resized, nil
}

// Resize peer notifications are separate from frame requests, bounded and
// never merged. Slow peers are disconnected instead of silently losing an
// accepted client's ordered mode-change events.
type desktopResizePeer struct {
	events  chan DesktopLayout
	conn    io.Closer
	enabled bool
}

func (s *Server) registerDesktopResize(conn io.Closer) *desktopResizePeer {
	p := &desktopResizePeer{events: make(chan DesktopLayout, 32), conn: conn}
	s.desktopResizeMu.Lock()
	if s.desktopResizePeers == nil {
		s.desktopResizePeers = make(map[*desktopResizePeer]bool)
	}
	s.desktopResizePeers[p] = true
	s.desktopResizeMu.Unlock()
	return p
}
func (s *Server) unregisterDesktopResize(p *desktopResizePeer) {
	s.desktopResizeMu.Lock()
	delete(s.desktopResizePeers, p)
	s.desktopResizeMu.Unlock()
}
func (s *Server) setDesktopResizeEnabled(p *desktopResizePeer, enable bool) {
	s.desktopResizeMu.Lock()
	defer s.desktopResizeMu.Unlock()
	p.enabled = enable
	if !enable {
		for {
			select {
			case <-p.events:
			default:
				return
			}
		}
	}
}

// Synchronize a native frame size transition with an in-flight client
// resize, so peers receive reason 2 rather than an earlier spurious reason 0.
func (s *Server) popDesktopResize(p *desktopResizePeer) (DesktopLayout, bool) {
	s.desktopResizeMu.Lock()
	defer s.desktopResizeMu.Unlock()
	select {
	case l := <-p.events:
		return l, true
	default:
		return DesktopLayout{}, false
	}
}
func (s *Server) applyDesktopSize(ctx context.Context, peer *desktopResizePeer, input *inputState, l DesktopLayout, confirm func(context.Context, image.Point) error) DesktopSizeStatus {
	if !s.cfg.AllowResize {
		return DesktopSizeProhibited
	}
	// Only a live source capability may resize. A provider mode setter
	// requiring capture replacement is not an implicit remote operation.
	resizer, ok := s.source.(desktop.Resizer)
	if !ok {
		return DesktopSizeProhibited
	}
	if e := l.Validate(s.limits.MaxPixels); e != nil {
		return DesktopSizeInvalidLayout
	}
	if len(l.Screens) != 1 || l.Screens[0].ID != 0 || l.Screens[0].Flags != 0 || l.Screens[0].Bounds != (image.Rectangle{Max: l.Size}) {
		return DesktopSizeInvalidLayout
	}
	s.desktopResizeMu.Lock()
	defer s.desktopResizeMu.Unlock()
	acquired := false
	if !input.owner {
		if !s.controller.TryLock() {
			return DesktopSizeProhibited
		}
		input.owner = true
		acquired = true
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := resizer.Resize(rctx, l.Size)
	if err == nil {
		err = confirm(rctx, l.Size)
	}
	if err != nil {
		if acquired {
			// A failed confirmation after successful native Resize may have
			// acquired an engine lease; release all synthesized state too.
			if reset, ok := s.source.(desktop.InputResetter); ok {
				rctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
				_ = reset.ResetInput(rctx)
				cancel()
			}
			input.owner = false
			s.controller.Unlock()
		}
		switch {
		case errors.Is(err, desktop.ErrUnsupportedDisplayMode), errors.Is(err, desktop.ErrControlBusy), errors.Is(err, desktop.ErrUnsupportedInput):
			return DesktopSizeProhibited
		case errors.Is(err, desktop.ErrDisplayModeUnavailable):
			return DesktopSizeInvalidLayout
		default:
			return DesktopSizeResources
		}
	}
	for p := range s.desktopResizePeers {
		if p == peer || !p.enabled {
			continue
		}
		select {
		case p.events <- l.clone():
		default:
			p.enabled = false
			_ = p.conn.Close()
		}
	}
	return DesktopSizeSuccess
}
func (s *Server) confirmCPUSize(ctx context.Context, size image.Point) error {
	for {
		f, ch, e := desktop.ReadPixels(ctx, s.source)
		if e != nil {
			return e
		}
		if f.Buffer == nil {
			return fmt.Errorf("rfb: native source has no pixel buffer")
		}
		if f.Buffer.Bounds().Size() == size {
			return f.Buffer.Validate(s.limits.MaxPixels)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return fmt.Errorf("rfb: native source did not confirm requested size: %w", ctx.Err())
		}
	}
}
