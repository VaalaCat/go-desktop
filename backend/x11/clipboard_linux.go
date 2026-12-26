//go:build linux && !android

package x11

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/backend/internal/clipboard"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
)

// Dedicated authenticated connection: clipboard events cannot starve capture
// or consume its XDamage events. Only the CLIPBOARD selection is supported.
type clipboardBackend struct {
	conn     *xgb.Conn
	window   xproto.Window
	store    *clipboard.Store
	a        clipboardAtoms
	commands chan clipboardCommand
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
	chunk    int
}
type clipboardAtoms struct{ selection, targets, text, png, incr, property xproto.Atom }
type clipboardCommand struct {
	ctx     context.Context
	content desktop.ClipboardContent
	done    chan error
}
type transferKey struct {
	window   xproto.Window
	property xproto.Atom
}
type outgoingTransfer struct {
	data     []byte
	target   xproto.Atom
	sent     int
	deadline time.Time
	expires  time.Time
}
type incomingTransfer struct {
	owner       xproto.Window
	target      xproto.Atom
	timestamp   xproto.Timestamp
	content     desktop.ClipboardContent
	incremental bool
	data        []byte
	deadline    time.Time
	expires     time.Time
}

func newClipboard(p *Provider, ctx context.Context, root xproto.Window) (*clipboardBackend, error) {
	c, err := p.connect(ctx)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	if err = xfixes.Init(c); err != nil {
		return nil, fmt.Errorf("x11: clipboard needs XFixes: %w", err)
	}
	if v, e := xfixes.QueryVersion(c, 2, 0).Reply(); e != nil || v == nil || v.MajorVersion < 2 {
		return nil, fmt.Errorf("x11: clipboard XFixes v2 unavailable")
	}
	w, err := xproto.NewWindowId(c)
	if err != nil {
		return nil, err
	}
	if err = xproto.CreateWindowChecked(c, 0, w, root, 0, 0, 1, 1, 0, xproto.WindowClassInputOnly, 0, xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check(); err != nil {
		return nil, err
	}
	atoms := make([]xproto.Atom, 6)
	for i, name := range []string{"CLIPBOARD", "TARGETS", "UTF8_STRING", "image/png", "INCR", "GO_DESKTOP_CLIPBOARD"} {
		r, e := xproto.InternAtom(c, false, uint16(len(name)), name).Reply()
		if e != nil {
			return nil, e
		}
		if r == nil || r.Atom == 0 {
			return nil, fmt.Errorf("x11: clipboard atom %s", name)
		}
		atoms[i] = r.Atom
	}
	a := clipboardAtoms{atoms[0], atoms[1], atoms[2], atoms[3], atoms[4], atoms[5]}
	if err = xfixes.SelectSelectionInputChecked(c, w, a.selection, xfixes.SelectionEventMaskSetSelectionOwner|xfixes.SelectionEventMaskSelectionWindowDestroy|xfixes.SelectionEventMaskSelectionClientClose).Check(); err != nil {
		return nil, err
	}
	maxChunk := int(xproto.Setup(c).MaximumRequestLength)*4 - 32
	if maxChunk < 1024 {
		return nil, fmt.Errorf("x11: clipboard request length too small")
	}
	b := &clipboardBackend{conn: c, window: w, a: a, store: clipboard.NewStore(), commands: make(chan clipboardCommand), stop: make(chan struct{}), done: make(chan struct{}), chunk: min(maxChunk, 64<<10)}
	ok = true
	go b.run()
	return b, nil
}
func (b *clipboardBackend) close() {
	if b == nil {
		return
	}
	b.once.Do(func() { close(b.stop); b.conn.Close(); <-b.done })
}
func (b *clipboardBackend) snapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if b == nil {
		return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
	}
	return b.store.Snapshot(ctx)
}
func (b *clipboardBackend) set(ctx context.Context, c desktop.ClipboardContent) error {
	if b == nil {
		return desktop.ErrUnsupportedClipboard
	}
	if err := c.Validate(); err != nil {
		return err
	}
	cmd := clipboardCommand{ctx, c.Clone(), make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return desktop.ErrUnsupportedClipboard
	case b.commands <- cmd:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return desktop.ErrUnsupportedClipboard
	case err := <-cmd.done:
		return err
	}
}
func (b *clipboardBackend) owner() (xproto.Window, error) {
	r, err := xproto.GetSelectionOwner(b.conn, b.a.selection).Reply()
	if err != nil {
		return 0, err
	}
	if r == nil {
		return 0, fmt.Errorf("x11: clipboard owner missing")
	}
	return r.Owner, nil
}
func (b *clipboardBackend) request(in *incomingTransfer, target xproto.Atom) error {
	in.target = target
	in.incremental = false
	in.data = nil
	in.expires = time.Now().Add(12 * time.Second)
	in.deadline = earlier(in.expires, time.Now().Add(3*time.Second))
	if e := xproto.DeletePropertyChecked(b.conn, b.window, b.a.property).Check(); e != nil {
		return e
	}
	return xproto.ConvertSelectionChecked(b.conn, b.window, b.a.selection, target, b.a.property, in.timestamp).Check()
}
func (b *clipboardBackend) readProperty() (xproto.Atom, byte, []byte, error) {
	r, e := xproto.GetProperty(b.conn, true, b.window, b.a.property, xproto.GetPropertyTypeAny, 0, desktop.MaxClipboardBytes/4+1).Reply()
	if e != nil {
		return 0, 0, nil, e
	}
	if r == nil {
		return 0, 0, nil, fmt.Errorf("x11: clipboard property missing")
	}
	if r.BytesAfter != 0 || len(r.Value) > desktop.MaxClipboardBytes {
		return 0, 0, nil, desktop.ErrInvalidClipboard
	}
	n := int(r.ValueLen) * int(r.Format) / 8
	if n < 0 || n > len(r.Value) {
		return 0, 0, nil, desktop.ErrInvalidClipboard
	}
	return r.Type, r.Format, r.Value[:n], nil
}
func (b *clipboardBackend) storeProperty(w xproto.Window, prop, target xproto.Atom, fmtBits byte, data []byte) error {
	return xproto.ChangePropertyChecked(b.conn, xproto.PropModeReplace, w, prop, target, fmtBits, uint32(len(data)/(int(fmtBits)/8)), data).Check()
}
func (b *clipboardBackend) serve(ev xproto.SelectionRequestEvent, owned desktop.ClipboardContent, out map[transferKey]*outgoingTransfer) {
	prop := ev.Property
	if prop == 0 {
		prop = ev.Target
	}
	notify := xproto.SelectionNotifyEvent{Time: ev.Time, Requestor: ev.Requestor, Selection: ev.Selection, Target: ev.Target}
	defer func() { _ = xproto.SendEventChecked(b.conn, false, ev.Requestor, 0, string(notify.Bytes())).Check() }()
	if ev.Selection != b.a.selection || ev.Owner != b.window {
		return
	}
	var data []byte
	target := ev.Target
	switch target {
	case b.a.targets:
		targets := []xproto.Atom{b.a.targets, b.a.text}
		if latin1(owned.Text) {
			targets = append(targets, xproto.AtomString)
		}
		if len(owned.PNG) > 0 {
			targets = append(targets, b.a.png)
		}
		data = make([]byte, len(targets)*4)
		for i, a := range targets {
			xgb.Put32(data[i*4:], uint32(a))
		}
		if b.storeProperty(ev.Requestor, prop, xproto.AtomAtom, 32, data) == nil {
			notify.Property = prop
		}
		return
	case b.a.text:
		data = []byte(owned.Text)
	case xproto.AtomString:
		if !latin1(owned.Text) {
			return
		}
		data = make([]byte, 0, len(owned.Text))
		for _, r := range owned.Text {
			data = append(data, byte(r))
		}
	case b.a.png:
		if len(owned.PNG) == 0 {
			return
		}
		data = owned.PNG
	default:
		return
	}
	if len(data) <= b.chunk {
		if b.storeProperty(ev.Requestor, prop, target, 8, data) == nil {
			notify.Property = prop
		}
		return
	}
	k := transferKey{ev.Requestor, prop}
	if _, present := out[k]; present || len(out) >= 8 {
		return
	}
	if e := xproto.ChangeWindowAttributesChecked(b.conn, ev.Requestor, xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check(); e != nil {
		return
	}
	length := make([]byte, 4)
	xgb.Put32(length, uint32(len(data)))
	if b.storeProperty(ev.Requestor, prop, b.a.incr, 32, length) != nil {
		return
	}
	out[k] = &outgoingTransfer{data: data, target: target, deadline: time.Now().Add(5 * time.Second), expires: time.Now().Add(15 * time.Second)}
	notify.Property = prop
}
func (b *clipboardBackend) finishOutgoing(out map[transferKey]*outgoingTransfer, k transferKey) {
	delete(out, k)
	for key := range out {
		if key.window == k.window {
			return
		}
	}
	_ = xproto.ChangeWindowAttributesChecked(b.conn, k.window, xproto.CwEventMask, []uint32{0}).Check()
}
func (b *clipboardBackend) run() {
	defer close(b.done)
	defer b.store.Fail(desktop.ErrUnsupportedClipboard)
	events := make(chan xgb.Event, 32)
	quit := make(chan struct{})
	go func() {
		defer close(quit)
		defer close(events)
		for {
			ev, e := b.conn.WaitForEvent()
			if ev == nil && e == nil {
				return
			}
			if ev != nil {
				select {
				case events <- ev:
				case <-b.stop:
					return
				}
			}
		}
	}()
	defer func() { b.conn.Close(); <-quit }()
	var owned desktop.ClipboardContent
	var in *incomingTransfer
	out := make(map[transferKey]*outgoingTransfer)
	begin := func(owner xproto.Window, stamp xproto.Timestamp) {
		in = nil
		if owner == b.window {
			return
		}
		owned = desktop.ClipboardContent{}
		if owner == 0 {
			_ = b.store.Publish(owned)
			return
		}
		in = &incomingTransfer{owner: owner, timestamp: stamp}
		if b.request(in, b.a.text) != nil {
			in = nil
		}
	}
	advance := func(data []byte) {
		if in == nil {
			return
		}
		if in.target == b.a.text || in.target == xproto.AtomString {
			if in.target == b.a.text {
				if len(data) > 0 && utf8.Valid(data) {
					in.content.Text = string(data)
				} else {
					if b.request(in, xproto.AtomString) != nil {
						in = nil
					}
					return
				}
			} else {
				runes := make([]rune, len(data))
				for i, v := range data {
					runes[i] = rune(v)
				}
				text := string(runes)
				if len(text) <= desktop.MaxClipboardBytes {
					in.content.Text = text
				}
			}
			if b.request(in, b.a.png) != nil {
				in = nil
			}
			return
		}
		if in.target == b.a.png && len(data) > 0 {
			candidate := desktop.ClipboardContent{Text: in.content.Text, PNG: data}
			if candidate.Validate() == nil {
				in.content.PNG = data
			}
		}
		// Do not publish data raced by a change in clipboard owner.
		if owner, e := b.owner(); e == nil && owner == in.owner {
			_ = b.store.Publish(in.content)
		}
		in = nil
	}
	if owner, e := b.owner(); e == nil {
		begin(owner, 0)
	}
	// Only a live transfer needs a deadline. No constant polling while idle.
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		var timerC <-chan time.Time
		next := time.Time{}
		if in != nil {
			next = in.deadline
		}
		for _, t := range out {
			if next.IsZero() || t.deadline.Before(next) {
				next = t.deadline
			}
		}
		if !next.IsZero() {
			timer.Reset(max(0, time.Until(next)))
			timerC = timer.C
		}
		select {
		case <-b.stop:
			return
		case cmd := <-b.commands:
			if e := cmd.ctx.Err(); e != nil {
				cmd.done <- e
				break
			}
			e := xproto.SetSelectionOwnerChecked(b.conn, b.window, b.a.selection, 0).Check()
			if e == nil {
				var actual xproto.Window
				actual, e = b.owner()
				if e == nil && actual != b.window {
					e = fmt.Errorf("x11: clipboard owner changed")
				}
			}
			if e == nil {
				in = nil
				owned = cmd.content
				e = b.store.Publish(owned)
			}
			cmd.done <- e
		case ev, ok := <-events:
			if !ok {
				return
			}
			switch v := ev.(type) {
			case xfixes.SelectionNotifyEvent:
				if v.Selection == b.a.selection && v.Window == b.window {
					actual, e := b.owner()
					if e == nil && actual == v.Owner {
						begin(actual, v.SelectionTimestamp)
					}
				}
			case xproto.SelectionRequestEvent:
				b.serve(v, owned, out)
			case xproto.SelectionNotifyEvent:
				if in == nil || v.Requestor != b.window || v.Selection != b.a.selection || v.Target != in.target || in.incremental || (in.timestamp != 0 && v.Time != in.timestamp) {
					break
				}
				if v.Property != b.a.property {
					advance(nil)
					break
				}
				typ, bits, data, e := b.readProperty()
				if e != nil {
					advance(nil)
					break
				}
				if typ == b.a.incr && bits == 32 && len(data) == 4 {
					if xgb.Get32(data) > desktop.MaxClipboardBytes {
						advance(nil)
						break
					}
					in.incremental = true
					in.deadline = earlier(in.expires, time.Now().Add(3*time.Second))
				} else if typ == in.target && bits == 8 {
					advance(data)
				} else {
					advance(nil)
				}
			case xproto.PropertyNotifyEvent:
				if v.Window == b.window && v.Atom == b.a.property && v.State == xproto.PropertyNewValue && in != nil && in.incremental {
					typ, bits, data, e := b.readProperty()
					if e != nil || typ != in.target || bits != 8 || len(in.data)+len(data) > desktop.MaxClipboardBytes {
						advance(nil)
						break
					}
					if len(data) == 0 {
						advance(in.data)
						break
					}
					in.data = append(in.data, data...)
					in.deadline = earlier(in.expires, time.Now().Add(3*time.Second))
				} else if v.State == xproto.PropertyDelete {
					k := transferKey{v.Window, v.Atom}
					t := out[k]
					if t == nil {
						break
					}
					if t.sent == len(t.data) {
						_ = b.storeProperty(k.window, k.property, t.target, 8, nil)
						b.finishOutgoing(out, k)
						break
					}
					end := min(t.sent+b.chunk, len(t.data))
					if b.storeProperty(k.window, k.property, t.target, 8, t.data[t.sent:end]) != nil {
						b.finishOutgoing(out, k)
						break
					}
					t.sent = end
					t.deadline = earlier(t.expires, time.Now().Add(5*time.Second))
				}
			}
		case <-timerC:
			now := time.Now()
			if in != nil && !now.Before(in.deadline) {
				advance(nil)
			}
			for k, t := range out {
				if !now.Before(t.deadline) {
					b.finishOutgoing(out, k)
				}
			}
		}
		if timerC != nil && !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}
}

func (d *captured) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return d.clipboard.snapshot(ctx)
}
func (d *captured) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	return d.clipboard.set(ctx, c)
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func latin1(text string) bool {
	for _, r := range text {
		if r > 255 {
			return false
		}
	}
	return true
}
