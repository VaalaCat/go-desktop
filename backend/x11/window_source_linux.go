//go:build linux && !android

package x11

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/composite"
	"github.com/jezek/xgb/damage"
	"github.com/jezek/xgb/xproto"
)

// windowSource binds a native XComposite window pixmap. It never reads the
// root drawable or uses XTEST for input. The selected resource is monitored
// independently of title, position and focus.
type windowSource struct {
	mu             sync.Mutex
	conn           *xgb.Conn
	window         xproto.Window
	meta           desktop.Target
	geo            targetNativeGeometry
	max            int
	pixmap         xproto.Pixmap
	damage         damage.Damage
	store          *framestore.Store
	dirty, rebind  bool
	mappingChanged bool
	failed         error
	initialSize    image.Point
	closed         bool
	once           sync.Once
	stop           chan struct{}
	done           chan struct{}
	input          *windowInput
}

func localTargetDisplay(name string) bool {
	// Short server-checked target routing is allowed only on a local X
	// connection. Remote X servers may have unbounded query latency.
	return strings.HasPrefix(name, ":") || strings.HasPrefix(name, "unix:") || strings.HasPrefix(name, "127.0.0.1:") || strings.HasPrefix(name, "localhost:")
}

func (p *Provider) openWindowSource(ctx context.Context, w xproto.Window, meta desktop.Target) (desktop.Desktop, error) {
	c, e := p.connect(ctx)
	if e != nil {
		return nil, e
	}
	success := false
	defer func() {
		if !success {
			c.Close()
		}
	}()
	if e = composite.Init(c); e != nil {
		return nil, desktop.ErrUnsupportedTarget
	}
	if v, e := composite.QueryVersion(c, 0, 2).Reply(); e != nil || v == nil || v.MajorVersion == 0 && v.MinorVersion < 2 {
		return nil, desktop.ErrUnsupportedTarget
	}
	// Subscribe before making a pixmap; a stale handle never implicitly
	// selects another drawable on the same backend connection.
	if e = xproto.ChangeWindowAttributesChecked(c, w, xproto.CwEventMask, []uint32{xproto.EventMaskStructureNotify}).Check(); e != nil {
		return nil, desktop.ErrTargetUnavailable
	}
	if e = composite.RedirectWindowChecked(c, w, composite.RedirectAutomatic).Check(); e != nil {
		return nil, fmt.Errorf("x11: window Composite redirect: %w", e)
	}
	d := &windowSource{conn: c, window: w, meta: meta, max: p.opt.MaxPixels, store: framestore.NewStore(p.opt.MaxPixels), stop: make(chan struct{}), done: make(chan struct{}), dirty: true, rebind: true}
	if damage.Init(c) == nil {
		if _, e := damage.QueryVersion(c, 1, 1).Reply(); e == nil {
			if id, e := damage.NewDamageId(c); e == nil {
				if e = damage.CreateChecked(c, id, xproto.Drawable(w), damage.ReportLevelNonEmpty).Check(); e == nil {
					d.damage = id
				}
			}
		}
	}
	// The first capture is an exact off-screen native window image.
	for tries := 0; tries < 3; tries++ {
		if e = d.captureLocked(); e != nil {
			return nil, e
		}
		if !d.rebind {
			break
		}
	}
	if d.rebind {
		return nil, desktop.ErrTargetUnavailable
	}
	d.initialSize = d.meta.PixelSize
	d.meta.Input = desktop.TargetInputCapabilities{}
	d.meta.InputScope = desktop.InputScopeNone
	if p.opt.AllowInput && localTargetDisplay(p.opt.Display) {
		ctrl, e := newWindowInput(c, w)
		if e != nil {
			return nil, e
		}
		d.input = ctrl
		d.meta.Input = desktop.TargetInputCapabilities{Pointer: true, Keys: true}
		d.meta.InputScope = desktop.InputScopeWindow
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	success = true
	go d.run(time.Duration(float64(time.Second)/p.opt.FPS), p.opt.SafetyRefresh)
	if d.input != nil {
		return &windowControlled{windowSource: d}, nil
	}
	return d, nil
}
func (d *windowSource) failLocked(e error) error {
	if d.failed == nil {
		d.failed = errors.Join(desktop.ErrTargetUnavailable, e)
		d.store.Fail(d.failed)
	}
	return d.failed
}
func (d *windowSource) drainLocked() error {
	if d.failed != nil {
		return d.failed
	}
	for {
		ev, e := d.conn.PollForEvent()
		if ev == nil && e == nil {
			return nil
		}
		if e != nil {
			return d.failLocked(e)
		}
		switch msg := ev.(type) {
		case xproto.DestroyNotifyEvent:
			if msg.Window == d.window {
				return d.failLocked(desktop.ErrTargetUnavailable)
			}
		case xproto.UnmapNotifyEvent:
			if msg.Window == d.window {
				return d.failLocked(desktop.ErrTargetUnavailable)
			}
		case xproto.ConfigureNotifyEvent:
			if msg.Window == d.window {
				d.dirty = true
				if int(msg.Width) != d.geo.rect.Dx() || int(msg.Height) != d.geo.rect.Dy() || msg.BorderWidth != d.geo.border {
					d.rebind = true
				}
			}
		case xproto.ReparentNotifyEvent:
			if msg.Window == d.window {
				d.dirty = true
			}
		case xproto.MappingNotifyEvent:
			// Release held keycodes on the old mapping; refresh before a new key.
			d.mappingChanged = true
		case damage.NotifyEvent:
			if msg.Damage == d.damage {
				d.dirty = true
			}
		}
	}
}
func (d *windowSource) geometryLocked() (targetNativeGeometry, error) {
	g, e := readTargetGeometry(d.conn, d.window, d.max)
	if e != nil {
		return targetNativeGeometry{}, d.failLocked(e)
	}
	if e = d.drainLocked(); e != nil {
		return targetNativeGeometry{}, e
	}
	return g, nil
}
func (d *windowSource) newPixmapLocked() error {
	id, e := xproto.NewPixmapId(d.conn)
	if e != nil {
		return e
	}
	if e = composite.NameWindowPixmapChecked(d.conn, d.window, id).Check(); e != nil {
		return e
	}
	old := d.pixmap
	d.pixmap = id
	d.rebind = false
	if old != 0 {
		_ = xproto.FreePixmapChecked(d.conn, old).Check()
	}
	return nil
}
func (d *windowSource) captureLocked() error {
	if d.closed {
		return desktop.ErrTargetUnavailable
	}
	if e := d.drainLocked(); e != nil {
		return e
	}
	g, e := d.geometryLocked()
	if e != nil {
		return e
	}
	if d.geo.rect.Size() != g.rect.Size() || d.geo.border != g.border {
		d.rebind = true
	}
	if d.rebind || d.pixmap == 0 {
		if e = d.newPixmapLocked(); e != nil {
			return d.failLocked(e)
		}
	}
	if d.damage != 0 {
		if e = damage.SubtractChecked(d.conn, d.damage, 0, 0).Check(); e != nil {
			return d.failLocked(e)
		}
	}
	// Named pixmap includes the border on servers that allocate it with
	// Composite; derive the offset from the pixmap's actual dimensions.
	pg, e := xproto.GetGeometry(d.conn, xproto.Drawable(d.pixmap)).Reply()
	if e != nil || pg == nil {
		return d.failLocked(e)
	}
	size := g.rect.Size()
	x, y := 0, 0
	if int(pg.Width) == size.X+2*int(g.border) && int(pg.Height) == size.Y+2*int(g.border) {
		x, y = int(g.border), int(g.border)
	}
	if !(int(pg.Width) == size.X && int(pg.Height) == size.Y) && !(x != 0 && int(pg.Width) == size.X+2*x && int(pg.Height) == size.Y+2*y) {
		return d.failLocked(fmt.Errorf("x11: unexpected named pixmap geometry %dx%d for window %v", pg.Width, pg.Height, size))
	}
	// Clear prior work before issuing read; events arriving during native
	// acquisition set dirty again. Old named pixmaps retain the original
	// resource and cannot point at an unrelated window.
	d.dirty = false
	cookie := xproto.GetImage(d.conn, xproto.ImageFormatZPixmap, xproto.Drawable(d.pixmap), int16(x), int16(y), uint16(size.X), uint16(size.Y), ^uint32(0))
	raw, e := cookie.Cookie.Reply()
	if e != nil {
		return d.failLocked(e)
	}
	pix, e := imagePayload(raw, size.X*size.Y*4)
	if e != nil {
		return d.failLocked(e)
	}
	// A destroy/unmap queued during read prevents publishing the image.
	if e = d.drainLocked(); e != nil {
		return e
	}
	if d.rebind {
		return nil
	} // raced resize: next tick obtains current pixmap
	changed := d.meta.Bounds != g.rect || d.meta.PixelSize != size
	if changed {
		d.meta.GeometryRevision++
	}
	d.geo = g
	d.meta.Bounds = g.rect
	d.meta.PixelSize = size
	// Raw legacy pointer/keyboard packets contain no geometry revision.
	// Preserve ongoing view capture, but refuse all target input if its
	// initial mapping changed until the source is explicitly reopened.
	if d.initialSize != (image.Point{}) && d.initialSize != size {
		d.meta.Input = desktop.TargetInputCapabilities{}
		d.meta.InputScope = desktop.InputScopeNone
	}
	if e = d.store.PublishOwnedBGRA(pix, size.X, size.Y, time.Now()); e != nil {
		return d.failLocked(e)
	}
	return nil
}
func (d *windowSource) run(interval, refresh time.Duration) {
	defer close(d.done)
	if interval <= 0 {
		interval = time.Second / 30
	}
	if refresh <= 0 {
		refresh = time.Second
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	safety := time.NewTicker(refresh)
	defer safety.Stop()
	for {
		force := false
		select {
		case <-d.stop:
			return
		case <-tick.C:
		case <-safety.C:
			force = true
		}
		d.mu.Lock()
		e := d.drainLocked()
		if e == nil && (force || d.dirty) {
			e = d.captureLocked()
		}
		d.mu.Unlock()
		if e != nil {
			return
		}
	}
}
func (d *windowSource) CurrentTarget(ctx context.Context) (desktop.Target, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Target{}, e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return desktop.Target{}, desktop.ErrTargetUnavailable
	}
	// Synchronize lifecycle notifications without sampling new pixels.
	if _, e := xproto.GetInputFocus(d.conn).Reply(); e != nil {
		return desktop.Target{}, d.failLocked(e)
	}
	if e := d.drainLocked(); e != nil {
		return desktop.Target{}, e
	}
	return d.meta, nil
}
func (d *windowSource) Backend() string { return "x11-composite-window" }
func (d *windowSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return d.store.Snapshot(ctx)
}
func (d *windowSource) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return d.store.PixelSnapshot(ctx)
}
func (d *windowSource) Close() error {
	d.once.Do(func() {
		close(d.stop)
		d.mu.Lock()
		d.closed = true
		if d.input != nil && d.failed == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			_ = d.resetLocked(ctx)
			cancel()
		}
		_ = d.store.Close()
		// Closing the X connection releases Composite redirect, damage and
		// named pixmap resources. No target window is destroyed or unmapped.
		d.conn.Close()
		d.mu.Unlock()
		<-d.done
	})
	return nil
}

type windowControlled struct{ *windowSource }

func (d *windowControlled) Input(ctx context.Context, e desktop.Event) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return desktop.ErrTargetUnavailable
	}
	return d.sendLocked(ctx, e)
}
func (d *windowControlled) ResetInput(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	return d.resetLocked(ctx)
}

var _ desktop.TargetSource = (*windowSource)(nil)
var _ desktop.InputSink = (*windowControlled)(nil)
