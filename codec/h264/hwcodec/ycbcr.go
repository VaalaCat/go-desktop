package hwcodec

import (
	"context"
	"errors"
	"image"
	"net"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	hw "github.com/shibukawa/hwmediacodec"
)

// YCbCrDecoderFactory opens an optional hardware H.264 decoder with NV12
// output, then separates its decoded UV bytes into planar 4:2:0 for CPU
// compositors such as RDP GFX. No RGB conversion or sample-range rescaling
// is performed here. This is a CPU readback/plane copy path, not a native
// texture or zero-copy path. Before using it for packed AVC444 component
// pictures, the host must verify that its chosen hardware backend preserves
// the stream's code values rather than converting the output range; that
// interoperability property is not established by hardware availability.
func YCbCrDecoderFactory(ctx context.Context) (h264.YCbCrDecoder, error) {
	d, err := hw.NewDecoder(ctx, hw.H264, hw.WithOutputFormat(hw.NV12), hw.WithDecodeOrder())
	if err != nil {
		return nil, err
	}
	return &ycbcrDecoder{decoder: d}, nil
}

type ycbcrDecoder struct {
	decoder hw.Decoder
	pts     int64
	picture *image.YCbCr
}

func (d *ycbcrDecoder) Decode(ctx context.Context, au []byte) (*image.YCbCr, error) {
	if d.decoder == nil {
		return nil, net.ErrClosed
	}
	if len(au) == 0 || len(au) > maxCompressedAU {
		return nil, errors.New("hwcodec: invalid YCbCr access unit")
	}
	_, _, payload, _, err := surfaceAU(au)
	if err != nil {
		return nil, err
	}
	d.pts++
	if err = d.decoder.Send(ctx, hw.Packet{Data: au, PTS: d.pts}); err != nil {
		return nil, err
	}
	if len(payload) == 0 {
		return nil, nil
	}
	for {
		f, e := d.decoder.Receive(ctx)
		if errors.Is(e, hw.ErrAgain) {
			if e = wait(ctx); e != nil {
				return nil, e
			}
			continue
		}
		if e != nil {
			return nil, e
		}
		if f == nil {
			return nil, errors.New("hwcodec: nil decoded NV12 frame")
		}
		if f.PTS != d.pts {
			f.Release()
			return nil, errors.New("hwcodec: unexpected delayed YCbCr picture")
		}
		d.picture, e = copyYCbCr(d.picture, f)
		f.Release()
		return d.picture, e
	}
}
func (d *ycbcrDecoder) Close() error {
	if d.decoder == nil {
		return nil
	}
	err := d.decoder.Close()
	d.decoder = nil
	d.picture = nil
	return err
}
func copyYCbCr(dst *image.YCbCr, f *hw.Frame) (*image.YCbCr, error) {
	if f == nil || f.Format != hw.NV12 || len(f.Planes) != 2 || len(f.Strides) != 2 || f.Width <= 0 || f.Height <= 0 || f.Width > 65535 || f.Height > 65535 || int64(f.Width)*int64(f.Height) > frame.DefaultMaxPixels {
		return nil, errors.New("hwcodec: invalid NV12 output")
	}
	w, h := f.Width, f.Height
	cw, ch := (w+1)/2, (h+1)/2
	valid := func(p []byte, stride, width, height int) bool {
		return stride >= width && len(p) >= width && (height == 1 || stride <= (len(p)-width)/(height-1))
	}
	if !valid(f.Planes[0], f.Strides[0], w, h) || !valid(f.Planes[1], f.Strides[1], cw*2, ch) {
		return nil, errors.New("hwcodec: invalid NV12 plane layout")
	}
	if dst == nil || dst.Rect != image.Rect(0, 0, w, h) {
		dst = image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	}
	for y := 0; y < h; y++ {
		copy(dst.Y[y*dst.YStride:y*dst.YStride+w], f.Planes[0][y*f.Strides[0]:y*f.Strides[0]+w])
	}
	for y := 0; y < ch; y++ {
		src := f.Planes[1][y*f.Strides[1] : y*f.Strides[1]+cw*2]
		cb, cr := dst.Cb[y*dst.CStride:], dst.Cr[y*dst.CStride:]
		for x := 0; x < cw; x++ {
			cb[x], cr[x] = src[x*2], src[x*2+1]
		}
	}
	return dst, nil
}
