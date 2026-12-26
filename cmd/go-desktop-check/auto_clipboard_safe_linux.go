//go:build linux && !android

package main

import (
	"context"
	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"os"
	"strings"
)

func autoClipboard(ctx context.Context, d desktop.Desktop, r *report) error {
	if strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland") || os.Getenv("WAYLAND_DISPLAY") != "" {
		r.Clipboard = "skipped: Wayland selection owner cannot be safely restored"
		return nil
	}
	src, ok := d.(desktop.ClipboardSource)
	sink, sok := d.(desktop.ClipboardSink)
	if !ok || !sok {
		r.Clipboard = "unsupported"
		return nil
	}
	c, e := xgb.NewConn()
	if e != nil {
		r.Clipboard = "skipped: cannot check current selection owner"
		return nil
	}
	defer c.Close()
	a, e := xproto.InternAtom(c, false, 9, "CLIPBOARD").Reply()
	if e != nil {
		return e
	}
	owner, e := xproto.GetSelectionOwner(c, a.Atom).Reply()
	if e != nil || owner.Owner != 0 {
		r.Clipboard = "skipped: existing X11 clipboard owner cannot be restored after process exit"
		return nil
	}
	p := x11.NewProvider(x11.Options{AllowClipboard: true, FPS: 1})
	peer, e := p.Open(ctx, desktop.Spec{DisplayID: r.DisplayID})
	if e != nil {
		r.Clipboard = "unsupported independent X11 selection connection"
		return nil
	}
	defer peer.Close()
	otherSink, ok := peer.(desktop.ClipboardSink)
	otherSrc, sok := peer.(desktop.ClipboardSource)
	if !ok || !sok {
		return desktop.ErrUnsupportedClipboard
	}
	owner, e = xproto.GetSelectionOwner(c, a.Atom).Reply()
	if e != nil || owner.Owner != 0 {
		r.Clipboard = "skipped: X11 clipboard changed before test"
		return nil
	}
	f, g := clipboardFixture(1), clipboardFixture(2)
	if e = otherSink.SetClipboard(ctx, f); e != nil {
		r.Clipboard = "FAIL independent selection write"
		return e
	}
	if e = waitClipboard(ctx, src, f); e != nil {
		r.Clipboard = "FAIL selection event/read"
		return e
	}
	if e = sink.SetClipboard(ctx, g); e != nil {
		r.Clipboard = "FAIL SDK selection write"
		return e
	}
	if e = waitClipboard(ctx, otherSrc, g); e != nil {
		r.Clipboard = "FAIL independent selection read"
		return e
	}
	r.Clipboard = "PASS actual X11 selection across two authenticated connections, Unicode + PNG; temporary owner released on close"
	return nil
}
