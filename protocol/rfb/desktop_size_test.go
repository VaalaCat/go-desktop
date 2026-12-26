package rfb

import (
	"context"
	"encoding/binary"
	"image"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type resizeFixture struct {
	*memory.Desktop
	calls atomic.Int32
}

func (d *resizeFixture) Resize(ctx context.Context, size image.Point) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	d.calls.Add(1)
	if size != image.Pt(72, 48) && size != image.Pt(64, 40) {
		return desktop.ErrDisplayModeUnavailable
	}
	return d.PublishOwned(picture(size.X, size.Y))
}
func newResizeClient(t *testing.T, ctx context.Context, s *Server, extended bool) *Client {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- s.ServeConn(ctx, a) }()
	c, e := Connect(ctx, b, ClientConfig{AllowNone: true, EnableExtendedDesktopSize: extended})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		_ = c.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("server did not close")
		}
	})
	return c
}
func readLayoutEvent(t *testing.T, c *Client, reason DesktopSizeReason, status DesktopSizeStatus, size image.Point, resized bool) {
	t.Helper()
	u, e := c.ReadUpdate()
	if e != nil {
		t.Fatal(e)
	}
	event, ok := c.LastDesktopSizeEvent()
	if !ok || event.Reason != reason || event.Status != status || event.Layout.Size != size || u.Resized != resized || len(u.Damage) != 0 {
		t.Fatalf("unexpected desktop metadata %+v update resized=%v damage=%v", event, u.Resized, u.Damage)
	}
}
func initialLayout(t *testing.T, c *Client, size image.Point) {
	t.Helper()
	if e := c.Request(image.Rectangle{Max: size}, false); e != nil {
		t.Fatal(e)
	}
	readLayoutEvent(t, c, DesktopSizeServer, DesktopSizeSuccess, size, false)
	u, e := c.ReadUpdate()
	if e != nil || u.Buffer.Bounds().Size() != size || len(u.Damage) == 0 {
		t.Fatalf("full image after metadata %+v %v", u, e)
	}
}

func TestExtendedDesktopResizeAndOtherViewer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mem, e := memory.New(picture(64, 40))
	if e != nil {
		t.Fatal(e)
	}
	defer mem.Close()
	d := &resizeFixture{Desktop: mem}
	// ReadOnly controls input, independently authorized resize is allowed.
	server := NewServer(d, ServerConfig{AllowNone: true, ReadOnly: true, AllowResize: true})
	c := newResizeClient(t, ctx, server, true)
	watcher := newResizeClient(t, ctx, server, true)
	legacy := newResizeClient(t, ctx, server, false)
	old, next := image.Pt(64, 40), image.Pt(72, 48)
	if e := c.ResizeDesktop(next); e == nil {
		t.Fatal("resize sent before server negotiation")
	}
	initialLayout(t, c, old)
	initialLayout(t, watcher, old)
	request(t, legacy, image.Rectangle{Max: old}, false)
	if e := c.ResizeDesktop(next); e != nil {
		t.Fatal(e)
	}
	readLayoutEvent(t, c, DesktopSizeRequested, DesktopSizeSuccess, next, true)
	// Other EDS client receives reason 2 with no pending framebuffer request.
	readLayoutEvent(t, watcher, DesktopSizeOtherClient, DesktopSizeSuccess, next, true)
	u := request(t, legacy, image.Rectangle{Max: old}, true)
	if !u.Resized || u.Buffer.Bounds().Size() != next {
		t.Fatal("legacy DesktopSize lost")
	}
	u = request(t, c, image.Rectangle{Max: next}, true)
	assertPixels(t, picture(next.X, next.Y), u.Buffer)
	if d.calls.Load() != 1 {
		t.Fatalf("resize called %d times", d.calls.Load())
	}
	// Repeated full requests produce EDS metadata without invalidating same-size pixels.
	initialLayout(t, c, next)
	if e := c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}); e != nil {
		t.Fatal(e)
	}
	select {
	case ev := <-mem.Events():
		t.Fatalf("resize opt-in granted keyboard input: %+v", ev)
	case <-time.After(20 * time.Millisecond):
	}
	// Valid wire multi-screen layout, unsupported native topology.
	layout := DesktopLayout{Size: next, Screens: []ScreenLayout{{ID: 0, Bounds: image.Rect(0, 0, 36, 48)}, {ID: 1, Bounds: image.Rect(36, 0, 72, 48)}}}
	if e := c.SetDesktopSize(layout); e != nil {
		t.Fatal(e)
	}
	readLayoutEvent(t, c, DesktopSizeRequested, DesktopSizeInvalidLayout, next, false)
	if d.calls.Load() != 1 {
		t.Fatal("multi-screen request mutated native source")
	}
	// Native mode unavailable is invalid layout, never a fake scaled frame.
	if e := c.ResizeDesktop(image.Pt(80, 50)); e != nil {
		t.Fatal(e)
	}
	readLayoutEvent(t, c, DesktopSizeRequested, DesktopSizeInvalidLayout, next, false)
	if l, _ := c.DesktopLayout(); l.Size != next {
		t.Fatal("rejected request changed client layout")
	}
	if e := c.ResizeDesktop(old); e != nil {
		t.Fatal(e)
	}
	readLayoutEvent(t, c, DesktopSizeRequested, DesktopSizeSuccess, old, true)
	readLayoutEvent(t, watcher, DesktopSizeOtherClient, DesktopSizeSuccess, old, true)
}

