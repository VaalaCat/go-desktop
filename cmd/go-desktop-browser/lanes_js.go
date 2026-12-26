//go:build js && wasm

package main

import (
	"errors"
	"io"
	"runtime"
	"syscall/js"

	native "github.com/VaalaCat/go-desktop/protocol/session/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

func bindNativeLanes(obj js.Value) {
	bind(obj, "createNativeLaneServer", 8, func(a []js.Value) any {
		opt, ok := optionsNative(a[5])
		if !ok || a[4].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		for _, i := range []int{0, 1, 2, 3, 6, 7} {
			if !number(a[i]) {
				return 0
			}
		}
		opt.PictureCapacity, opt.PreviewCapacity = a[6].Int(), a[7].Int()
		return createNative(native.NewServer(a[0].Int(), a[1].Int(), a[2].Int(), a[3].Int(), a[4].Bool(), opt))
	})
	bind(obj, "nativeLaneState", 2, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || !number(a[1]) || a[1].Int() > 2 {
			return nil
		}
		q, on := s.LaneState(native.Lane(a[1].Int()))
		if !on {
			return nil
		}
		return map[string]any{"inputFree": q.InputFree, "outputReady": q.OutputReady, "inputEnded": q.InputEnded, "closed": q.Closed}
	})
	bind(obj, "feedNativeLane", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		h, valid := get(a)
		if !ok || !valid || !number(a[1]) || a[1].Int() > 2 || !typed(a[2]) {
			return -1
		}
		l := native.Lane(a[1].Int())
		n := a[2].Get("byteLength").Int()
		if l == native.Preview && (n == 0 || n > queue.MaxDatagramSize) {
			return -1
		}
		n = min(n, queue.MaxCapacity)
		buf := h.space(n)
		got := js.CopyBytesToGo(buf, a[2])
		n, e := s.FeedLane(l, buf[:got])
		runtime.Gosched()
		if e != nil && !errors.Is(e, queue.ErrFull) {
			return -1
		}
		return n
	})
	bind(obj, "drainNativeLane", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		h, valid := get(a)
		if !ok || !valid || !number(a[1]) || a[1].Int() > 2 || !typed(a[2]) {
			return -1
		}
		buf := h.space(min(a[2].Get("byteLength").Int(), queue.MaxCapacity))
		n, e := s.DrainLane(native.Lane(a[1].Int()), buf)
		if errors.Is(e, io.ErrShortBuffer) {
			return -2
		}
		if e != nil {
			return -1
		}
		js.CopyBytesToJS(a[2], buf[:n])
		runtime.Gosched()
		return n
	})
	bind(obj, "endNativeLane", 2, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || !number(a[1]) || a[1].Int() > 2 {
			return -1
		}
		if e := s.EndLane(native.Lane(a[1].Int())); e != nil {
			return -1
		}
		runtime.Gosched()
		return 0
	})
}
