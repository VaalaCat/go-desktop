//go:build js && wasm

package main

import (
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/host"
	"runtime"
	"syscall/js"
)

func metadataOptions(v js.Value) (host.MetadataOptions, bool) {
	if v.Type() == js.TypeObject && !v.IsNull() {
		var opt host.MetadataOptions
		for _, f := range []struct {
			name  string
			value *bool
		}{
			{"cursor", &opt.Cursor}, {"clipboard", &opt.Clipboard}, {"continuousUpdates", &opt.ContinuousUpdates}, {"allowJPEG", &opt.AllowJPEG},
		} {
			field := v.Get(f.name)
			if field.IsUndefined() {
				continue
			}
			if field.Type() != js.TypeBoolean {
				return host.MetadataOptions{}, false
			}
			*f.value = field.Bool()
		}
		q := v.Get("jpegQuality")
		if !q.IsUndefined() {
			if !number(q) || q.Int() > 100 {
				return host.MetadataOptions{}, false
			}
			opt.JPEGQuality = q.Int()
		}
		return opt, true
	}
	if !number(v) || v.Int() > 7 {
		return host.MetadataOptions{}, false
	}
	flags := v.Int()
	return host.MetadataOptions{Cursor: flags&1 != 0, Clipboard: flags&2 != 0, ContinuousUpdates: flags&4 != 0}, true
}
func cursorData(c desktop.Cursor, count int) map[string]any {
	w, h := 0, 0
	if c.Shape != nil {
		w, h = c.Shape.Bounds().Dx(), c.Shape.Bounds().Dy()
	}
	return map[string]any{"width": w, "height": h, "stride": w * 4, "x": c.Position.X, "y": c.Position.Y, "hotspotX": c.Hotspot.X, "hotspotY": c.Hotspot.Y, "visible": c.Visible, "shapeId": float64(c.ShapeID), "bytes": count}
}
func bindMetadata(obj js.Value) {
	bind(obj, "createClientWithOptions", 4, func(a []js.Value) any {
		opt, ok := metadataOptions(a[3])
		if !ok || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		return create(host.NewClientWithOptions(a[0].Int(), a[1].Int(), a[2].Bool(), opt))
	})
	// Explicit authenticated client; no None downgrade, no credential in URL.
	bind(obj, "createClientWithPassword", 4, func(a []js.Value) any {
		opt, ok := metadataOptions(a[3])
		if !ok || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeString || len(handles) >= 8 {
			return 0
		}
		return create(host.NewClientWithPassword(a[0].Int(), a[1].Int(), a[2].String(), opt))
	})
	bind(obj, "createServerWithOptions", 6, func(a []js.Value) any {
		opt, ok := metadataOptions(a[5])
		if !ok || a[4].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		for _, v := range a[:4] {
			if !number(v) {
				return 0
			}
		}
		return create(host.NewServerWithOptions(a[0].Int(), a[1].Int(), a[2].Int(), a[3].Int(), a[4].Bool(), opt))
	})
	bind(obj, "cursorInfo", 1, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return nil
		}
		c, ok := h.s.Cursor()
		if !ok {
			return nil
		}
		return cursorData(c, 0)
	})
	bind(obj, "copyCursorSnapshot", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[1]) {
			return nil
		}
		c, ok := h.s.Cursor()
		if !ok {
			return nil
		}
		if c.Shape == nil {
			return cursorData(c, 0)
		}
		w, height := c.Shape.Bounds().Dx(), c.Shape.Bounds().Dy()
		n := w * height * 4
		if a[1].Get("byteLength").Int() < n {
			return cursorData(c, -2)
		}
		b := h.space(n)
		for y := 0; y < height; y++ {
			copy(b[y*w*4:(y+1)*w*4], c.Shape.Pix[y*c.Shape.Stride:y*c.Shape.Stride+w*4])
		}
		return cursorData(c, js.CopyBytesToJS(a[1], b))
	})
	bind(obj, "publishCursor", 9, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[1]) || a[8].Type() != js.TypeBoolean {
			return -1
		}
		for _, v := range a[2:8] {
			if !number(v) {
				return -1
			}
		}
		n := a[1].Get("byteLength").Int()
		if n > desktop.MaxCursorDimension*desktop.MaxCursorDimension*4 {
			return -1
		}
		b := h.space(n)
		js.CopyBytesToGo(b, a[1])
		if e := h.s.PublishCursor(b, a[2].Int(), a[3].Int(), a[4].Int(), a[5].Int(), a[6].Int(), a[7].Int(), a[8].Bool()); e != nil {
			return -2
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "clipboardSnapshot", 1, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return nil
		}
		s, ok := h.s.Clipboard()
		if !ok {
			return nil
		}
		return map[string]any{"sequence": float64(s.Sequence), "text": s.Content.Text}
	})
	bind(obj, "publishClipboard", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || a[1].Type() != js.TypeString {
			return -1
		}
		if e := h.s.PublishClipboard(a[1].String()); e != nil {
			return -2
		}
		runtime.Gosched()
		return 0
	})
}
