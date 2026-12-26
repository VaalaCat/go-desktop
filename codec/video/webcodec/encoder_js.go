//go:build js && wasm

package webcodec

import (
	"context"
	"fmt"
	"io"
	"sync"
	"syscall/js"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

const encoderQueue = 8

type encoder struct {
	mu                sync.Mutex
	config            video.EncoderConfig
	obj               js.Value
	onOutput, onError js.Func
	hasCallbacks      bool
	closed, flushed   bool
	pending           int
	submitted         uint64
	queue             []media.Sample
	pixelScratch      []byte
	uploadBytes       js.Value
	failure           error
}

func (e *encoder) create(conf map[string]any) error {
	e.onOutput = js.FuncOf(func(_ js.Value, a []js.Value) any {
		if len(a) > 0 {
			e.output(a[0])
		}
		return nil
	})
	e.onError = js.FuncOf(func(_ js.Value, a []js.Value) any {
		e.mu.Lock()
		defer e.mu.Unlock()
		if len(a) > 0 && !e.closed {
			e.failure = fmt.Errorf("webcodec encoder: %s", a[0].String())
		}
		return nil
	})
	e.hasCallbacks = true
	if err := jsTry(func() {
		e.obj = js.Global().Get("VideoEncoder").New(map[string]any{"output": e.onOutput, "error": e.onError})
		e.obj.Call("configure", conf)
	}); err != nil {
		e.destroy()
		return err
	}
	return nil
}
func (e *encoder) destroy() {
	jsClose(e.obj)
	if e.hasCallbacks {
		e.onOutput.Release()
		e.onError.Release()
		e.hasCallbacks = false
	}
	e.obj = js.Undefined()
}
func (e *encoder) output(v js.Value) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failure != nil {
		return
	}
	if e.pending == 0 || len(e.queue) >= encoderQueue {
		e.failure = fmt.Errorf("webcodec: encoder output exceeds bounded reservations")
		return
	}
	e.pending--
	var sample media.Sample
	var failure error
	err := jsTry(func() {
		n := v.Get("byteLength").Int()
		if n < 1 || n > e.config.MaxSampleBytes {
			failure = fmt.Errorf("webcodec: encoded sample exceeds bound")
			return
		}
		pts, x := ticks(v.Get("timestamp").Float(), e.config.TimeScale)
		if x != nil {
			failure = x
			return
		}
		data := make([]byte, n)
		arr := js.Global().Get("Uint8Array").New(n)
		v.Call("copyTo", arr)
		if js.CopyBytesToGo(data, arr) != n {
			failure = fmt.Errorf("webcodec: short encoded sample")
			return
		}
		if (e.config.Codec == media.H264 || e.config.Codec == media.H265) && !annexB(data) {
			failure = fmt.Errorf("webcodec: browser did not produce Annex-B")
			return
		}
		typ := v.Get("type").String()
		if typ != "key" && typ != "delta" {
			failure = fmt.Errorf("webcodec: invalid encoded chunk type")
			return
		}
		sample = media.Sample{Codec: e.config.Codec, Data: data, PTS: pts, TimeScale: e.config.TimeScale, Keyframe: typ == "key"}
	})
	if err != nil {
		failure = err
	}
	if failure != nil {
		e.failure = failure
		return
	}
	e.queue = append(e.queue, sample)
}
func (e *encoder) status() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return video.ErrClosed
	}
	return e.failure
}
func (e *encoder) Send(ctx context.Context, in video.Input) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.status(); err != nil {
		return err
	}
	if e.flushed {
		return video.ErrClosed
	}
	if err := in.Validate(e.config); err != nil {
		return err
	}
	stamp, err := micros(in.PTS, in.TimeScale)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.pending+len(e.queue) >= encoderQueue {
		e.mu.Unlock()
		return video.ErrAgain
	}
	e.pending++
	e.mu.Unlock()
	key := in.ForceKeyframe || e.submitted%uint64(e.config.KeyframeInterval) == 0
	encode := func(v js.Value) error {
		return jsTry(func() {
			// A fresh lightweight VideoFrame wrapper sets the SDK timestamp without
			// pixel readback. Browser encode() retains/clones the frame internally.
			vf := js.Global().Get("VideoFrame").New(v, map[string]any{"timestamp": stamp})
			defer jsClose(vf)
			e.obj.Call("encode", vf, map[string]any{"keyFrame": key})
		})
	}
	if e.config.Native {
		err = in.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
			v, ok := h.(js.Value)
			if desc.Kind != frame.SurfaceWebVideoFrame || !ok {
				return video.ErrUnsupported
			}
			var valid bool
			if x := jsTry(func() {
				valid = v.InstanceOf(js.Global().Get("VideoFrame")) && v.Get("displayWidth").Int() == desc.Size.X && v.Get("displayHeight").Int() == desc.Size.Y
			}); x != nil {
				return x
			}
			if !valid {
				return video.ErrUnsupported
			}
			return encode(v)
		})
	} else {
		err = jsTry(func() {
			size := e.config.Size
			// The JavaScript TypedArray copy is synchronous, so a packed
			// Go frame needs no intermediate full-frame allocation/copy.
			// Custom-stride inputs reuse exact visible-row scratch.
			var pix []byte
			pix, e.pixelScratch = packedBGRA(in.Buffer, e.pixelScratch)
			// VideoFrame(BufferSource, init) owns its own media resource
			// when no transfer list is used. Reuse only the staging array,
			// never the VideoFrame or an underlying transferred buffer.
			if !e.uploadBytes.Truthy() {
				e.uploadBytes = js.Global().Get("Uint8Array").New(len(pix))
			}
			if js.CopyBytesToJS(e.uploadBytes, pix) != len(pix) {
				panic("short encoder pixel upload")
			}
			vf := js.Global().Get("VideoFrame").New(e.uploadBytes, map[string]any{"format": "BGRA", "codedWidth": size.X, "codedHeight": size.Y, "timestamp": stamp})
			defer jsClose(vf)
			e.obj.Call("encode", vf, map[string]any{"keyFrame": key})
		})
	}
	if err != nil {
		e.mu.Lock()
		e.pending--
		e.mu.Unlock()
		return err
	}
	e.submitted++
	return nil
}
func (e *encoder) Receive(ctx context.Context) (media.Sample, error) {
	if err := ctx.Err(); err != nil {
		return media.Sample{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return media.Sample{}, video.ErrClosed
	}
	if e.failure != nil {
		return media.Sample{}, e.failure
	}
	if len(e.queue) > 0 {
		s := e.queue[0]
		e.queue[0] = media.Sample{}
		e.queue = e.queue[1:]
		return s, nil
	}
	if e.flushed {
		return media.Sample{}, io.EOF
	}
	return media.Sample{}, video.ErrAgain
}
func (e *encoder) Flush(ctx context.Context) error {
	if err := e.status(); err != nil {
		return err
	}
	if e.flushed {
		return nil
	}
	var p js.Value
	if err := jsTry(func() { p = e.obj.Call("flush") }); err != nil {
		return err
	}
	_, err := await(ctx, p)
	e.mu.Lock()
	e.flushed = true
	e.pending = 0
	if err != nil {
		e.failure = err
	}
	err = e.failure
	e.mu.Unlock()
	if err != nil {
		e.destroy()
	}
	return err
}
func (e *encoder) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.queue = nil
	e.pixelScratch = nil
	e.uploadBytes = js.Undefined()
	e.pending = 0
	e.mu.Unlock()
	e.destroy()
	return nil
}
