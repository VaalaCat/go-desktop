//go:build linux && !android

package x11

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/composite"
	"github.com/jezek/xgb/res"
	"github.com/jezek/xgb/xproto"
)

// targetCatalog keeps the X connection subscribed to each listed window's
// destruction. No title or raw XID is an authorization token. DestroyNotify
// invalidates the corresponding incarnation even if the XID is later reused.
type targetCatalog struct {
	mu       sync.Mutex
	conn     *xgb.Conn
	byWindow map[xproto.Window]desktop.Target
	byRef    map[desktop.TargetRef]xproto.Window
	next     uint64
	done     chan struct{}
	stopped  chan struct{}
	dead     bool
}

func newTargetCatalog(c *xgb.Conn) (*targetCatalog, error) {
	if e := composite.Init(c); e != nil {
		return nil, fmt.Errorf("%w: XComposite unavailable", desktop.ErrUnsupportedTarget)
	}
	v, e := composite.QueryVersion(c, 0, 2).Reply()
	if e != nil || v == nil || v.MajorVersion == 0 && v.MinorVersion < 2 {
		return nil, fmt.Errorf("%w: XComposite 0.2 required", desktop.ErrUnsupportedTarget)
	}
	t := &targetCatalog{conn: c, byWindow: make(map[xproto.Window]desktop.Target), byRef: make(map[desktop.TargetRef]xproto.Window), done: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		defer close(t.stopped)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-t.done:
				return
			case <-tick.C:
				t.mu.Lock()
				t.drainLocked()
				dead := t.dead
				t.mu.Unlock()
				if dead {
					return
				}
			}
		}
	}()
	return t, nil
}
func (t *targetCatalog) forgetLocked(w xproto.Window) {
	old, ok := t.byWindow[w]
	if ok {
		delete(t.byRef, old.Ref)
		delete(t.byWindow, w)
	}
}
func (t *targetCatalog) drainLocked() {
	for {
		ev, e := t.conn.PollForEvent()
		if ev == nil && e == nil {
			return
		}
		if e != nil {
			t.dead = true
			clear(t.byWindow)
			clear(t.byRef)
			return
		}
		if de, ok := ev.(xproto.DestroyNotifyEvent); ok {
			t.forgetLocked(de.Window)
		}
	}
}
func (t *targetCatalog) syncLocked() error {
	if t.dead {
		return desktop.ErrTargetUnavailable
	}
	// Reply orders all previous destruction notifications on this X connection.
	if _, e := xproto.GetInputFocus(t.conn).Reply(); e != nil {
		t.dead = true
		return errors.Join(desktop.ErrTargetUnavailable, e)
	}
	t.drainLocked()
	if t.dead {
		return desktop.ErrTargetUnavailable
	}
	return nil
}
func (p *Provider) targetInventory(ctx context.Context) (*targetCatalog, error) {
	p.targetsMu.Lock()
	defer p.targetsMu.Unlock()
	if p.targets != nil {
		return p.targets, nil
	}
	c, e := p.connect(ctx)
	if e != nil {
		return nil, e
	}
	t, e := newTargetCatalog(c)
	if e != nil {
		c.Close()
		return nil, e
	}
	p.targets = t
	return t, nil
}

// CloseTargets releases the optional inventory watcher and invalidates its
// outstanding references. Already-open window sources have their own native
// subscriptions, references and cleanup. A subsequent discovery creates a
// fresh catalog. The provider's ordinary monitor methods use no such watcher.
func (p *Provider) CloseTargets() error {
	p.targetsMu.Lock()
	t := p.targets
	p.targets = nil
	p.targetsMu.Unlock()
	if t == nil {
		return nil
	}
	close(t.done)
	t.mu.Lock()
	t.dead = true
	clear(t.byWindow)
	clear(t.byRef)
	t.conn.Close()
	t.mu.Unlock()
	<-t.stopped
	return nil
}

