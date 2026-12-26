//go:build js && wasm

package main

import (
	"context"
	"image"
	"syscall/js"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

type viewportFixture struct{ desktop.Desktop }

func (p viewportFixture) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	return p.Desktop, nil
}
func (viewportFixture) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true}, nil
}
func (viewportFixture) ListDisplays(context.Context) ([]desktop.Display, error) { return nil, nil }

func TestWASMPresentationControls(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	px, e := frame.New(80, 60, 0)
	check(e)
	src, e := memory.NewOwned(px)
	check(e)
	eng, e := engine.Open(ctx, viewportFixture{src}, desktop.Spec{})
	check(e)
	defer eng.Close()
	view := eng.AttachScaledViewport(false)
	defer view.Close()
	server, e := queue.New(64 << 10)
	check(e)
	cfg := native.ServerConfig{TrustedStream: true, AllowJPEG: true, Hybrid: &native.AdaptiveVideoPolicy{}, Pacing: &native.PacingPolicy{}}
	done := make(chan error, 1)
	go func() { done <- native.NewServer(view, cfg).ServeConn(ctx, server) }()
	defer func() { cancel(); server.Close(); <-done }()
	obj := js.Global().Get("Object").New()
	bindExtensionsNative(obj)
	id := obj.Call("createNativeExtendedClient", 64<<10, 4800, true, 8, 2, js.Global().Get("Array").New(), 0, 0, 8, 0)
	if id.Int() <= 0 {
		t.Fatal("could not create browser Session")
	}
	c, ok := nativeGet([]js.Value{id})
	if !ok {
		t.Fatal("missing browser Session")
	}
	defer func() { c.Close(); delete(handles, id.Int()) }()
	buf := make([]byte, 64<<10)
	pump := func() {
		t.Helper()
		if n := c.Drain(buf); n > 0 {
			m, e := server.Feed(buf[:n])
			check(e)
			if n != m {
				t.Fatal("short server feed")
			}
		}
		if n := server.Drain(buf); n > 0 {
			m, e := c.Feed(buf[:n])
			check(e)
			if n != m {
				t.Fatal("short browser feed")
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	features := native.FeatureOutputSize | native.FeaturePictureLatency
	for !native.Features(obj.Call("desktopCapabilities", id).Float()).Has(features) {
		pump()
	}
	await := func(name string, reject bool, args ...any) {
		t.Helper()
		result := make(chan bool, 1)
		yes := js.FuncOf(func(js.Value, []js.Value) any { result <- false; return nil })
		defer yes.Release()
		no := js.FuncOf(func(js.Value, []js.Value) any { result <- true; return nil })
		defer no.Release()
		obj.Call(name, args...).Call("then", yes, no)
		for {
			select {
			case failed := <-result:
				if failed != reject {
					t.Fatalf("%s rejected=%t, want %t", name, failed, reject)
				}
				return
			default:
				pump()
			}
		}
	}
	read := func(want image.Point) {
		t.Helper()
		for {
			v, e := c.TakeVisual()
			if e == nil && v.Size() == want {
				if !v.Reset || v.Mode != native.VisualLossless {
					t.Fatal(v)
				}
				return
			}
			pump()
		}
	}
	read(image.Pt(80, 60))
	await("setOutputSize", false, id, 50, 0, 0)
	read(image.Pt(40, 30))
	await("setOutputSize", false, id, 100, 0, 0)
	read(image.Pt(80, 60))
	await("setOutputSize", true, id, 101, 0, 0)
	await("setPictureLatency", false, id, 120)
	await("setPictureLatency", true, id, 24)
	await("setPictureLatency", false, id, 0)
}
