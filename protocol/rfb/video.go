package rfb

import (
	"bufio"
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
	"image"
	"io"
	"time"
)

const maxVideoPayload = 16 << 20
const videoResetContext uint32 = 1
const videoResetAll uint32 = 2

type videoEncoder struct {
	factory        h264.EncoderFactory
	native         *adaptiveSurfaceVideo
	codec          h264.Encoder
	size           image.Point
	active, failed bool
}

func (v *videoEncoder) reset() {
	if v.native != nil {
		v.native.codec.close()
	}
	if v.codec != nil {
		_ = v.codec.Close()
		v.codec = nil
	}
	v.active = false
	v.size = image.Point{}
}
func (v *videoEncoder) encode(parent context.Context, f frame.Frame) (data []byte, flags uint32, err error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	size := f.Buffer.Bounds().Size()
	reset := !v.active || v.size != size
	if reset {
		v.reset()
		if v.factory == nil {
			return nil, 0, fmt.Errorf("rfb: video unavailable")
		}
		v.codec, err = v.factory(ctx, size)
		if err != nil {
			return nil, 0, err
		}
		if v.codec == nil {
			return nil, 0, fmt.Errorf("rfb: nil video encoder")
		}
		v.size = size
	}
	data, err = v.codec.Encode(ctx, f, reset)
	if err != nil {
		return nil, 0, err
	}
	if len(data) == 0 || len(data) > maxVideoPayload {
		return nil, 0, fmt.Errorf("rfb: invalid video access unit length")
	}
	if reset {
		if err = h264.ValidateStart(data); err != nil {
			return nil, 0, err
		}
		flags = videoResetAll | videoResetContext
	}
	v.active = true
	return data, flags, nil
}
func writeVideo(w *bufio.Writer, r image.Rectangle, data []byte, flags uint32, cd cursorDelta, p PixelFormat) error {
	if e := wire.Write(w, []byte{0, 0, 0, byte(1 + cd.count())}); e != nil {
		return e
	}
	h := rectHeader(r, EncodingOpenH264)
	if e := wire.Write(w, h[:]); e != nil {
		return e
	}
	var hdr [8]byte
	wire.Put32(hdr[:4], uint32(len(data)))
	wire.Put32(hdr[4:], flags)
	if e := wire.Write(w, hdr[:]); e != nil {
		return e
	}
	if e := wire.Write(w, data); e != nil {
		return e
	}
	if e := cd.write(w, p); e != nil {
		return e
	}
	return w.Flush()
}

type videoContext struct {
	decoder h264.Decoder
	tick    uint64
}
type videoDecoder struct {
	factory  h264.DecoderFactory
	contexts map[image.Rectangle]videoContext
	tick     uint64
}

func (v *videoDecoder) reset(r image.Rectangle) {
	if c, ok := v.contexts[r]; ok {
		_ = c.decoder.Close()
		delete(v.contexts, r)
	}
}
func (v *videoDecoder) resetAll() {
	for r := range v.contexts {
		v.reset(r)
	}
}
func (v *videoDecoder) decode(parent context.Context, rd io.Reader, dest *frame.Buffer, r image.Rectangle) error {
	var h [8]byte
	if e := wire.Read(rd, h[:]); e != nil {
		return e
	}
	size, flags := wire.U32(h[:4]), wire.U32(h[4:])
	if size > maxVideoPayload {
		return fmt.Errorf("rfb: Open H264 payload limit")
	}
	if flags&videoResetAll != 0 {
		v.resetAll()
	}
	if flags&videoResetContext != 0 {
		v.reset(r)
	}
	if size == 0 {
		return nil
	}
	data := make([]byte, size)
	if e := wire.Read(rd, data); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if v.contexts == nil {
		v.contexts = make(map[image.Rectangle]videoContext)
	}
	c, ok := v.contexts[r]
	if !ok {
		if e := h264.ValidateStart(data); e != nil {
			return e
		}
		if len(v.contexts) >= 64 {
			var victim image.Rectangle
			old := ^uint64(0)
			for k, c := range v.contexts {
				if c.tick < old {
					victim = k
					old = c.tick
				}
			}
			v.reset(victim)
		}
		d, e := v.factory(ctx, r.Size())
		if e != nil {
			return e
		}
		if d == nil {
			return fmt.Errorf("rfb: nil H264 decoder")
		}
		c.decoder = d
	}
	v.tick++
	c.tick = v.tick
	v.contexts[r] = c
	b, e := c.decoder.Decode(ctx, data)
	if e != nil {
		return e
	}
	if e = b.Validate(0); e != nil {
		return e
	}
	if b.Width < r.Dx() || b.Height < r.Dy() {
		return fmt.Errorf("rfb: H264 decoded frame smaller than rect")
	}
	for y := 0; y < r.Dy(); y++ {
		copy(dest.Row(r.Min.Y+y, r.Min.X, r.Dx()), b.Row(y, 0, r.Dx()))
		for i := 3; i < r.Dx()*4; i += 4 {
			dest.Row(r.Min.Y+y, r.Min.X, r.Dx())[i] = 255
		}
	}
	return nil
}