func TestExtendedDesktopResizeProhibitedAndExternal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	mem, e := memory.New(picture(64, 40))
	if e != nil {
		t.Fatal(e)
	}
	defer mem.Close()
	d := &resizeFixture{Desktop: mem}
	c := newResizeClient(t, ctx, NewServer(d, ServerConfig{AllowNone: true}), true)
	old, next := image.Pt(64, 40), image.Pt(72, 48)
	initialLayout(t, c, old)
	if e := c.ResizeDesktop(next); e != nil {
		t.Fatal(e)
	}
	readLayoutEvent(t, c, DesktopSizeRequested, DesktopSizeProhibited, old, false)
	if d.calls.Load() != 0 {
		t.Fatal("default config changed native mode")
	}
	if e := mem.PublishOwned(picture(next.X, next.Y)); e != nil {
		t.Fatal(e)
	}
	if e := c.Request(image.Rectangle{Max: old}, true); e != nil {
		t.Fatal(e)
	}
	readLayoutEvent(t, c, DesktopSizeServer, DesktopSizeSuccess, next, true)
	u := request(t, c, image.Rectangle{Max: next}, true)
	assertPixels(t, picture(next.X, next.Y), u.Buffer)
}

func TestExtendedDesktopMalformedLayout(t *testing.T) {
	// Overlap is legal per the screen model, duplicate IDs and outside-root
	// bounds are not. Invalid server reason/status payloads never allocate.
	l := DesktopLayout{Size: image.Pt(64, 40), Screens: []ScreenLayout{{ID: 1, Bounds: image.Rect(0, 0, 40, 40)}, {ID: 2, Bounds: image.Rect(30, 0, 64, 40)}}}
	if e := l.Validate(0); e != nil {
		t.Fatal(e)
	}
	l.Screens[1].ID = 1
	if l.Validate(0) == nil {
		t.Fatal("duplicate screen ID accepted")
	}
	l.Screens[1].ID = 2
	l.Screens[1].Bounds.Max.X = 65
	if l.Validate(0) == nil {
		t.Fatal("outside screen accepted")
	}
	l.Size = image.Pt(65535, 65535)
	if l.Validate(16) == nil {
		t.Fatal("oversize desktop accepted")
	}
}

func TestNativeExtendedDesktopMetadata(t *testing.T) {
	src := &surfaceFixtureSource{}
	old, next := image.Pt(320, 180), image.Pt(640, 360)
	bounds := image.Rectangle{Max: old}
	src.publish(t, old, 1, nil)
	r := connectSurfaceFixture(t, src, nil, false, func(r *surfaceFixtureRun) ClientConfig {
		c := nativeFixtureClient(r)
		c.EnableExtendedDesktopSize = true
		return c
	})
	metadata := r.request(t, bounds, false)
	if metadata.Frame.Surface != nil || metadata.Resized {
		t.Fatal("native metadata was not independent")
	}
	event, ok := r.c.LastDesktopSizeEvent()
	if !ok || event.Reason != DesktopSizeServer {
		t.Fatal(event)
	}
	u, e := r.c.ReadSurfaceUpdate()
	if e != nil || u.Frame.Surface == nil {
		t.Fatal("missing native full picture after metadata", e)
	}
	u.Close()
	if e = r.c.ResizeDesktop(next); e != nil {
		t.Fatal(e)
	}
	u, e = r.c.ReadSurfaceUpdate()
	if e != nil {
		t.Fatal(e)
	}
	event, _ = r.c.LastDesktopSizeEvent()
	if u.Resized || event.Status != DesktopSizeProhibited || event.Reason != DesktopSizeRequested {
		t.Fatalf("strict resize not prohibited %+v", event)
	}
	src.publish(t, next, 2, nil)
	u = r.request(t, bounds, true)
	event, _ = r.c.LastDesktopSizeEvent()
	if !u.Resized || u.Bounds.Size() != next || event.Reason != DesktopSizeServer {
		t.Fatalf("native external resize %+v %+v", u, event)
	}
	u = r.request(t, image.Rectangle{Max: next}, true)
	if u.Frame.Surface == nil {
		t.Fatal("native picture missing after EDS")
	}
	u.Close()
	if src.cpu.Load() != 0 {
		t.Fatal("native EDS touched CPU framebuffer")
	}
}

