//go:build js && wasm

package hwcodec

import (
	"context"
	"image"
	"syscall/js"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

// Real WebCodecs path: render the decoder's VideoFrame directly, never
// read a Go BGRA frame. The browser-only test allows a software decoder on
// a headless machine; no physical GPU assertion is made.
func TestBrowserNativeDraw(t *testing.T) {
	if js.Global().Get("VideoDecoder").IsUndefined() {
		t.Skip("requires browser WebCodecs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, e := BrowserSurfaceDecoder(ctx, image.Pt(320, 180), true)
	if e != nil {
		t.Fatal(e)
	}
	f, e := d.DecodeSurface(ctx, surfaceFixture)
	if e != nil {
		d.Close()
		t.Fatal(e)
	}
	defer f.Close()
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	if e = f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
		if desc.Kind != frame.SurfaceWebVideoFrame {
			t.Fatal(desc)
		}
		v := h.(js.Value)
		doc := js.Global().Get("document")
		canvas := doc.Call("createElement", "canvas")
		canvas.Set("width", 320)
		canvas.Set("height", 180)
		g := canvas.Call("getContext", "2d")
		g.Call("drawImage", v, 0, 0)
		// Readback only from the test canvas for pixel verification; not
		// from the production SurfaceDecoder.
		pix := g.Call("getImageData", 0, 0, 320, 180).Get("data")
		if pix.Get("length").Int() != 320*180*4 {
			t.Fatal("wrong canvas size")
		}
		different := false
		for i := 4; i < 320*180*4; i += 4 {
			if pix.Index(i).Int() != pix.Index(0).Int() || pix.Index(i+1).Int() != pix.Index(1).Int() || pix.Index(i+2).Int() != pix.Index(2).Int() {
				different = true
				break
			}
		}
		if !different || pix.Index(3).Int() != 255 {
			t.Fatal("decoded image is empty or flat")
		}
		t.Log("actual VideoFrame drawn without SDK readback")
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}
