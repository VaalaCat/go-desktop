//go:build darwin && !ios

package main

import (
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/go-macos/objc"
	"runtime"
	"unsafe"
)

type pasteboardFormat struct {
	kind string
	data []byte
}
type pasteboardBackup struct {
	items [][]pasteboardFormat
	count uintptr
}

func macPB() objc.ID { return objc.ClassID("NSPasteboard").Send(objc.Sel("generalPasteboard")) }
func readPB(limit int) (pasteboardBackup, error) {
	var backup pasteboardBackup
	var ret error
	objc.AutoreleasePool(func() {
		pb := macPB()
		backup.count = objc.Msg0(pb, objc.Sel("changeCount"))
		items := pb.Send(objc.Sel("pasteboardItems"))
		n := objc.Msg0(items, objc.Sel("count"))
		if n > 16 {
			ret = errors.New("clipboard has too many items for safe temporary restore")
			return
		}
		for i := uintptr(0); i < n; i++ {
			item := items.Send(objc.Sel("objectAtIndex:"), i)
			types := item.Send(objc.Sel("types"))
			tn := objc.Msg0(types, objc.Sel("count"))
			if tn > 32 {
				ret = errors.New("clipboard has too many representations")
				return
			}
			var out []pasteboardFormat
			for j := uintptr(0); j < tn; j++ {
				typ := types.Send(objc.Sel("objectAtIndex:"), j)
				name := objc.GoString(typ)
				// Do not touch file promises, rich/opaque application formats, or any
				// values that cannot be recreated as a finite self-contained data item.
				switch name {
				case "public.utf8-plain-text", "public.utf16-external-plain-text", "public.utf16-plain-text", "public.png", "public.tiff", "public.jpeg", "public.rtf", "public.html":
				default:
					ret = errors.New("clipboard contains a representation not safe to restore")
					return
				}
				data := item.Send(objc.Sel("dataForType:"), typ)
				if data == 0 {
					ret = errors.New("clipboard representation unavailable")
					return
				}
				size := objc.Msg0(data, objc.Sel("length"))
				if size > uintptr(limit) {
					ret = errors.New("clipboard backup exceeds limit")
					return
				}
				buf := make([]byte, int(size))
				if len(buf) > 0 {
					objc.Msg2(data, objc.Sel("getBytes:length:"), uintptr(unsafe.Pointer(&buf[0])), size)
					runtime.KeepAlive(buf)
				}
				limit -= len(buf)
				out = append(out, pasteboardFormat{name, buf})
			}
			backup.items = append(backup.items, out)
		}
		if objc.Msg0(pb, objc.Sel("changeCount")) != backup.count {
			ret = errors.New("clipboard changed during backup")
		}
	})
	return backup, ret
}
func writePB(items [][]pasteboardFormat, expect uintptr) (uintptr, error) {
	var result uintptr
	var ret error
	objc.AutoreleasePool(func() {
		pb := macPB()
		if objc.Msg0(pb, objc.Sel("changeCount")) != expect {
			ret = errors.New("clipboard changed; preserving newer content")
			return
		}
		objects := objc.ClassID("NSMutableArray").Send(objc.Sel("array"))
		if objects == 0 {
			ret = errors.New("clipboard item array unavailable")
			return
		}
		for _, formats := range items {
			item := objc.ClassID("NSPasteboardItem").Send(objc.Sel("alloc")).Send(objc.Sel("init"))
			if item == 0 {
				ret = errors.New("clipboard item unavailable")
				return
			}
			for _, f := range formats {
				var ptr unsafe.Pointer
				if len(f.data) > 0 {
					ptr = unsafe.Pointer(&f.data[0])
				}
				data := objc.ClassID("NSData").Send(objc.Sel("dataWithBytes:length:"), ptr, uintptr(len(f.data)))
				runtime.KeepAlive(f.data)
				if data == 0 || item.Send(objc.Sel("setData:forType:"), data, objc.NSString(f.kind)) == 0 {
					item.Send(objc.Sel("release"))
					ret = errors.New("clipboard representation rejected")
					return
				}
			}
			objects.Send(objc.Sel("addObject:"), item)
			item.Send(objc.Sel("release"))
		}
		// Check a second time immediately before mutation.
		if objc.Msg0(pb, objc.Sel("changeCount")) != expect {
			ret = errors.New("clipboard changed; preserving newer content")
			return
		}
		pb.Send(objc.Sel("clearContents"))
		result = objc.Msg0(pb, objc.Sel("changeCount"))
		if len(items) > 0 && pb.Send(objc.Sel("writeObjects:"), objects) == 0 {
			ret = errors.New("clipboard write rejected")
			return
		}
		result = objc.Msg0(pb, objc.Sel("changeCount"))
	})
	return result, ret
}
func readFixturePB(want desktop.ClipboardContent) (uintptr, error) {
	b, e := readPB(desktop.MaxClipboardBytes)
	if e != nil {
		return b.count, e
	}
	var got desktop.ClipboardContent
	for _, item := range b.items {
		for _, f := range item {
			switch f.kind {
			case "public.utf8-plain-text":
				got.Text = string(f.data)
			case "public.png":
				got.PNG = f.data
			}
		}
	}
	if !sameClipboard(got, want) {
		return b.count, errors.New("native clipboard did not equal test fixture")
	}
	return b.count, nil
}
func autoClipboard(ctx context.Context, d desktop.Desktop, r *report) (ret error) {
	src, ok := d.(desktop.ClipboardSource)
	sink, sok := d.(desktop.ClipboardSink)
	if !ok || !sok {
		r.Clipboard = "unsupported"
		return nil
	}
	if e := objc.Load(objc.Foundation, objc.AppKit); e != nil {
		r.Clipboard = "not tested: native pasteboard unavailable"
		return nil
	}
	old, e := readPB(desktop.MaxClipboardBytes)
	if e != nil {
		r.Clipboard = "skipped: " + e.Error()
		return nil
	}
	a, b := clipboardFixture(1), clipboardFixture(2)
	count, e := writePB([][]pasteboardFormat{{{"public.utf8-plain-text", []byte(a.Text)}, {"public.png", a.PNG}}}, old.count)
	if e != nil {
		r.Clipboard = "skipped: safe temporary write unavailable"
		if count != 0 {
			_, _ = writePB(old.items, count)
		}
		return nil
	}
	defer func() {
		if _, e := writePB(old.items, count); e != nil {
			r.Clipboard += "; restore skipped: newer clipboard or restoration error"
			ret = errors.Join(ret, e)
		} else {
			r.Clipboard += "; original formats restored"
		}
	}()
	if e = waitClipboard(ctx, src, a); e != nil {
		r.Clipboard = "FAIL native read/watch"
		return e
	}
	if current, x := readFixturePB(a); x != nil || current != count {
		r.Clipboard = "skipped: clipboard changed by another application"
		return nil
	}
	if e = sink.SetClipboard(ctx, b); e != nil {
		r.Clipboard = "FAIL SDK write"
		return e
	}
	current, e := readFixturePB(b)
	if e != nil {
		r.Clipboard = "FAIL independent OS read"
		return e
	}
	count = current
	r.Clipboard = "PASS independent OS→SDK event→SDK write→OS exact Unicode and PNG"
	return nil
}
