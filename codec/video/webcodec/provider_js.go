//go:build js && wasm

package webcodec

import (
	"context"
	"fmt"
	"image"
	"syscall/js"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/media"
)

func jsTry(fn func()) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("webcodec: %v", p)
		}
	}()
	fn()
	return nil
}
func hasJS(name string) bool { return js.Global().Get(name).Type() == js.TypeFunction }
func jsClose(v js.Value) {
	_ = jsTry(func() {
		if v.Truthy() {
			v.Call("close")
		}
	})
}
func jsBytes(data []byte) js.Value {
	v := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(v, data)
	return v
}

type promiseResult struct {
	v   js.Value
	err error
}

func await(ctx context.Context, p js.Value) (js.Value, error) {
	if p.Type() != js.TypeObject {
		return js.Undefined(), fmt.Errorf("webcodec: expected promise")
	}
	ch := make(chan promiseResult, 1)
	var success, fail js.Func
	finish := func(r promiseResult) { ch <- r; success.Release(); fail.Release() }
	success = js.FuncOf(func(_ js.Value, a []js.Value) any {
		v := js.Undefined()
		if len(a) > 0 {
			v = a[0]
		}
		finish(promiseResult{v: v})
		return nil
	})
	fail = js.FuncOf(func(_ js.Value, a []js.Value) any {
		message := "promise rejected"
		if len(a) > 0 {
			message = a[0].String()
		}
		finish(promiseResult{err: fmt.Errorf("webcodec: %s", message)})
		return nil
	})
	if err := jsTry(func() { p.Call("then", success, fail) }); err != nil {
		success.Release()
		fail.Release()
		return js.Undefined(), err
	}
	// The continuation releases both callbacks when settled, even if the caller
	// canceled. Never release a Go callback still registered on a JS promise.
	select {
	case <-ctx.Done():
		return js.Undefined(), ctx.Err()
	case r := <-ch:
		return r.v, r.err
	}
}

func supported(ctx context.Context, kind string, config map[string]any) (bool, error) {
	if e := ctx.Err(); e != nil {
		return false, e
	}
	if !hasJS(kind) {
		return false, nil
	}
	var promise js.Value
	if err := jsTry(func() { promise = js.Global().Get(kind).Call("isConfigSupported", config) }); err != nil {
		return false, nil
	}
	v, err := await(ctx, promise)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	ok := false
	if err = jsTry(func() { ok = v.Get("supported").Bool() }); err != nil {
		return false, nil
	}
	return ok, nil
}
func (p *Provider) decoderConfig(c video.DecoderConfig) map[string]any {
	m := map[string]any{"codec": p.codecs[c.Codec], "hardwareAcceleration": p.acceleration, "optimizeForLatency": true}
	if c.Size != (image.Point{}) {
		m["codedWidth"] = c.Size.X
		m["codedHeight"] = c.Size.Y
	}
	return m
}
func (p *Provider) encoderConfig(c video.EncoderConfig) map[string]any {
	m := map[string]any{"codec": p.codecs[c.Codec], "width": c.Size.X, "height": c.Size.Y, "framerate": c.FPS, "bitrate": c.Bitrate, "hardwareAcceleration": p.acceleration, "latencyMode": "realtime"}
	if c.Codec == media.H264 {
		m["avc"] = map[string]any{"format": "annexb"}
	}
	if c.Codec == media.H265 {
		m["hevc"] = map[string]any{"format": "annexb"}
	}
	return m
}

func (p *Provider) Probe(ctx context.Context) ([]video.Capability, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasJS("VideoFrame") {
		return nil, video.ErrUnsupported
	}
	var out []video.Capability
	for _, codec := range orderedCodecs {
		d := video.DecoderConfig{Codec: codec, Size: image.Pt(640, 480)}
		c := video.EncoderConfig{Codec: codec, Size: d.Size, FPS: 30, Bitrate: 1000000}
		dec, e := supported(ctx, "VideoDecoder", p.decoderConfig(d))
		if e != nil {
			return nil, e
		}
		enc, e := supported(ctx, "VideoEncoder", p.encoderConfig(c))
		if e != nil {
			return nil, e
		}
		if dec || enc {
			out = append(out, video.Capability{Codec: codec, Backend: "webcodecs", Decode: dec, Encode: enc, NativeDecode: dec, NativeEncode: enc})
		}
	}
	return out, nil
}
func (p *Provider) OpenDecoder(ctx context.Context, c video.DecoderConfig) (video.Decoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasJS("VideoFrame") || !c.Native && !hasJS("OffscreenCanvas") && js.Global().Get("document").IsUndefined() {
		return nil, video.ErrUnsupported
	}
	conf := p.decoderConfig(c)
	ok, e := supported(ctx, "VideoDecoder", conf)
	if e != nil {
		return nil, e
	}
	if !ok {
		return nil, video.ErrUnsupported
	}
	d := &decoder{config: c, configuration: conf, needKey: true}
	if e = d.create(); e != nil {
		return nil, e
	}
	return d, nil
}
func (p *Provider) OpenEncoder(ctx context.Context, c video.EncoderConfig) (video.Encoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if c.SourceSize != (image.Point{}) {
		return nil, video.ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasJS("VideoFrame") {
		return nil, video.ErrUnsupported
	}
	conf := p.encoderConfig(c)
	ok, e := supported(ctx, "VideoEncoder", conf)
	if e != nil {
		return nil, e
	}
	if !ok {
		return nil, video.ErrUnsupported
	}
	enc := &encoder{config: c}
	if e = enc.create(conf); e != nil {
		return nil, e
	}
	return enc, nil
}
