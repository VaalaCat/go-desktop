package rfb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// Native-video sessions use the standardized full-frame OpenH264 rectangle
// (encoding 50) and its normal resets. Native handles never cross the wire.
func validateVideoSize(size image.Point, maxPixels int) error {
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > int64(maxPixels) {
		return fmt.Errorf("rfb: invalid native video dimensions %v", size)
	}
	return nil
}
func surfaceDescriptor(f frame.SurfaceFrame, maxPixels int) (frame.SurfaceDesc, error) {
	d, e := f.Surface.Desc()
	if e != nil {
		return d, e
	}
	if e = d.Validate(); e != nil {
		return d, e
	}
	return d, validateVideoSize(d.Size, maxPixels)
}
func nextSurface(ctx context.Context, s frame.SurfaceSource) (frame.SurfaceFrame, <-chan struct{}, error) {
	for {
		if e := ctx.Err(); e != nil {
			return frame.SurfaceFrame{}, nil, e
		}
		f, ch, e := s.SnapshotSurface(ctx)
		if e == nil && f.Surface != nil {
			return f, ch, nil
		}
		_ = f.Close()
		if e == nil {
			e = frame.ErrSurfaceUnavailable
		}
		if !errors.Is(e, frame.ErrSurfaceUnavailable) || ch == nil {
			return frame.SurfaceFrame{}, nil, e
		}
		select {
		case <-ctx.Done():
			return frame.SurfaceFrame{}, nil, ctx.Err()
		case <-ch:
		}
	}
}

type surfaceVideoEncoder struct {
	factory h264.SurfaceEncoderFactory
	codec   h264.SurfaceEncoder
	desc    frame.SurfaceDesc
	active  bool
}

func (v *surfaceVideoEncoder) close() {
	if v.codec != nil {
		_ = v.codec.Close()
		v.codec = nil
	}
	v.active = false
}
func (v *surfaceVideoEncoder) encode(parent context.Context, f frame.SurfaceFrame, desc frame.SurfaceDesc, force bool) (data []byte, flags uint32, err error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if !v.active || v.desc != desc {
		v.close()
		v.codec, err = v.factory(ctx, desc.Size)
		if err != nil {
			return nil, 0, err
		}
		if v.codec == nil {
			return nil, 0, fmt.Errorf("rfb: nil native video encoder")
		}
		v.desc = desc
		force = true
	}
	// Encoder borrows this lease. Its adapter contract keeps any asynchronous
	// native work alive to completion before returning.
	data, err = v.codec.EncodeSurface(ctx, f, force)
	if err != nil {
		return nil, 0, err
	}
	if len(data) == 0 || len(data) > maxVideoPayload {
		return nil, 0, fmt.Errorf("rfb: invalid native video access unit length")
	}
	if force {
		if err = h264.ValidateStart(data); err != nil {
			return nil, 0, err
		}
		flags = videoResetContext | videoResetAll
	}
	v.active = true
	return data, flags, nil
}

type surfaceVideoDecoder struct {
	factory h264.SurfaceDecoderFactory
	codec   h264.SurfaceDecoder
}

func (v *surfaceVideoDecoder) close() {
	if v.codec != nil {
		_ = v.codec.Close()
		v.codec = nil
	}
}
func (v *surfaceVideoDecoder) decode(parent context.Context, rd io.Reader, size image.Point, maxPixels int) (out frame.SurfaceFrame, err error) {
	var header [8]byte
	if e := wire.Read(rd, header[:]); e != nil {
		return out, e
	}
	n, flags := wire.U32(header[:4]), wire.U32(header[4:])
	if n > maxVideoPayload {
		return out, fmt.Errorf("rfb: OpenH264 payload limit")
	}
	if flags & ^uint32(videoResetAll|videoResetContext) != 0 {
		return out, fmt.Errorf("rfb: unsupported native video flags")
	}
	if flags&(videoResetAll|videoResetContext) != 0 {
		v.close()
	}
	if n == 0 {
		return out, nil
	}
	data := make([]byte, int(n))
	if e := wire.Read(rd, data); e != nil {
		return out, e
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if v.codec == nil {
		if e := h264.ValidateStart(data); e != nil {
			return out, e
		}
		v.codec, err = v.factory(ctx, size)
		if err != nil {
			return out, err
		}
		if v.codec == nil {
			return out, fmt.Errorf("rfb: nil native video decoder")
		}
	}
	f, e := v.codec.DecodeSurface(ctx, data)
	// Decoder transfers one independently retained reference only on
	// success; release it also if a backend supplied a frame plus an error.
	if e != nil {
		_ = f.Close()
		return out, e
	}
	d, e := surfaceDescriptor(f, maxPixels)
	if e != nil {
		_ = f.Close()
		return out, e
	}
	if d.Size != size {
		_ = f.Close()
		return out, fmt.Errorf("rfb: native decoded dimensions %v do not match %v", d.Size, size)
	}
	return f, nil
}

func writeSurfaceCursor(w *bufio.Writer, cd cursorDelta, p PixelFormat) error {
	if e := wire.Write(w, []byte{0, 0, 0, byte(cd.count())}); e != nil {
		return e
	}
	if e := cd.write(w, p); e != nil {
		return e
	}
	return w.Flush()
}