func targetAtom(c *xgb.Conn, name string) xproto.Atom {
	a, e := xproto.InternAtom(c, true, uint16(len(name)), name).Reply()
	if e != nil || a == nil {
		return 0
	}
	return a.Atom
}
func targetProperty(c *xgb.Conn, w xproto.Window, atom xproto.Atom, limit uint32) *xproto.GetPropertyReply {
	if atom == 0 {
		return nil
	}
	r, e := xproto.GetProperty(c, false, w, atom, xproto.GetPropertyTypeAny, 0, limit).Reply()
	if e != nil || r == nil || r.Type == 0 || r.BytesAfter != 0 {
		return nil
	}
	return r
}
func targetString(c *xgb.Conn, w xproto.Window, atom xproto.Atom) string {
	p := targetProperty(c, w, atom, 512)
	if p == nil || p.Format != 8 {
		return ""
	}
	return strings.ToValidUTF8(strings.ReplaceAll(strings.TrimRight(string(p.Value), "\x00"), "\x00", " / "), "�")
}
func targetWindows(c *xgb.Conn, root xproto.Window) ([]xproto.Window, error) {
	// Prefer managed client windows, not a window manager's frame or the
	// composite overlay. An owned X display without a WM has direct children.
	if a := targetProperty(c, root, targetAtom(c, "_NET_CLIENT_LIST"), 4096); a != nil && a.Format == 32 && a.Type == xproto.AtomWindow {
		var out []xproto.Window
		for i := 0; i+4 <= len(a.Value); i += 4 {
			out = append(out, xproto.Window(xgb.Get32(a.Value[i:])))
		}
		return out, nil
	}
	r, e := xproto.QueryTree(c, root).Reply()
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, desktop.ErrTargetUnavailable
	}
	return r.Children, nil
}
func targetVisual(c *xgb.Conn, root xproto.Window, depth byte, visual xproto.Visualid) bool {
	setup := xproto.Setup(c)
	if setup.ImageByteOrder != xproto.ImageOrderLSBFirst {
		return false
	}
	packed := false
	for _, f := range setup.PixmapFormats {
		if f.Depth == depth && f.BitsPerPixel == 32 && f.ScanlinePad == 32 {
			packed = true
			break
		}
	}
	if !packed {
		return false
	}
	for _, s := range setup.Roots {
		if s.Root != root {
			continue
		}
		for _, d := range s.AllowedDepths {
			if d.Depth != depth {
				continue
			}
			for _, v := range d.Visuals {
				if v.VisualId == visual && v.Class == xproto.VisualClassTrueColor && v.RedMask == 0xff0000 && v.GreenMask == 0xff00 && v.BlueMask == 0xff {
					return true
				}
			}
		}
	}
	return false
}

type targetNativeGeometry struct {
	root   xproto.Window
	rect   image.Rectangle
	border uint16
	depth  byte
}

