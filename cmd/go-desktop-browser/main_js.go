//go:build js && wasm

// Browser bindings use JS typed arrays. Transport and canvas belong to the JS host.
package main

import (
	"errors"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/host"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/queue"
	"image"
	"math"
	"runtime"
	"syscall/js"
)

type browserSession interface {
	OnChange(func())
	Close()
	Feed([]byte) (int, error)
	Drain([]byte) int
	EndInput()
	State() (host.Status, queue.State, error)
	FrameInfo() host.FrameInfo
	CopyFrame([]byte) (host.FrameInfo, error)
	PublishFrame([]byte, int, int) error
	SendInput(desktop.Event) error
	NextInput() (desktop.Event, bool)
	Cursor() (desktop.Cursor, bool)
	Clipboard() (desktop.ClipboardSnapshot, bool)
	PublishCursor([]byte, int, int, int, int, int, int, bool) error
	PublishClipboard(string) error
}
type handle struct {
	s                browserSession
	buf              []byte
	onChangeRevision uint64
}

var handles = map[int]*handle{}
var next = 1
var funcs []js.Func

func get(args []js.Value) (*handle, bool) {
	if len(args) == 0 || !number(args[0]) {
		return nil, false
	}
	h := handles[args[0].Int()]
	return h, h != nil
}
func bind(obj js.Value, name string, n int, fn func([]js.Value) any) {
	f := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if n >= 0 && len(args) != n {
			return -1
		}
		return fn(args)
	})
	funcs = append(funcs, f)
	obj.Set(name, f)
}
func create(s browserSession, e error) int {
	if e != nil {
		return 0
	}
	if len(handles) >= 8 {
		if s != nil {
			s.Close()
		}
		return 0
	}
	n := next
	next++
	handles[n] = &handle{s: s}
	return n
}
func (h *handle) space(n int) []byte {
	if cap(h.buf) < n {
		h.buf = make([]byte, n)
	}
	return h.buf[:n]
}
func typed(a js.Value) bool {
	return a.Type() == js.TypeObject && a.InstanceOf(js.Global().Get("Uint8Array"))
}
func number(a js.Value) bool {
	if a.Type() != js.TypeNumber {
		return false
	}
	v := a.Float()
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v == math.Trunc(v) && v >= 0 && v <= math.MaxInt32
}
func inputResult(err error) int {
	if errors.Is(err, queue.ErrFull) {
		return -3
	}
	return -2
}
func hostError(err error) any {
	if err == nil {
		return nil
	}
	details := native.DescribeError(err)
	return map[string]any{"code": details.Code, "message": details.Message}
}

func jsError(err error) js.Value {
	details := native.DescribeError(err)
	value := js.Global().Get("Error").New(details.Message)
	value.Set("code", details.Code)
	return value
}

// reportOnChangeError 将回调抛出的值交给宿主控制台。
func reportOnChangeError(thrown js.Value) {
	// 宿主也可以覆盖 console.error。
	defer func() { _ = recover() }()
	js.Global().Get("console").Call("error", "GoDesktop: onChange callback threw", thrown)
}

