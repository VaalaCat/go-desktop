package hwcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"net"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	hw "github.com/shibukawa/hwmediacodec"
)

// YCbCrEncoderFactory uses a native hardware encoder accepting NV12. It
// interleaves the lent Cb/Cr bytes into reusable storage, with absolutely no
// RGB, matrix or nominal-range conversion in go-desktop. The platform codec
// must be independently certified for exact packed-component sample range
// before opt-in AVC444 use (physical backend metadata may vary).
func YCbCrEncoderFactory(o Options) h264.YCbCrEncoderFactory {
	if o.FPS == 0 {
		o.FPS = 30
	}
	if o.Bitrate == 0 {
		o.Bitrate = 4000000
	}
	if o.KeyframeInterval == 0 {
		o.KeyframeInterval = 60
	}
	return func(ctx context.Context, size image.Point) (h264.YCbCrEncoder, error) {
		if o.FPS < 1 || o.FPS > 120 || math.IsNaN(o.FPS) || o.Bitrate < 1000 || o.Bitrate > 100000000 || o.KeyframeInterval < 1 || o.KeyframeInterval > 10000 || size.X <= 0 || size.Y <= 0 || size.X%2 != 0 || size.Y%2 != 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
			return nil, fmt.Errorf("hwcodec: invalid planar encoder options")
		}
		e, err := hw.NewEncoder(ctx, hw.H264, size.X, size.Y, hw.WithInputFormat(hw.NV12), hw.WithProfile(hw.ProfileBaseline), hw.WithLowLatency(), hw.WithFrameRate(o.FPS), hw.WithBitrate(o.Bitrate), hw.WithKeyframeInterval(o.KeyframeInterval))
		if err != nil {
			return nil, err
		}
		return &planarEncoder{encoder: e, size: size, step: max(1, int64(float64(hw.DefaultTimeScale)/o.FPS)), uv: make([]byte, size.X*size.Y/2)}, nil
	}
}

type planarEncoder struct {
	encoder   hw.Encoder
	size      image.Point
	uv        []byte
	pts, step int64
	failed    bool
}

func planarNV12(src *image.YCbCr, size image.Point, uv []byte) ([][]byte, []int, error) {
	if src == nil || src.Rect != (image.Rectangle{Max: size}) || src.SubsampleRatio != image.YCbCrSubsampleRatio420 || size.X < 2 || size.Y < 2 || size.X%2 != 0 || size.Y%2 != 0 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
		return nil, nil, fmt.Errorf("hwcodec: invalid planar YCbCr420 geometry")
	}
	w, h := size.X, size.Y
	cw, ch := w/2, h/2
	valid := func(p []byte, stride, w, h int) bool {
		return stride >= w && len(p) >= w && (h == 1 || stride <= (len(p)-w)/(h-1))
	}
	if !valid(src.Y, src.YStride, w, h) || !valid(src.Cb, src.CStride, cw, ch) || !valid(src.Cr, src.CStride, cw, ch) || len(uv) != w*ch {
		return nil, nil, fmt.Errorf("hwcodec: short YCbCr420 plane")
	}
	for y := 0; y < ch; y++ {
		cb, cr := src.Cb[y*src.CStride:], src.Cr[y*src.CStride:]
		out := uv[y*w : (y+1)*w]
		for x := 0; x < cw; x++ {
			out[2*x], out[2*x+1] = cb[x], cr[x]
		}
	}
	return [][]byte{src.Y, uv}, []int{src.YStride, w}, nil
}
func (e *planarEncoder) EncodeYCbCr(ctx context.Context, src *image.YCbCr, reset bool) ([]byte, error) {
	if e.encoder == nil {
		return nil, net.ErrClosed
	}
	if e.failed {
		return nil, fmt.Errorf("hwcodec: planar stream failed; reopen")
	}
	planes, strides, err := planarNV12(src, e.size, e.uv)
	if err != nil {
		return nil, err
	}
	pts := e.pts
	if err = e.encoder.Send(ctx, &hw.Frame{Width: e.size.X, Height: e.size.Y, Format: hw.NV12, Planes: planes, Strides: strides, PTS: pts, ForceKeyframe: reset}); err != nil {
		e.failed = true
		return nil, err
	}
	e.pts += e.step
	for {
		packet, err := e.encoder.Receive(ctx)
		if errors.Is(err, hw.ErrAgain) {
			if err = wait(ctx); err == nil {
				continue
			}
		}
		if err != nil {
			e.failed = true
			return nil, err
		}
		if packet.PTS != pts || len(packet.Data) == 0 || len(packet.Data) > maxCompressedAU {
			e.failed = true
			return nil, fmt.Errorf("hwcodec: unexpected planar access unit")
		}
		if reset {
			if err = h264.ValidateStart(packet.Data); err != nil {
				e.failed = true
				return nil, err
			}
		}
		return bytes.Clone(packet.Data), nil
	}
}
func (e *planarEncoder) Close() error {
	if e.encoder == nil {
		return nil
	}
	err := e.encoder.Close()
	e.encoder = nil
	e.uv = nil
	return err
}