func readTargetGeometry(c *xgb.Conn, w xproto.Window, max int) (targetNativeGeometry, error) {
	a, e := xproto.GetWindowAttributes(c, w).Reply()
	if e != nil || a == nil || a.MapState != xproto.MapStateViewable || a.Class != xproto.WindowClassInputOutput {
		return targetNativeGeometry{}, desktop.ErrTargetUnavailable
	}
	g, e := xproto.GetGeometry(c, xproto.Drawable(w)).Reply()
	if e != nil || g == nil || g.Width == 0 || g.Height == 0 || int64(g.Width)*int64(g.Height) > int64(max) || !targetVisual(c, g.Root, g.Depth, a.Visual) {
		return targetNativeGeometry{}, desktop.ErrTargetUnavailable
	}
	tr, e := xproto.TranslateCoordinates(c, w, g.Root, 0, 0).Reply()
	if e != nil || tr == nil || !tr.SameScreen {
		return targetNativeGeometry{}, desktop.ErrTargetUnavailable
	}
	x, y := int(tr.DstX), int(tr.DstY)
	return targetNativeGeometry{root: g.Root, rect: image.Rect(x, y, x+int(g.Width), y+int(g.Height)), border: g.BorderWidth, depth: g.Depth}, nil
}
func xresAppID(c *xgb.Conn, w xproto.Window, ok bool) string {
	if !ok {
		return ""
	}
	r, e := res.QueryClientIds(c, 1, []res.ClientIdSpec{{Client: uint32(w), Mask: res.ClientIdMaskClientXID}}).Reply()
	if e != nil || r == nil {
		return ""
	}
	for _, v := range r.Ids {
		if v.Spec.Mask&res.ClientIdMaskClientXID != 0 {
			// XRes reports the owning X client, not a caller-controlled _NET_WM_PID.
			return fmt.Sprintf("x11-client:%08x", v.Spec.Client)
		}
	}
	return ""
}
func (p *Provider) ListTargets(ctx context.Context) ([]desktop.Target, error) {
	t, e := p.targetInventory(ctx)
	if e != nil {
		return nil, e
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e = t.syncLocked(); e != nil {
		return nil, e
	}
	c := t.conn
	resOK := res.Init(c) == nil
	if resOK {
		v, e := res.QueryVersion(c, 1, 2).Reply()
		resOK = e == nil && v != nil && (v.ServerMajor > 1 || v.ServerMajor == 1 && v.ServerMinor >= 2)
	}
	nameAtom := targetAtom(c, "_NET_WM_NAME")
	parentAtom := targetAtom(c, "WM_TRANSIENT_FOR")
	appAtom := targetAtom(c, "WM_CLASS")
	var out []desktop.Target
	found := make(map[xproto.Window]bool)
	parents := make(map[xproto.Window]xproto.Window)
	for _, root := range xproto.Setup(c).Roots {
		ws, e := targetWindows(c, root.Root)
		if e != nil {
			return nil, e
		}
		if len(ws) > 4096 {
			return nil, fmt.Errorf("x11: window inventory exceeds limit")
		}
		for _, w := range ws {
			if e = ctx.Err(); e != nil {
				return nil, e
			}
			if w == 0 || w == root.Root || found[w] {
				continue
			}
			geo, e := readTargetGeometry(c, w, p.opt.MaxPixels)
			if e != nil {
				continue
			}
			ref := t.byWindow[w].Ref
			if !ref.Valid() || ref.Kind != desktop.TargetWindow {
				// Subscribe before publishing this incarnation.
				if e = xproto.ChangeWindowAttributesChecked(c, w, xproto.CwEventMask, []uint32{xproto.EventMaskStructureNotify}).Check(); e != nil {
					continue
				}
				if _, e = readTargetGeometry(c, w, p.opt.MaxPixels); e != nil {
					continue
				}
				var id [16]byte
				if _, e = rand.Read(id[:]); e != nil {
					return nil, e
				}
				t.next++
				ref = desktop.TargetRef{Kind: desktop.TargetWindow, ID: "x11:" + hex.EncodeToString(id[:]), Generation: t.next}
			}
			title := targetString(c, w, nameAtom)
			if title == "" {
				title = targetString(c, w, xproto.AtomWmName)
			}
			app := targetString(c, w, appAtom)
			appID := xresAppID(c, w, resOK)
			if appID == "" {
				appID = ref.ID
			} // no guessed sibling ownership
			v := desktop.Target{Ref: ref, Title: title, AppID: appID, AppName: app, Bounds: geo.rect, PixelSize: geo.rect.Size(), GeometryRevision: 1}
			if p.opt.AllowInput && localTargetDisplay(p.opt.Display) {
				v.Input = desktop.TargetInputCapabilities{Pointer: true, Keys: true}
				v.InputScope = desktop.InputScopeWindow
			}
			t.byWindow[w] = v
			t.byRef[ref] = w
			found[w] = true
			if par := targetProperty(c, w, parentAtom, 1); par != nil && par.Format == 32 && par.Type == xproto.AtomWindow && len(par.Value) == 4 {
				parents[w] = xproto.Window(xgb.Get32(par.Value))
			}
		}
	}
	if e = t.syncLocked(); e != nil {
		return nil, e
	}
	// Forget unlisted/unmapped windows; a later remap requires fresh selection.
	for w := range t.byWindow {
		if !found[w] {
			t.forgetLocked(w)
		}
	}
	for w, v := range t.byWindow {
		if par, ok := t.byWindow[parents[w]]; ok {
			v.Parent = par.Ref
		}
		t.byWindow[w] = v
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref.Generation < out[j].Ref.Generation })
	return slices.Clone(out), ctx.Err()
}

func (t *targetCatalog) resolve(ref desktop.TargetRef) (xproto.Window, desktop.Target, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.syncLocked(); e != nil {
		return 0, desktop.Target{}, e
	}
	w, ok := t.byRef[ref]
	if !ok || t.byWindow[w].Ref != ref {
		return 0, desktop.Target{}, desktop.ErrTargetUnavailable
	}
	return w, t.byWindow[w], nil
}

func (p *Provider) OpenTarget(ctx context.Context, ref desktop.TargetRef) (desktop.Desktop, error) {
	if !ref.Valid() || ref.Kind != desktop.TargetWindow {
		return nil, desktop.ErrTargetUnavailable
	}
	p.targetsMu.Lock()
	t := p.targets
	p.targetsMu.Unlock()
	if t == nil {
		return nil, desktop.ErrTargetUnavailable
	}
	w, meta, e := t.resolve(ref)
	if e != nil {
		return nil, e
	}
	source, e := p.openWindowSource(ctx, w, meta)
	if e != nil {
		return nil, e
	}
	// The catalog was subscribed before construction. A destruction/reuse
	// during open invalidates the old reference before any consumer sees it.
	if _, _, e = t.resolve(ref); e != nil {
		_ = source.Close()
		return nil, e
	}
	return source, nil
}

var _ desktop.TargetProvider = (*Provider)(nil)
