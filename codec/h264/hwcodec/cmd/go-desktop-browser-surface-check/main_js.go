//go:build js && wasm

// This diagnostic accepts a public synthetic H264 fixture supplied by the
// embedding page. It proves native VideoFrame lifetime and rendering, not
// that the browser actually chose a physical hardware decoder.
package main

import (
	"context"
	"fmt"
	"image"
	"syscall/js"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/frame"
)

func main() {
	doc := js.Global().Get("document")
	status := doc.Call("getElementById", "status")
	status.Set("textContent", "Running WebCodecs native-surface test...")
	if err := run(); err != nil {
		status.Set("textContent", "FAIL: "+err.Error())
		status.Set("className", "fail")
		return
	}
	status.Set("textContent", "PASS — browser-owned VideoFrame retained after decoder close and drawn directly")
	status.Set("className", "pass")
}
func run() error {
	g := js.Global()
	fixture := g.Get("fixture")
	if fixture.IsUndefined() || fixture.Length() == 0 {
		return fmt.Errorf("fixture missing")
	}
	data := make([]byte, fixture.Length())
	js.CopyBytesToGo(data, fixture)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, e := hwcodec.BrowserSurfaceDecoder(ctx, image.Pt(320, 180), true)
	if e != nil {
		return e
	}
	f, e := d.DecodeSurface(ctx, data)
	if e != nil {
		d.Close()
		return e
	}
	defer f.Close()
	if e = d.Close(); e != nil {
		return e
	}
	return f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
		if desc.Kind != frame.SurfaceWebVideoFrame || desc.Size != image.Pt(320, 180) {
			return fmt.Errorf("unexpected native descriptor %+v", desc)
		}
		doc := g.Get("document")
		canvas := doc.Call("getElementById", "picture")
		canvas.Set("width", 320)
		canvas.Set("height", 180)
		c := canvas.Call("getContext", "2d")
		c.Call("drawImage", h.(js.Value), 0, 0)
		// Test-only pixel verification, never used in decoder implementation.
		p := c.Call("getImageData", 0, 0, 320, 180).Get("data")
		different := false
		for i := 4; i < 320*180*4; i += 4 {
			if p.Index(i).Int() != p.Index(0).Int() || p.Index(i+1).Int() != p.Index(1).Int() || p.Index(i+2).Int() != p.Index(2).Int() {
				different = true
				break
			}
		}
		if !different || p.Index(3).Int() != 255 {
			return fmt.Errorf("flat or missing picture")
		}
		doc.Call("getElementById", "details").Set("textContent", fmt.Sprintf("%s • %dx%d • sequence %d • test-only canvas pixel validation passed", desc.Kind, desc.Size.X, desc.Size.Y, f.Sequence))
		return nil
	})
}