func main() {
	obj := js.Global().Get("Object").New()
	obj.Set("abiVersion", 1)
	bind(obj, "createClient", 3, func(a []js.Value) any {
		if !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		return create(host.NewClient(a[0].Int(), a[1].Int(), a[2].Bool()))
	})
	bind(obj, "createServer", 5, func(a []js.Value) any {
		for _, v := range a[:4] {
			if !number(v) {
				return 0
			}
		}
		if a[4].Type() != js.TypeBoolean || len(handles) >= 8 {
			return 0
		}
		return create(host.NewServer(a[0].Int(), a[1].Int(), a[2].Int(), a[3].Int(), a[4].Bool()))
	})
	bind(obj, "close", 1, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return -1
		}
		h.s.Close()
		delete(handles, a[0].Int())
		return 0
	})
	bind(obj, "onChange", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return -1
		}
		fn := a[1]
		switch fn.Type() {
		case js.TypeNull, js.TypeUndefined:
			h.onChangeRevision++
			h.s.OnChange(nil)
		case js.TypeFunction:
			h.onChangeRevision++
			revision := h.onChangeRevision
			h.s.OnChange(func() {
				defer func() {
					failure := recover()
					if failure == nil {
						return
					}
					err, ok := failure.(js.Error)
					if !ok {
						panic(failure)
					}
					// 回调可以重入 onChange；只注销本次抛错的注册。
					if h.onChangeRevision == revision {
						h.s.OnChange(nil)
					}
					reportOnChangeError(err.Value)
				}()
				fn.Invoke()
			})
		default:
			return -1
		}
		return 0
	})
	bind(obj, "status", 1, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return nil
		}
		st, q, e := h.s.State()
		return map[string]any{"status": int(st), "inputFree": q.InputFree, "outputReady": q.OutputReady, "error": hostError(e)}
	})
	bind(obj, "feed", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[1]) {
			return -1
		}
		n := min(a[1].Get("byteLength").Int(), queue.MaxCapacity)
		buf := h.space(n)
		got := js.CopyBytesToGo(buf, a[1])
		n, e := h.s.Feed(buf[:got])
		if e != nil && !errors.Is(e, queue.ErrFull) {
			return -1
		}
		runtime.Gosched()
		return n
	})
	bind(obj, "drain", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[1]) {
			return -1
		}
		n := min(a[1].Get("byteLength").Int(), queue.MaxCapacity)
		buf := h.space(n)
		n = h.s.Drain(buf)
		js.CopyBytesToJS(a[1], buf[:n])
		runtime.Gosched()
		return n
	})
	bind(obj, "frameInfo", 1, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return nil
		}
		f := h.s.FrameInfo()
		return map[string]any{"width": f.Width, "height": f.Height, "stride": f.Stride, "sequence": float64(f.Sequence), "encoding": f.Encoding}
	})
	bind(obj, "copyFrame", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[1]) {
			return -1
		}
		n := a[1].Get("byteLength").Int()
		if n > 64<<20 {
			return -1
		}
		buf := h.space(n)
		f, e := h.s.CopyFrame(buf)
		if e != nil {
			return -2
		}
		return js.CopyBytesToJS(a[1], buf[:f.Stride*f.Height])
	})
	bind(obj, "copyFrameSnapshot", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[1]) {
			return nil
		}
		n := a[1].Get("byteLength").Int()
		if n > 64<<20 {
			return nil
		}
		b := h.space(n)
		f, err := h.s.CopyFrame(b)
		count := -2
		if err == nil {
			count = js.CopyBytesToJS(a[1], b[:f.Stride*f.Height])
		}
		return map[string]any{"bytes": count, "width": f.Width, "height": f.Height, "stride": f.Stride, "sequence": float64(f.Sequence)}
	})

	bindFrameDelta(obj)

	bind(obj, "publishFrame", 4, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !typed(a[1]) || !number(a[2]) || !number(a[3]) {
			return -1
		}
		n := a[1].Get("byteLength").Int()
		if n > 64<<20 {
			return -1
		}
		buf := h.space(n)
		js.CopyBytesToGo(buf, a[1])
		if e := h.s.PublishFrame(buf, a[2].Int(), a[3].Int()); e != nil {
			return -2
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "sendKey", 3, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !number(a[1]) || a[2].Type() != js.TypeBoolean {
			return -1
		}
		if e := h.s.SendInput(host.Key(uint32(a[1].Int()), a[2].Bool())); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "sendPointer", 6, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || !number(a[1]) || !number(a[2]) || !number(a[3]) || a[3].Int() > 255 || !number(a[4]) || !number(a[5]) || a[4].Int() > 65535 || a[5].Int() > 65535 {
			return -1
		}
		event := host.Pointer(a[1].Int(), a[2].Int(), uint8(a[3].Int()))
		event.FrameSize = image.Pt(a[4].Int(), a[5].Int())
		if e := h.s.SendInput(event); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "endInput", 1, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return -1
		}
		h.s.EndInput()
		return 0
	})
	bind(obj, "sendClipboard", 2, func(a []js.Value) any {
		h, ok := get(a)
		if !ok || a[1].Type() != js.TypeString {
			return -1
		}
		if e := h.s.SendInput(desktop.Event{Kind: desktop.Clipboard, Text: a[1].String()}); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "nextInput", 1, func(a []js.Value) any {
		h, ok := get(a)
		if !ok {
			return nil
		}
		e, ok := h.s.NextInput()
		if !ok {
			return nil
		}
		out := map[string]any{"kind": int(e.Kind), "keysym": float64(e.Keysym), "down": e.Down, "x": e.Position.X, "y": e.Position.Y, "buttons": int(e.Buttons), "text": e.Text}
		if e.Kind == desktop.Scroll {
			out["unit"] = int(e.ScrollUnit)
			out["dx"] = int(e.ScrollX)
			out["dy"] = int(e.ScrollY)
			out["end"] = e.ScrollEnd
			out["frameWidth"] = e.FrameSize.X
			out["frameHeight"] = e.FrameSize.Y
		}
		if n, ok := h.s.(*nativeBrowserSession); ok && len(n.inputPNG) > 0 {
			out["png"] = jsBytes(n.inputPNG)
		}
		return out
	})
	bindMetadata(obj)
	bindNative(obj)
	js.Global().Set("GoDesktop", obj)
	if ready := js.Global().Get("__goDesktopReady"); ready.Type() == js.TypeFunction {
		ready.Invoke()
	}
	select {}
}
