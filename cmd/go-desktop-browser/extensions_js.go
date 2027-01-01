//go:build js && wasm

package main

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"runtime"
	"syscall/js"
	"time"

	godesktop "github.com/VaalaCat/go-desktop"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	host "github.com/VaalaCat/go-desktop/protocol/session/host"
)

func extensionOptions(opt host.Options, mask int) (host.Options, bool) {
	if mask < 0 || mask > 31 {
		return opt, false
	}
	opt.Files = mask&1 != 0
	opt.Semantic = mask&2 != 0
	opt.SemanticActions = mask&4 != 0
	opt.VirtualOutputs = mask&8 != 0
	opt.VirtualOutputManagement = mask&16 != 0
	return opt, true
}
func extensionMask(f native.Features) int {
	var v int
	if f.Has(native.FeatureFileClipboard) {
		v |= 1
	}
	if f.Has(native.FeatureSemantic) {
		v |= 2
	}
	if f.Has(native.FeatureSemanticActions) {
		v |= 4
	}
	if f.Has(native.FeatureVirtualOutputs) {
		v |= 8
	}
	if f.Has(native.FeatureVirtualOutputManagement) {
		v |= 16
	}
	if f.Has(native.FeatureTouch) {
		v |= 32
	}
	if f.Has(native.FeaturePen) {
		v |= 64
	}
	return v
}

// initialColorDepth reads the optional final argument shared by native constructors.
func initialColorDepth(a []js.Value, trailing int) (frame.ColorDepth, bool) {
	switch len(a) {
	case trailing:
		return 0, true
	case trailing + 1:
		if !number(a[trailing]) {
			return 0, false
		}
		return frame.ColorDepth(a[trailing].Int()), true
	default:
		return 0, false
	}
}

func createExtendedNative(a []js.Value, lanes bool) any {
	trailing := 10
	if lanes {
		trailing = 12
	}
	depth, ok := initialColorDepth(a, trailing)
	if !ok {
		return 0
	}
	a = a[:trailing]
	opt, ok := optionsNative(a[3])
	if !ok || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || !number(a[4]) || a[4].Int() > 3 || !number(a[6]) || !number(a[7]) || len(handles) >= 8 {
		return 0
	}
	opt, ok = extensionOptions(opt, a[6].Int())
	if !ok {
		return 0
	}
	opt.HandshakeTimeout = time.Duration(a[7].Int()) * time.Millisecond
	opt.InitialColorDepth = depth
	if !js.Global().Get("Array").Call("isArray", a[5]).Bool() {
		return 0
	}
	if a[5].Length() > 0 {
		opt.VideoCodecs, ok = codecsNative(a[5])
		if !ok {
			return 0
		}
	}
	if lanes {
		if !number(a[8]) || !number(a[9]) {
			return 0
		}
		for _, v := range a[10:12] {
			if !number(v) {
				return 0
			}
		}
		if a[10].Int() > 8 {
			return 0
		}
		opt.PictureCapacity, opt.PreviewCapacity = a[8].Int(), a[9].Int()
		opt.PictureWindow, opt.PictureBytesTarget = a[10].Int(), a[11].Int()
	}
	if !lanes {
		if !number(a[8]) || a[8].Int() > 8 || !number(a[9]) {
			return 0
		}
		opt.PictureWindow, opt.PictureBytesTarget = a[8].Int(), a[9].Int()
	}
	return createNative(host.NewExtendedClient(a[0].Int(), a[1].Int(), a[2].Bool(), host.VisualClientMode(a[4].Int()), opt))
}

func bindExtensionsNative(obj js.Value) {
	bind(obj, "createNativeExtendedClient", -1, func(a []js.Value) any { return createExtendedNative(a, false) })
	bind(obj, "createNativeLaneClient", -1, func(a []js.Value) any { return createExtendedNative(a, true) })
	bind(obj, "desktopCapabilities", 1, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok {
			return 0
		}
		return float64(s.Features())
	})
	bind(obj, "sessionVersion", 0, func([]js.Value) any { return int(native.Version) })
	bind(obj, "takeOperationError", 1, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok {
			return nil
		}
		return hostError(s.TakeOperationError())
	})
	bindDisplayOperations(obj)
	bind(obj, "nativeExtensionFeatures", 1, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok {
			return 0
		}
		return extensionMask(s.ExtensionFeatures())
	})
	bind(obj, "beginNativeExtension", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || a[1].Type() != js.TypeString || !typed(a[2]) {
			return -1
		}
		n := a[2].Get("byteLength").Int()
		if n < 0 || n > native.MaxFileChunk {
			return -1
		}
		q := a[1].String()
		if len(q) > native.MaxControlBytes {
			return -1
		}
		b := make([]byte, n)
		js.CopyBytesToGo(b, a[2])
		if e := s.BeginExtensionJSON([]byte(q), b); e != nil {
			return -2
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "takeNativeExtension", 1, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok {
			return nil
		}
		r, e := s.TakeExtension()
		if e != nil {
			return nil
		}
		return map[string]any{"metadata": string(r.Metadata), "data": jsBytes(r.Data)}
	})
}

