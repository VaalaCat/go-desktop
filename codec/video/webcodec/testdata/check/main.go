//go:build js && wasm

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"syscall/js"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/codec/video/webcodec"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

func samples(codec media.Codec) ([]media.Sample, error) {
	v := js.Global().Get("fixtures").Get(string(codec))
	data := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(data, v)
	if codec == media.H264 || codec == media.H265 || codec == media.AV1 {
		split := map[media.Codec]int{media.H264: 1322, media.H265: 4619, media.AV1: 988}[codec]
		if len(data) <= split {
			return nil, io.ErrUnexpectedEOF
		}
		return []media.Sample{{Codec: codec, TimeScale: 90000, PTS: 0, Keyframe: true, Data: data[:split]}, {Codec: codec, TimeScale: 90000, PTS: 45000, Data: data[split:]}}, nil
	}
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		return nil, fmt.Errorf("invalid IVF")
	}
	data = data[32:]
	var out []media.Sample
	for len(data) > 0 {
		if len(data) < 12 {
			return nil, io.ErrUnexpectedEOF
		}
		n := int(binary.LittleEndian.Uint32(data))
		pts := binary.LittleEndian.Uint64(data[4:])
		data = data[12:]
		if n <= 0 || n > len(data) {
			return nil, io.ErrUnexpectedEOF
		}
		out = append(out, media.Sample{Codec: codec, TimeScale: 90000, PTS: int64(pts) * 45000, Keyframe: len(out) == 0, Data: data[:n]})
		data = data[n:]
	}
	return out, nil
}
func receive(ctx context.Context, d video.Decoder) (*video.Picture, error) {
	for {
		p, e := d.Receive(ctx)
		if !errors.Is(e, video.ErrAgain) {
			return p, e
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}
func render(p *video.Picture, id string) error {
	return p.Surface.Use(context.Background(), func(desc frame.SurfaceDesc, h any) error {
		if desc.Kind != frame.SurfaceWebVideoFrame {
			return fmt.Errorf("not native VideoFrame")
		}
		cv := js.Global().Get("document").Call("getElementById", id)
		cv.Set("width", desc.Size.X)
		cv.Set("height", desc.Size.Y)
		c := cv.Call("getContext", "2d")
		c.Call("drawImage", h.(js.Value), 0, 0)
		data := c.Call("getImageData", 0, 0, desc.Size.X, desc.Size.Y).Get("data")
		rgba := make([]byte, desc.Size.X*desc.Size.Y*4)
		js.CopyBytesToGo(rgba, data)
		colorful := false
		for i := 0; i < len(rgba); i += 4 {
			if rgba[i] != rgba[i+1] || rgba[i] != rgba[i+2] {
				colorful = true
				break
			}
		}
		if !colorful {
			return fmt.Errorf("rendered image lacks fixture colors")
		}
		return nil
	})
}
func check(ctx context.Context, p video.Provider, c media.Codec, cap video.Capability) error {
	in, e := samples(c)
	if e != nil {
		return e
	}
	size := image.Pt(160, 96)
	if c == media.H264 {
		size = image.Pt(320, 180)
	}
	// Two fixture frames through real native VideoFrame leases.
	d, e := p.OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: size, Native: true, MaxPictures: 2})
	if e != nil {
		return e
	}
	defer d.Close()
	if e = d.Send(ctx, in[1]); !errors.Is(e, video.ErrNeedKeyframe) {
		return fmt.Errorf("delta before key: %v", e)
	}
	// Explicit configuration packet must not produce a picture.
	if c == media.H264 || c == media.H265 || c == media.AV1 {
		var setup []byte
		switch c {
		case media.H264:
			setup = in[0].Data[6:40]
		case media.H265:
			setup = in[0].Data[:84]
		case media.AV1:
			setup = in[0].Data[:14]
		}
		if e = d.Send(ctx, media.Sample{Codec: c, TimeScale: 90000, Data: setup, Configuration: true}); e != nil {
			return fmt.Errorf("setup: %w", e)
		}
		if _, e = d.Receive(ctx); !errors.Is(e, video.ErrAgain) {
			return fmt.Errorf("setup emitted picture: %v", e)
		}
	}
	for idx, s := range in {
		if idx == 0 {
			switch c {
			case media.H264:
				s.Data = append(append([]byte(nil), s.Data[:6]...), s.Data[40:]...)
			case media.H265:
				s.Data = s.Data[84:]
			case media.AV1:
				s.Data = s.Data[14:]
			}
		}
		if e = d.Send(ctx, s); e != nil {
			return e
		}
	}
	if e = d.Send(ctx, in[1]); !errors.Is(e, video.ErrAgain) {
		return fmt.Errorf("backpressure: %v", e)
	}
	if e = d.Flush(ctx); e != nil {
		return e
	}
	a, e := receive(ctx, d)
	if e != nil {
		return e
	}
	defer a.Close()
	b, e := receive(ctx, d)
	if e != nil {
		return e
	}
	defer b.Close()
	if a.PTS != in[0].PTS || b.PTS != in[1].PTS || a.TimeScale != 90000 || a.Buffer != nil {
		return fmt.Errorf("native pts/mode mismatch")
	}
	if e = render(a, string(c)); e != nil {
		return e
	}
	if _, e = d.Receive(ctx); !errors.Is(e, io.EOF) {
		return fmt.Errorf("flush result: %v", e)
	}
	// Decode to actual CPU BGRA too, not a native handle masquerading as pixels.
	cpu, e := p.OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: size, Native: false})
	if e != nil {
		return e
	}
	defer cpu.Close()
	if e = cpu.Send(ctx, in[0]); e != nil {
		return e
	}
	if e = cpu.Flush(ctx); e != nil {
		return e
	}
	pix, e := receive(ctx, cpu)
	if e != nil {
		return e
	}
	defer pix.Close()
	if pix.Buffer == nil || pix.Surface != nil || pix.Buffer.Width != size.X || pix.Buffer.Pix[3] != 255 {
		return fmt.Errorf("CPU BGRA mismatch")
	}
	// Native and CPU encoder roundtrips on actually supported browsers.
	if cap.Encode {
		for _, native := range []bool{true, false} {
			enc, x := p.OpenEncoder(ctx, video.EncoderConfig{Codec: c, Size: size, FPS: 2, Bitrate: 500000, Native: native})
			if x != nil {
				return x
			}
			i := video.Input{PTS: 27000, TimeScale: 90000, ForceKeyframe: true}
			if native {
				i.Surface = a.Surface
			} else {
				i.Buffer = pix.Buffer
			}
			x = enc.Send(ctx, i)
			if x == nil {
				x = enc.Flush(ctx)
			}
			var packet media.Sample
			if x == nil {
				packet, x = enc.Receive(ctx)
			}
			enc.Close()
			if x != nil {
				return x
			}
			if packet.PTS != i.PTS || !packet.Keyframe || len(packet.Data) == 0 {
				return fmt.Errorf("encoded sample mismatch")
			}
			round, x := p.OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: size, Native: true})
			if x != nil {
				return x
			}
			x = round.Send(ctx, packet)
			if x == nil {
				x = round.Flush(ctx)
			}
			if x == nil {
				var pic *video.Picture
				pic, x = receive(ctx, round)
				if x == nil {
					x = render(pic, string(c)+"round")
					pic.Close()
				}
			}
			round.Close()
			if x != nil {
				return x
			}
		}
	}
	if c == media.VP8 {
		held, x := p.OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: size, Native: true, MaxPictures: 1})
		if x != nil {
			return x
		}
		defer held.Close()
		if x = held.Send(ctx, in[0]); x != nil {
			return x
		}
		first, x := receive(ctx, held)
		if x != nil {
			return x
		}
		lease, x := first.Surface.Retain()
		first.Close()
		if x != nil {
			return x
		}
		defer lease.Close()
		if x = held.Send(ctx, in[1]); !errors.Is(x, video.ErrAgain) {
			return fmt.Errorf("retained native surface exceeded lease bound: %v", x)
		}
		lease.Close()
		if x = held.Send(ctx, in[1]); x != nil {
			return x
		}
		if x = held.Flush(ctx); x != nil {
			return x
		}
		last, x := receive(ctx, held)
		if x != nil {
			return x
		}
		last.Close()
	}
	// A discontinuity discards queued old output and resets keyframe gate.
	reset, e := p.OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: size, Native: true})
	if e != nil {
		return e
	}
	defer reset.Close()
	if e = reset.Send(ctx, in[0]); e != nil {
		return e
	}
	sample := in[0]
	sample.PTS = 81000
	sample.Discontinuity = true
	if e = reset.Send(ctx, sample); e != nil {
		return e
	}
	if e = reset.Flush(ctx); e != nil {
		return e
	}
	fresh, e := receive(ctx, reset)
	if e != nil {
		return e
	}
	defer fresh.Close()
	if fresh.PTS != sample.PTS {
		return fmt.Errorf("stale picture after reset")
	}
	return nil
}

