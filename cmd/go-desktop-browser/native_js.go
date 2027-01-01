//go:build js && wasm

package main

import (
	"image"
	"runtime"
	"syscall/js"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/host"
	native "github.com/VaalaCat/go-desktop/protocol/session/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

type nativeBrowserSession struct {
	*native.Session
	inputPNG             []byte
	displayOperationDone <-chan struct{}
}

func (s *nativeBrowserSession) State() (host.Status, queue.State, error) {
	v, q, e := s.Session.State()
	return host.Status(v), q, e
}
func (s *nativeBrowserSession) FrameInfo() host.FrameInfo {
	f := s.Session.FrameInfo()
	return host.FrameInfo{Width: f.Width, Height: f.Height, Stride: f.Stride, Sequence: f.Sequence}
}
func (s *nativeBrowserSession) CopyFrame(b []byte) (host.FrameInfo, error) {
	v, e := s.Session.CopyFrame(b)
	return host.FrameInfo{Width: v.Width, Height: v.Height, Stride: v.Stride, Sequence: v.Sequence}, e
}
func (s *nativeBrowserSession) NextInput() (desktop.Event, bool) {
	e, ok := s.Session.NextInput()
	if ok {
		s.inputPNG = e.PNG
	}
	return e.Event, ok
}
func createNative(s *native.Session, e error) int {
	if e != nil || s == nil {
		return 0
	}
	return create(&nativeBrowserSession{Session: s}, nil)
}
func optionsNative(v js.Value) (native.Options, bool) {
	if !number(v) || v.Int() > 511 {
		return native.Options{}, false
	}
	b := v.Int()
	return native.Options{Cursor: b&1 != 0, Clipboard: b&2 != 0, Input: b&4 != 0, AllowJPEG: b&8 != 0, Displays: b&16 != 0, Resize: b&32 != 0, ScrollUnits: desktop.ScrollUnit(b >> 6 & 3), RasterAfterVideo: b&256 != 0}, true
}
func nativeGet(a []js.Value) (*nativeBrowserSession, bool) {
	h, ok := get(a)
	if !ok {
		return nil, false
	}
	s, ok := h.s.(*nativeBrowserSession)
	return s, ok
}
func jsBytes(p []byte) js.Value {
	out := js.Global().Get("Uint8Array").New(len(p))
	js.CopyBytesToJS(out, p)
	return out
}
func clipboardNative(a []js.Value) (desktop.ClipboardContent, bool) {
	if a[1].Type() != js.TypeString || !typed(a[2]) {
		return desktop.ClipboardContent{}, false
	}
	n := a[2].Get("byteLength").Int()
	if n < 0 || n > desktop.MaxClipboardBytes {
		return desktop.ClipboardContent{}, false
	}
	t := a[1].String()
	if len(t) > desktop.MaxClipboardBytes-n {
		return desktop.ClipboardContent{}, false
	}
	p := make([]byte, n)
	js.CopyBytesToGo(p, a[2])
	return desktop.ClipboardContent{Text: t, PNG: p}, true
}
func bindNative(obj js.Value) {
	bind(obj, "sendScroll", 9, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || !number(a[1]) || !number(a[2]) || !number(a[3]) || !number(a[6]) || !number(a[7]) || a[8].Type() != js.TypeBoolean {
			return -1
		}
		for _, v := range a[4:6] {
			if v.Type() != js.TypeNumber || v.Float() < -32767 || v.Float() > 32767 || v.Float() != float64(v.Int()) {
				return -1
			}
		}
		if a[1].Int() > 65535 || a[2].Int() > 65535 || a[3].Int() > 2 || a[6].Int() > 65535 || a[7].Int() > 65535 {
			return -1
		}
		e := desktop.ScrollEvent(image.Pt(a[1].Int(), a[2].Int()), desktop.ScrollUnit(a[3].Int()), int32(a[4].Int()), int32(a[5].Int()))
		e.FrameSize = image.Pt(a[6].Int(), a[7].Int())
		e.ScrollEnd = a[8].Bool()
		if err := s.SendInput(e); err != nil {
			return inputResult(err)
		}
		runtime.Gosched()
		return 0
	})

	bindExtensionsNative(obj)
	bindDigitizerNative(obj)
	bindModernNative(obj)
	bindNativeLanes(obj)
	bind(obj, "createNativeClient", -1, func(a []js.Value) any {
		depth, ok := initialColorDepth(a, 4)
		if !ok {
			return 0
		}
		opt, ok := optionsNative(a[3])
		if !ok || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		opt.InitialColorDepth = depth
		return createNative(native.NewClient(a[0].Int(), a[1].Int(), a[2].Bool(), opt))
	})
	bind(obj, "createNativeVideoClient", 4, func(a []js.Value) any {
		opt, ok := optionsNative(a[3])
		if !ok || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		return createNative(native.NewVideoClient(a[0].Int(), a[1].Int(), a[2].Bool(), opt))
	})
	bind(obj, "createNativeHybridClient", 4, func(a []js.Value) any {
		opt, ok := optionsNative(a[3])
		if !ok || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		return createNative(native.NewHybridClient(a[0].Int(), a[1].Int(), a[2].Bool(), opt))
	})
	bind(obj, "createNativeRegionClient", 4, func(a []js.Value) any {
		opt, ok := optionsNative(a[3])
		if !ok || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		return createNative(native.NewRegionClient(a[0].Int(), a[1].Int(), a[2].Bool(), opt))
	})
	bind(obj, "createNativeServer", 6, func(a []js.Value) any {
		opt, ok := optionsNative(a[5])
		if !ok || a[4].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		for _, v := range a[:4] {
			if !number(v) {
				return 0
			}
		}
		return createNative(native.NewServer(a[0].Int(), a[1].Int(), a[2].Int(), a[3].Int(), a[4].Bool(), opt))
	})
	bind(obj, "sendPhysicalKey", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || !number(a[1]) || a[1].Int() > 65535 || a[2].Type() != js.TypeBoolean {
			return -1
		}
		if e := s.SendPhysicalKey(desktop.KeyUsage(a[1].Int()), a[2].Bool()); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "typeText", 2, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || a[1].Type() != js.TypeString {
			return -1
		}
		if e := s.SendText(a[1].String()); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "sendClipboardContent", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		v, valid := clipboardNative(a)
		if !ok || !valid {
			return -1
		}
		if e := s.SendClipboard(v); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "setClipboardContent", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		v, valid := clipboardNative(a)
		if !ok || !valid {
			return js.Global().Get("Promise").Call("reject", jsError(desktop.ErrInvalidClipboard))
		}
		executor := js.FuncOf(func(_ js.Value, args []js.Value) any {
			go func(resolve, reject js.Value) {
				if err := s.SetClipboard(v); err != nil {
					reject.Invoke(jsError(err))
					return
				}
				resolve.Invoke()
			}(args[0], args[1])
			return nil
		})
		defer executor.Release()
		return js.Global().Get("Promise").New(executor)
	})
	bind(obj, "publishClipboardContent", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		v, valid := clipboardNative(a)
		if !ok || !valid {
			return -1
		}
		if e := s.PublishClipboardContent(v); e != nil {
			return -2
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "nativeClipboardSnapshot", 1, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok {
			return nil
		}
		v, ok := s.Clipboard()
		if !ok {
			return nil
		}
		return map[string]any{"sequence": float64(v.Sequence), "text": v.Content.Text, "png": jsBytes(v.Content.PNG)}
	})
}