var errDisplayArguments = fmt.Errorf("invalid desktop operation arguments: %w", godesktop.ErrInvalidInput)

// bindDisplayOperation returns before the RPC so JS can continue pumping bytes.
func bindDisplayOperation(obj js.Value, name string, n int, run func(*nativeBrowserSession, []js.Value) (any, error)) {
	bind(obj, name, -1, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || len(a) != n {
			return js.Global().Get("Promise").Call("reject", jsError(errDisplayArguments))
		}
		// Register the order in the JS callback, before either RPC goroutine
		// can run. A burst of output-size changes ends with the last call.
		previous := s.displayOperationDone
		done := make(chan struct{})
		s.displayOperationDone = done
		executor := js.FuncOf(func(_ js.Value, args []js.Value) any {
			resolve, reject := args[0], args[1]
			go func() {
				defer close(done)
				if previous != nil {
					<-previous
				}
				value, err := run(s, a)
				if err != nil {
					reject.Invoke(jsError(err))
					return
				}
				if value == nil {
					resolve.Invoke()
					return
				}
				resolve.Invoke(value)
			}()
			return nil
		})
		promise := js.Global().Get("Promise").New(executor)
		executor.Release()
		return promise
	})
}

func bindDisplayOperations(obj js.Value) {
	bindDisplayOperation(obj, "listDisplays", 1, func(s *nativeBrowserSession, _ []js.Value) (any, error) {
		displays, err := s.ListDisplays(context.Background())
		if err != nil {
			return nil, err
		}
		out := make([]any, len(displays))
		for i, d := range displays {
			out[i] = map[string]any{"ID": d.ID, "Name": d.Name}
		}
		return out, nil
	})
	bindDisplayOperation(obj, "displayModes", 2, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if a[1].Type() != js.TypeString {
			return nil, errDisplayArguments
		}
		modes, err := s.DisplayModes(context.Background(), a[1].String())
		if err != nil {
			return nil, err
		}
		out := make([]any, len(modes))
		for i, m := range modes {
			out[i] = map[string]any{"ID": m.ID, "PixelSize": map[string]any{"X": m.PixelSize.X, "Y": m.PixelSize.Y}, "Current": m.Current}
		}
		return out, nil
	})
	bindDisplayOperation(obj, "setDisplayMode", 3, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if a[1].Type() != js.TypeString || a[2].Type() != js.TypeString {
			return nil, errDisplayArguments
		}
		return nil, s.SetDisplayMode(context.Background(), a[1].String(), a[2].String())
	})
	bindDisplayOperation(obj, "switchDisplay", 2, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if a[1].Type() != js.TypeString {
			return nil, errDisplayArguments
		}
		return nil, s.SwitchDisplay(context.Background(), a[1].String())
	})
	bindDisplayOperation(obj, "resizeDesktop", 3, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if !number(a[1]) || !number(a[2]) {
			return nil, errDisplayArguments
		}
		return nil, s.ResizeDesktop(context.Background(), image.Pt(a[1].Int(), a[2].Int()))
	})
	bindDisplayOperation(obj, "setOutputSize", 4, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if !number(a[1]) || !number(a[2]) || !number(a[3]) {
			return nil, errDisplayArguments
		}
		return nil, s.SetOutputSize(context.Background(), a[1].Int(), image.Pt(a[2].Int(), a[3].Int()))
	})
	bindDisplayOperation(obj, "setColorDepth", 2, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if !number(a[1]) {
			return nil, errDisplayArguments
		}
		return nil, s.SetColorDepth(context.Background(), frame.ColorDepth(a[1].Int()))
	})
	bindDisplayOperation(obj, "setVisualPaused", 2, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if a[1].Type() != js.TypeBoolean {
			return nil, errDisplayArguments
		}
		id, err := s.SetVisualPaused(context.Background(), a[1].Bool())
		return float64(id), err
	})
	bindDisplayOperation(obj, "setPictureLatency", 2, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if !number(a[1]) {
			return nil, errDisplayArguments
		}
		return nil, s.SetPictureLatency(context.Background(), time.Duration(a[1].Int())*time.Millisecond)
	})
}