// Reusing upload storage is safe only if WebCodecs takes its own picture
// bytes. Submit two different colors before receiving any encoded output.
// The first input uses tightly packed rows, the second has nonzero padding.
func checkUploadReuse(ctx context.Context, p video.Provider) error {
	size := image.Pt(160, 96)
	enc, err := p.OpenEncoder(ctx, video.EncoderConfig{Codec: media.VP8, Size: size, FPS: 30, Bitrate: 1_000_000})
	if err != nil {
		return err
	}
	defer enc.Close()
	colors := [][3]byte{{24, 30, 210}, {30, 210, 24}} // BGR
	for i, color := range colors {
		stride := size.X*4 + i*32
		buf := &frame.Buffer{Width: size.X, Height: size.Y, Stride: stride, Pix: make([]byte, stride*size.Y)}
		for j := range buf.Pix {
			buf.Pix[j] = 0xa5
		} // nonpixel padding sentinel
		for y := 0; y < size.Y; y++ {
			row := buf.Row(y, 0, size.X)
			for x := 0; x < len(row); x += 4 {
				row[x], row[x+1], row[x+2], row[x+3] = color[0], color[1], color[2], 255
			}
		}
		if err = enc.Send(ctx, video.Input{Buffer: buf, PTS: int64(i * 3000), TimeScale: 90000, ForceKeyframe: true}); err != nil {
			return err
		}
		// Caller memory is released as soon as Send returns. Encoding
		// must not observe these new bytes later.
		clear(buf.Pix)
	}
	if err = enc.Flush(ctx); err != nil {
		return err
	}
	dec, err := p.OpenDecoder(ctx, video.DecoderConfig{Codec: media.VP8, Size: size})
	if err != nil {
		return err
	}
	defer dec.Close()
	for i := range colors {
		packet, x := enc.Receive(ctx)
		if x != nil {
			return x
		}
		if packet.PTS != int64(i*3000) || !packet.Keyframe {
			return fmt.Errorf("upload frame order")
		}
		if x = dec.Send(ctx, packet); x != nil {
			return x
		}
	}
	if err = dec.Flush(ctx); err != nil {
		return err
	}
	for i, want := range colors {
		pic, x := receive(ctx, dec)
		if x != nil {
			return x
		}
		if pic.Buffer == nil || pic.PTS != int64(i*3000) {
			pic.Close()
			return fmt.Errorf("upload decode order or geometry")
		}
		// VP8 is lossy; allow the conversion/quantization tolerance
		// used by our native synthetic codec diagnostics. The expected
		// red and green are separated by 180+ in two channels so stale,
		// cleared or swapped uploads cannot meet this tolerance.
		const tolerance = 20
		maxError := 0
		for y := 0; y < size.Y; y++ {
			row := pic.Buffer.Row(y, 0, size.X)
			for x := 0; x < len(row); x += 4 {
				for chanIdx, expected := range want {
					diff := int(row[x+chanIdx]) - int(expected)
					if diff < 0 {
						diff = -diff
					}
					maxError = max(maxError, diff)
					if diff > tolerance {
						pic.Close()
						return fmt.Errorf("stale/corrupt reused upload frame %d color %v expected %v", i, row[x:x+3], want)
					}
				}
				if row[x+3] != 255 {
					pic.Close()
					return fmt.Errorf("alpha mismatch")
				}
			}
		}
		first := pic.Buffer.Row(0, 0, 1)
		js.Global().Get("console").Call("log", fmt.Sprintf("reused upload frame %d: PTS=%d BGR=%v expected=%v max channel error=%d", i, pic.PTS, first[:3], want, maxError))
		pic.Close()
	}
	js.Global().Get("console").Call("log", "VP8 reused upload: packed red and padded green independently decoded PASS")
	return nil
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, e := webcodec.New(webcodec.Options{})
	if e != nil {
		return e
	}
	caps, e := p.Probe(ctx)
	if e != nil {
		return e
	}
	m := map[media.Codec]video.Capability{}
	for _, c := range caps {
		m[c.Codec] = c
		js.Global().Get("console").Call("log", fmt.Sprintf("%+v", c))
	}
	if m[media.VP8].Encode {
		if e = checkUploadReuse(ctx, p); e != nil {
			return fmt.Errorf("reused upload: %w", e)
		}
	}
	for _, c := range []media.Codec{media.VP8, media.VP9, media.H264, media.AV1, media.H265} {
		cap := m[c]
		if !cap.Decode {
			if c == media.VP8 || c == media.VP9 {
				return fmt.Errorf("%s decode unsupported", c)
			}
			js.Global().Get("console").Call("log", fmt.Sprintf("%s unavailable: skip", c))
			for _, id := range []string{string(c), string(c) + "round"} {
				cv := js.Global().Get("document").Call("getElementById", id)
				cv.Set("width", 320)
				cv.Set("height", 192)
				cc := cv.Call("getContext", "2d")
				cc.Set("fillStyle", "#a5b4c6")
				cc.Set("font", "16px sans-serif")
				cc.Call("fillText", "Unsupported in this browser", 18, 96)
			}
			continue
		}
		if e = check(ctx, p, c, cap); e != nil {
			return fmt.Errorf("%s: %w", c, e)
		}
		js.Global().Get("console").Call("log", fmt.Sprintf("%s native + CPU decode PASS; encode available=%v", c, cap.Encode))
	}
	return nil
}
func main() {
	result := "PASS"
	if err := run(); err != nil {
		result = "FAIL: " + err.Error()
	}
	js.Global().Get("document").Call("getElementById", "status").Set("textContent", result)
	js.Global().Set("result", result)
	select {}
}
