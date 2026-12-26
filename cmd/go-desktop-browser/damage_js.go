//go:build js && wasm

package main

import (
	"errors"
	"io"
	"math"
	"syscall/js"

	"github.com/VaalaCat/go-desktop/frame"
)

type frameDeltaSession interface {
	CopyFrameDelta(after uint64, dst []byte) (frame.PixelDelta, error)
}

func bindFrameDelta(obj js.Value) {
	bind(obj, "copyFrameDelta", 3, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[2]) || a[1].Type() != js.TypeNumber {
			return nil
		}
		seq := a[1].Float()
		if seq < 0 || seq > (1<<53)-1 || math.IsNaN(seq) || math.Trunc(seq) != seq {
			return nil
		}
		s, ok := h.s.(frameDeltaSession)
		if !ok {
			return nil
		}
		n := a[2].Get("byteLength").Int()
		if n > 64<<20 {
			return nil
		}
		buf := h.space(n)
		d, err := s.CopyFrameDelta(uint64(seq), buf)
		count := -2
		if err == nil {
			count = js.CopyBytesToJS(a[2], buf[:d.Bytes])
		} else if !errors.Is(err, io.ErrShortBuffer) {
			return nil
		}
		rects := make([]any, 0, len(d.Rectangles))
		for _, r := range d.Rectangles {
			rects = append(rects, map[string]any{"x": r.Min.X, "y": r.Min.Y, "width": r.Dx(), "height": r.Dy()})
		}
		return map[string]any{"width": d.Width, "height": d.Height, "sequence": float64(d.Sequence), "base": float64(d.Base), "full": d.Full, "rects": rects, "bytes": count, "requiredBytes": d.Bytes}
	})
}
