//go:build js && wasm

package hwcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"sync"
	"syscall/js"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

const browserNativeQueue = 16

// SurfaceDecoderFactory returns browser-native VideoFrames directly to a
// WebGL/WebGPU/canvas consumer. It never calls VideoFrame.copyTo, reads pixels,
// or uploads a BGRA Go buffer. The browser ultimately chooses acceleration;
// creation/decode may fail if no suitable decoder is available.
func SurfaceDecoderFactory(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
	return BrowserSurfaceDecoder(ctx, size, false)
}

// BrowserSurfaceDecoder optionally permits software decode explicitly; the
// returned frame stays a browser-owned VideoFrame in either case. Native
// VideoDecoder is configured with optimizeForLatency for interactive use.
func BrowserSurfaceDecoder(ctx context.Context, size image.Point, allowSoftware bool) (d h264.SurfaceDecoder, err error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if js.Global().Get("VideoDecoder").IsUndefined() {
		return nil, fmt.Errorf("%w: no WebCodecs VideoDecoder", frame.ErrSurfaceUnavailable)
	}
	b := &browserSurfaceDecoder{size: size, allowSoftware: allowSoftware, output: make(chan js.Value, browserNativeQueue), failure: make(chan error, 1)}
	b.onOutput = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) != 1 {
			return nil
		}
		v := args[0]
		select {
		case b.output <- v:
		default:
			closeVideoFrame(v)
			b.signal(fmt.Errorf("hwcodec: browser native output queue exceeded"))
		}
		return nil
	})
	b.onError = js.FuncOf(func(_ js.Value, args []js.Value) any {
		message := "WebCodecs decoder failed"
		if len(args) > 0 {
			message = args[0].String()
		}
		b.signal(errors.New(message))
		return nil
	})
	ok := false
	defer func() {
		if !ok {
			b.onOutput.Release()
			b.onError.Release()
		}
	}()
	if e := jsTry(func() {
		b.d = js.Global().Get("VideoDecoder").New(map[string]any{"output": b.onOutput, "error": b.onError})
	}); e != nil {
		return nil, e
	}
	ok = true
	return b, nil
}

func jsTry(fn func()) (err error) {
	defer func() {
		if e := recover(); e != nil {
			err = fmt.Errorf("hwcodec: WebCodecs: %v", e)
		}
	}()
	fn()
	return nil
}
func closeVideoFrame(v js.Value) { _ = jsTry(func() { v.Call("close") }) }

type browserSurfaceDecoder struct {
	mu                         sync.Mutex
	d                          js.Value
	onOutput, onError          js.Func
	size                       image.Point
	allowSoftware              bool
	output                     chan js.Value
	failure                    chan error
	sequence                   uint64
	pts                        int64
	sps, pps                   []byte
	configured, closed, failed bool
}

func (d *browserSurfaceDecoder) signal(err error) {
	select {
	case d.failure <- err:
	default:
	}
}
func (d *browserSurfaceDecoder) configure(sps []byte) error {
	if len(sps) < 4 {
		return errors.New("hwcodec: invalid SPS")
	}
	acceleration := "prefer-hardware"
	if d.allowSoftware {
		acceleration = "no-preference"
	}
	return jsTry(func() {
		d.d.Call("configure", map[string]any{
			"codec":                fmt.Sprintf("avc1.%02x%02x%02x", sps[1], sps[2], sps[3]),
			"optimizeForLatency":   true,
			"hardwareAcceleration": acceleration,
		})
	})
}

func (d *browserSurfaceDecoder) DecodeSurface(ctx context.Context, data []byte) (out frame.SurfaceFrame, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed {
		return out, frame.ErrSurfaceUnavailable
	}
	if len(data) == 0 || len(data) > maxCompressedAU {
		return out, errors.New("hwcodec: invalid compressed data")
	}
	defer func() {
		if err != nil {
			d.failed = true
			out.Close()
			out = frame.SurfaceFrame{}
		}
	}()
	r := annexb.NewReader(bytes.NewReader(data), "h264")
	var sent int
	for {
		au, e := r.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return out, e
		}
		sps, pps, payload, idr, e := surfaceAU(au)
		if e != nil {
			return out, e
		}
		if sps == nil {
			sps = d.sps
		}
		if pps == nil {
			pps = d.pps
		}
		if len(payload) == 0 {
			d.sps, d.pps = sps, pps
			continue
		}
		if !d.configured {
			if !idr || len(sps) == 0 || len(pps) == 0 {
				return out, errors.New("hwcodec: native WebCodecs starts at SPS/PPS+IDR")
			}
			if e = d.configure(sps); e != nil {
				return out, e
			}
			d.configured = true
		} else if !bytes.Equal(sps, d.sps) || !bytes.Equal(pps, d.pps) {
			return out, errors.New("hwcodec: native WebCodecs format changed; open new decoder")
		}
		d.sps, d.pps = sps, pps
		if idr {
			// Key chunks include their parameter sets (Annex-B submission).
			au = append(append(append(append([]byte{0, 0, 0, 1}, sps...), 0, 0, 0, 1), pps...), au...)
		}
		if sent == browserNativeQueue {
			return out, errors.New("hwcodec: browser native submission too large")
		}
		d.pts += 33333
		sent++
		if e = jsTry(func() {
			array := js.Global().Get("Uint8Array").New(len(au))
			js.CopyBytesToJS(array, au)
			typ := "delta"
			if idr {
				typ = "key"
			}
			chunk := js.Global().Get("EncodedVideoChunk").New(map[string]any{"data": array, "timestamp": float64(d.pts), "type": typ})
			d.d.Call("decode", chunk)
		}); e != nil {
			return out, e
		}
	}
	if sent == 0 {
		return out, errors.New("hwcodec: no native browser access unit")
	}
	// One low-latency access unit is the usual streaming path. Submitting
	// the full supplied batch first also allows decoder pipelining.
	for i := 0; i < sent; i++ {
		select {
		case <-ctx.Done():
			return out, fmt.Errorf("hwcodec: native browser decode: %w", ctx.Err())
		case e := <-d.failure:
			return out, e
		case v := <-d.output:
			var dim image.Point
			var stamp int64
			if e := jsTry(func() {
				rect := v.Get("visibleRect")
				dim = image.Pt(rect.Get("width").Int(), rect.Get("height").Int())
				stamp = int64(v.Get("timestamp").Float())
			}); e != nil {
				closeVideoFrame(v)
				return out, e
			}
			want := d.pts - int64(sent-i-1)*33333
			if want != stamp || d.size != (image.Point{}) && dim != d.size {
				closeVideoFrame(v)
				return out, errors.New("hwcodec: unexpected browser native frame sequence or size")
			}
			lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceWebVideoFrame, Format: frame.SurfaceOpaque, Size: dim}, v, nil, func() { closeVideoFrame(v) })
			if e != nil {
				closeVideoFrame(v)
				return out, e
			}
			out.Close()
			d.sequence++
			out = frame.SurfaceFrame{Surface: lease, Sequence: d.sequence, Time: time.Now()}
		}
	}
	return out, nil
}
func (d *browserSurfaceDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	e := jsTry(func() {
		if d.d.Get("state").String() != "closed" {
			d.d.Call("close")
		}
	})
	for {
		select {
		case v := <-d.output:
			closeVideoFrame(v)
		default:
			d.onOutput.Release()
			d.onError.Release()
			return e
		}
	}
}
