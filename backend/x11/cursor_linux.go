//go:build linux && !android

package x11

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"

	"github.com/VaalaCat/go-desktop/desktop"
)

// XGB's generated Init writes package-global event/error decoder maps.
// A capability probe or second connection to the SAME X server need only
// install its own extension opcode once Open has registered the decoders.
// Avoid mutating the global maps in a lazy cursor request while capture is
// already reading events.
func cursorExtension(c *xgb.Conn) (byte, bool) {
	ext, e := xproto.QueryExtension(c, 6, "XFIXES").Reply()
	if e != nil || ext == nil || !ext.Present {
		return 0, false
	}
	c.ExtLock.Lock()
	c.Extensions["XFIXES"] = ext.MajorOpcode
	c.ExtLock.Unlock()
	v, e := xfixes.QueryVersion(c, 2, 0).Reply()
	return ext.FirstEvent, e == nil && v != nil && v.MajorVersion >= 2
}
func cursorSupported(c *xgb.Conn) bool { _, ok := cursorExtension(c); return ok }

// A dedicated authenticated X connection owns the XFixes event stream.
// XFixes emits cursor-shape notifications, not absolute motion notifications.
// QueryPointer therefore polls only position, and only after an explicit
// independent-cursor consumer requests its first snapshot. No image/capture
// work occurs on ordinary pointer moves.
type cursorTracker struct {
	conn      *xgb.Conn
	root      xproto.Window
	monitor   *selectedMonitor
	mu        sync.Mutex
	current   desktop.Cursor
	changed   chan struct{}
	err       error
	done      chan struct{}
	stop      chan struct{}
	closeOnce sync.Once
}

func openCursor(display string, root xproto.Window, eventBase byte, monitor *selectedMonitor) (*cursorTracker, error) {
	c, err := connectDisplay(context.Background(), display)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	if base, ok := cursorExtension(c); !ok || base != eventBase {
		return nil, desktop.ErrCursorUnavailable
	}
	if e := xfixes.SelectCursorInputChecked(c, root, xfixes.CursorNotifyMaskDisplayCursor).Check(); e != nil {
		return nil, e
	}
	t := &cursorTracker{conn: c, root: root, monitor: monitor, changed: make(chan struct{}), done: make(chan struct{}), stop: make(chan struct{})}
	cur, e := t.readShape()
	if e != nil {
		return nil, e
	}
	cur, e = t.readPosition(cur)
	if e != nil {
		return nil, e
	}
	t.current = cur
	ok = true
	go t.run()
	return t, nil
}

// XFixes promises ARGB32 premultiplied alpha. Convert to straight alpha to
// avoid darkened translucent edges when composed by an SDK renderer.
func cursorImage(reply *xfixes.GetCursorImageReply) (desktop.Cursor, error) {
	if reply == nil {
		return desktop.Cursor{}, fmt.Errorf("x11: missing cursor image")
	}
	w, h := int(reply.Width), int(reply.Height)
	if w <= 0 || h <= 0 || w > desktop.MaxCursorDimension || h > desktop.MaxCursorDimension ||
		len(reply.CursorImage) != w*h || int(reply.Xhot) >= w || int(reply.Yhot) >= h {
		return desktop.Cursor{}, fmt.Errorf("x11: invalid/oversized cursor image")
	}
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	straight := func(v, a uint32) byte {
		if a == 0 {
			return 0
		}
		return byte(min(uint32(255), (v*255+a/2)/a))
	}
	for i, v := range reply.CursorImage {
		a := v >> 24
		j := i * 4
		im.Pix[j], im.Pix[j+1], im.Pix[j+2], im.Pix[j+3] = straight(v>>16&255, a), straight(v>>8&255, a), straight(v&255, a), byte(a)
	}
	return desktop.Cursor{Shape: im, ShapeID: uint64(reply.CursorSerial), Hotspot: image.Pt(int(reply.Xhot), int(reply.Yhot)), Position: image.Pt(int(reply.X), int(reply.Y)), Visible: true}, nil
}

