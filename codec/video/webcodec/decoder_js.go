//go:build js && wasm

package webcodec

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"sync"
	"syscall/js"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// reserved includes submitted AUs, queued pictures, and live consumer leases.
// A decoder that emits more frames than reserved fails closed, never drops a
// frame silently. Flush makes reservations for non-display AUs available.
type decoder struct {
	mu                       sync.Mutex
	config                   video.DecoderConfig
	configuration            map[string]any
	obj                      js.Value
	onOutput, onError        js.Func
	hasCallbacks             bool
	needKey, flushed, closed bool
	pending, live            int
	queue                    []*video.Picture
	failure                  error
	setup                    []byte
}

func (d *decoder) create() error {
	d.onOutput = js.FuncOf(func(_ js.Value, a []js.Value) any {
		if len(a) == 1 {
			d.output(a[0])
		}
		return nil
	})
	d.onError = js.FuncOf(func(_ js.Value, a []js.Value) any {
		d.mu.Lock()
		defer d.mu.Unlock()
		if len(a) > 0 && !d.closed {
			d.failure = fmt.Errorf("webcodec decoder: %s", a[0].String())
		}
		return nil
	})
	d.hasCallbacks = true
	if err := jsTry(func() {
		d.obj = js.Global().Get("VideoDecoder").New(map[string]any{"output": d.onOutput, "error": d.onError})
		d.obj.Call("configure", d.configuration)
	}); err != nil {
		d.destroy()
		return err
	}
	return nil
}
func (d *decoder) destroy() {
	jsClose(d.obj)
	if d.hasCallbacks {
		d.onOutput.Release()
		d.onError.Release()
		d.hasCallbacks = false
	}
	d.obj = js.Undefined()
}
func (d *decoder) release() { d.mu.Lock(); d.live--; d.mu.Unlock() }