var _ desktop.Resizer = (*resizeFixture)(nil)

func TestExtendedDesktopRunWithContinuousUpdates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	mem, e := memory.New(picture(64, 40))
	if e != nil {
		t.Fatal(e)
	}
	defer mem.Close()
	d := &resizeFixture{Desktop: mem}
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- NewServer(d, ServerConfig{AllowNone: true, AllowResize: true}).ServeConn(ctx, a) }()
	c, e := Connect(ctx, b, ClientConfig{AllowNone: true, EnableExtendedDesktopSize: true, ContinuousUpdates: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	frames := make(chan image.Point, 8)
	runDone := make(chan error, 1)
	go func() {
		runDone <- c.Run(ctx, func(u frame.Update) error {
			if len(u.Damage) > 0 {
				frames <- u.Buffer.Bounds().Size()
			}
			return nil
		})
	}()
	select {
	case sz := <-frames:
		if sz != image.Pt(64, 40) {
			t.Fatal(sz)
		}
	case e := <-runDone:
		t.Fatal(e)
	case <-ctx.Done():
		t.Fatal("initial frame loop stalled")
	}
	if e = c.ResizeDesktop(image.Pt(72, 48)); e != nil {
		t.Fatal(e)
	}
	for {
		select {
		case sz := <-frames:
			if sz == image.Pt(72, 48) {
				goto ready
			}
		case e := <-runDone:
			t.Fatal(e)
		case <-ctx.Done():
			t.Fatal("continuous EDS resize loop stalled")
		}
	}
ready:
	ev, ok := c.LastDesktopSizeEvent()
	if !ok || ev.Reason != DesktopSizeRequested || ev.Status != DesktopSizeSuccess {
		t.Fatal(ev)
	}
	cancel()
	select {
	case <-runDone:
	case <-time.After(time.Second):
		t.Fatal("reader did not stop")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("server did not stop")
	}
}

func TestExtendedDesktopSizeWithPixels(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		width                 byte
		edsFirst, rejected    bool
		wantError, wantResize bool
	}{
		{name: "same size before pixels", width: 3, edsFirst: true},
		{name: "same size after pixels", width: 3},
		{name: "resize before pixels", width: 4, edsFirst: true, wantResize: true},
		{name: "resize after pixels", width: 4, wantError: true},
		{name: "rejected size after pixels", width: 4, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{EnableExtendedDesktopSize: true})
			reason, status := byte(0), byte(0)
			if tc.rejected {
				reason, status = 1, 2
			}
			metadata := []byte{0, reason, 0, status, 0, tc.width, 0, 1, 0xff, 0xff, 0xfe, 0xcc,
				1, 0, 0, 0, 0, 0, 0, 7, 0, 0, 0, 0, 0, tc.width, 0, 1, 0, 0, 0, 0}
			width := byte(3)
			if tc.wantResize {
				width = tc.width
			}
			pixels := []byte{0, 0, 0, 0, 0, width, 0, 1, 0, 0, 0, 0}
			for x := range width {
				pixels = binary.BigEndian.AppendUint32(pixels, uint32(x+1)<<24)
			}
			update := []byte{0, 0, 0, 2}
			if tc.edsFirst {
				update = append(append(update, metadata...), pixels...)
			} else {
				update = append(append(update, pixels...), metadata...)
			}
			wrote := make(chan error, 1)
			go func() { _, err := peer.Write(update); wrote <- err }()
			u, err := c.ReadUpdate()
			if writeErr := <-wrote; writeErr != nil {
				t.Fatal(writeErr)
			}
			if tc.wantError {
				if err == nil {
					t.Fatal("accepted layout change after pixels")
				}
				return
			}
			if err != nil || u.Resized != tc.wantResize || len(u.Damage) != 1 || u.Buffer.Width != int(width) || u.Buffer.Pix[(width-1)*4] != width {
				t.Fatalf("wrong framebuffer: %+v, %v", u, err)
			}
			event, _ := c.LastDesktopSizeEvent()
			if event.Sequence != 1 || event.Reason != DesktopSizeReason(reason) || event.Status != DesktopSizeStatus(status) {
				t.Fatalf("wrong layout event: %+v", event)
			}
			if got := NewSource(c).IsResizeSupported(); got == tc.rejected {
				t.Fatalf("layout advertised = %v, rejected = %v", got, tc.rejected)
			}
		})
	}
}