func (t *cursorTracker) readShape() (desktop.Cursor, error) {
	reply, e := xfixes.GetCursorImage(t.conn).Reply()
	if e != nil {
		return desktop.Cursor{}, e
	}
	return cursorImage(reply)
}
func (t *cursorTracker) readPosition(cur desktop.Cursor) (desktop.Cursor, error) {
	pos, e := xproto.QueryPointer(t.conn, t.root).Reply()
	if e != nil {
		return desktop.Cursor{}, e
	}
	if pos == nil {
		return desktop.Cursor{}, fmt.Errorf("x11: missing pointer reply")
	}
	cur.Visible = pos.SameScreen
	cur.Position = image.Pt(int(pos.RootX), int(pos.RootY))
	if t.monitor != nil {
		r := t.monitor.bounds()
		cur.Visible = cur.Visible && !r.Empty() && cur.Position.In(r)
		cur.Position = cur.Position.Sub(r.Min)
	}
	return cur, nil
}

func (t *cursorTracker) publish(cur desktop.Cursor) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return
	}
	old := t.current
	// Duplicate XFixes notifications may share the same server serial.
	if cur.ShapeID == old.ShapeID && cur.Hotspot == old.Hotspot && cur.Shape != nil && old.Shape != nil && cur.Shape.Bounds() == old.Shape.Bounds() {
		cur.Shape = old.Shape
	}
	if old != cur {
		t.current = cur
		close(t.changed)
		t.changed = make(chan struct{})
	}
}
func (t *cursorTracker) fail(e error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err == nil {
		t.err = e
		close(t.changed)
	}
}
func (t *cursorTracker) run() {
	defer close(t.done)
	notify := make(chan struct{}, 1)
	exit := make(chan struct{})
	go func() {
		defer close(exit)
		for {
			ev, e := t.conn.WaitForEvent()
			if ev == nil && e == nil {
				return
			}
			if _, ok := ev.(xfixes.CursorNotifyEvent); ok {
				select {
				case notify <- struct{}{}:
				default:
				}
			}
		}
	}()
	defer func() { t.conn.Close(); <-exit }()
	ticker := time.NewTicker(time.Second / 30)
	defer ticker.Stop()
	for {
		var cur desktop.Cursor
		var e error
		select {
		case <-t.stop:
			t.fail(desktop.ErrCursorUnavailable)
			return
		case <-exit:
			t.fail(fmt.Errorf("x11: cursor connection closed"))
			return
		case <-notify:
			cur, e = t.readShape()
		case <-ticker.C:
			t.mu.Lock()
			cur = t.current
			t.mu.Unlock()
		}
		if e == nil {
			cur, e = t.readPosition(cur)
		}
		if e != nil {
			t.fail(e)
			return
		}
		t.publish(cur)
	}
}
func (t *cursorTracker) snapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Cursor{}, nil, e
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return t.current, nil, t.err
	}
	return t.current, t.changed, nil
}
func (t *cursorTracker) close() {
	t.closeOnce.Do(func() { close(t.stop); t.conn.Close(); <-t.done })
}

func (d *captured) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Cursor{}, nil, e
	}
	d.cursorMu.Lock()
	defer d.cursorMu.Unlock()
	if d.cursorClosed {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	if d.cursor == nil {
		if d.cursorErr != nil {
			return desktop.Cursor{}, nil, d.cursorErr
		}
		t, e := openCursor(d.cursorDisplay, d.root, d.cursorEventBase, d.monitor)
		if e != nil {
			d.cursorErr = errors.Join(desktop.ErrCursorUnavailable, e)
			return desktop.Cursor{}, nil, d.cursorErr
		}
		d.cursor = t
	}
	return d.cursor.snapshot(ctx)
}
func (d *captured) closeCursor() {
	d.cursorMu.Lock()
	d.cursorClosed = true
	t := d.cursor
	d.cursorMu.Unlock()
	if t != nil {
		t.close()
	}
}

var _ desktop.CursorSource = (*captured)(nil)