func readBGRA(v js.Value, size image.Point, max int) (b *frame.Buffer, err error) {
	b, err = frame.New(size.X, size.Y, max)
	if err != nil {
		return nil, err
	}
	err = jsTry(func() {
		var canvas js.Value
		if hasJS("OffscreenCanvas") {
			canvas = js.Global().Get("OffscreenCanvas").New(size.X, size.Y)
		} else {
			canvas = js.Global().Get("document").Call("createElement", "canvas")
			canvas.Set("width", size.X)
			canvas.Set("height", size.Y)
		}
		c := canvas.Call("getContext", "2d", map[string]any{"willReadFrequently": true, "alpha": false})
		c.Call("drawImage", v, 0, 0, size.X, size.Y)
		rgba := c.Call("getImageData", 0, 0, size.X, size.Y).Get("data")
		// Uint8ClampedArray accepted by syscall/js copy.
		if n := js.CopyBytesToGo(b.Pix, rgba); n != len(b.Pix) {
			panic("short canvas readback")
		}
		for i := 0; i < len(b.Pix); i += 4 {
			b.Pix[i], b.Pix[i+2], b.Pix[i+3] = b.Pix[i+2], b.Pix[i], 255
		}
	})
	if err != nil {
		return nil, err
	}
	return b, nil
}
func (d *decoder) output(v js.Value) {
	d.mu.Lock()
	if d.closed || d.failure != nil {
		d.mu.Unlock()
		jsClose(v)
		return
	}
	if d.pending == 0 || d.live >= d.config.MaxPictures {
		d.failure = fmt.Errorf("webcodec: decoder output exceeds bounded reservations")
		d.mu.Unlock()
		jsClose(v)
		return
	}
	d.pending--
	d.live++
	d.mu.Unlock()
	var size, coded image.Point
	var stamp int64
	var readErr error
	e := jsTry(func() {
		size = image.Pt(v.Get("displayWidth").Int(), v.Get("displayHeight").Int())
		coded = image.Pt(v.Get("codedWidth").Int(), v.Get("codedHeight").Int())
		stamp, readErr = ticks(v.Get("timestamp").Float(), d.config.TimeScale)
	})
	if e == nil {
		e = readErr
	}
	if e == nil && (coded.X <= 0 || coded.Y <= 0 || coded.X > 65535 || coded.Y > 65535 || int64(coded.X)*int64(coded.Y) > int64(d.config.MaxPixels) || size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > int64(d.config.MaxPixels) || d.config.Size != (image.Point{}) && size != d.config.Size) {
		e = fmt.Errorf("webcodec: decoded geometry outside negotiated bounds")
	}
	var pic *video.Picture
	if e == nil && d.config.Native {
		var surface *frame.Surface
		surface, e = frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceWebVideoFrame, Format: frame.SurfaceOpaque, Size: size}, v, nil, func() { jsClose(v); d.release() })
		if e == nil {
			pic, e = video.NewSurface(surface, stamp, d.config.TimeScale, func() {})
			if e != nil {
				_ = surface.Close()
				d.setFailure(e)
				return
			}
		}
	} else if e == nil {
		var buf *frame.Buffer
		buf, e = readBGRA(v, size, d.config.MaxPixels)
		if e == nil {
			pic, e = video.NewPixels(buf, stamp, d.config.TimeScale, d.release)
		}
		if e == nil {
			jsClose(v)
		}
	}
	if e != nil {
		jsClose(v)
		d.release()
		d.setFailure(e)
		return
	}
	d.mu.Lock()
	if d.closed || d.failure != nil {
		d.mu.Unlock()
		pic.Close()
		return
	}
	d.queue = append(d.queue, pic)
	d.mu.Unlock()
}
func (d *decoder) setFailure(e error) {
	d.mu.Lock()
	if d.failure == nil {
		d.failure = e
	}
	d.mu.Unlock()
}
func (d *decoder) discard() {
	d.mu.Lock()
	old := d.queue
	d.queue = nil
	d.pending = 0
	d.mu.Unlock()
	for _, p := range old {
		p.Close()
	}
}
func (d *decoder) status() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return video.ErrClosed
	}
	return d.failure
}
func (d *decoder) Send(ctx context.Context, s media.Sample) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := d.status(); e != nil {
		return e
	}
	if d.flushed {
		return video.ErrClosed
	}
	if e := s.Validate(d.config.MaxSampleBytes); e != nil {
		return e
	}
	if s.Codec != d.config.Codec || s.TimeScale != d.config.TimeScale {
		return fmt.Errorf("webcodec: track mismatch")
	}
	if s.Configuration {
		if e := validateConfiguration(s.Codec, s.Data); e != nil {
			return e
		}
	}
	if !s.Configuration && (s.Codec == media.H264 || s.Codec == media.H265) && !annexB(s.Data) {
		return fmt.Errorf("webcodec: expected Annex-B access unit")
	}
	if !s.Configuration && (!s.Keyframe && d.needKey && !s.Discontinuity) {
		return video.ErrNeedKeyframe
	}
	var stamp float64
	if !s.Configuration {
		var e error
		stamp, e = micros(s.PTS, s.TimeScale)
		if e != nil {
			return e
		}
	}
	if s.Discontinuity {
		if !s.Configuration {
			d.mu.Lock()
			full := d.live-len(d.queue) >= d.config.MaxPictures
			d.mu.Unlock()
			if full {
				return video.ErrAgain
			}
		}
		d.destroy()
		d.discard()
		d.needKey = true
		if e := d.create(); e != nil {
			d.setFailure(e)
			return e
		}
	}
	if !s.Configuration && !s.Keyframe && d.needKey {
		return video.ErrNeedKeyframe
	}
	if s.Configuration {
		if !bytes.Equal(d.setup, s.Data) {
			d.setup = append(d.setup[:0], s.Data...)
			d.needKey = true
		}
		return nil
	}
	d.mu.Lock()
	if d.live+d.pending >= d.config.MaxPictures {
		d.mu.Unlock()
		return video.ErrAgain
	}
	d.pending++
	d.mu.Unlock()
	data := s.Data
	if s.Keyframe && len(d.setup) > 0 {
		var er error
		data, er = injectConfig(s.Codec, d.setup, data, d.config.MaxSampleBytes)
		if er != nil {
			d.mu.Lock()
			d.pending--
			d.mu.Unlock()
			return er
		}
	}
	e := jsTry(func() {
		typ := "delta"
		if s.Keyframe {
			typ = "key"
		}
		chunk := js.Global().Get("EncodedVideoChunk").New(map[string]any{"type": typ, "timestamp": stamp, "data": jsBytes(data)})
		d.obj.Call("decode", chunk)
	})
	if e != nil {
		d.mu.Lock()
		d.pending--
		d.failure = e
		d.mu.Unlock()
		return e
	}
	d.needKey = false
	return nil
}
func (d *decoder) Receive(ctx context.Context) (*video.Picture, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, video.ErrClosed
	}
	if d.failure != nil {
		return nil, d.failure
	}
	if len(d.queue) > 0 {
		p := d.queue[0]
		d.queue[0] = nil
		d.queue = d.queue[1:]
		return p, nil
	}
	if d.flushed {
		return nil, io.EOF
	}
	return nil, video.ErrAgain
}
func (d *decoder) Flush(ctx context.Context) error {
	if e := d.status(); e != nil {
		return e
	}
	if d.flushed {
		return nil
	}
	var p js.Value
	if e := jsTry(func() { p = d.obj.Call("flush") }); e != nil {
		d.setFailure(e)
		return e
	}
	if _, e := await(ctx, p); e != nil {
		d.setFailure(e)
		d.destroy()
		d.discard()
		return e
	}
	d.mu.Lock()
	d.flushed = true
	d.pending = 0
	e := d.failure
	d.mu.Unlock()
	return e
}
func (d *decoder) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	d.mu.Unlock()
	d.destroy()
	d.discard()
	return nil
}
