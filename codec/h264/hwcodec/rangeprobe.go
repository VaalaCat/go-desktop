package hwcodec

import (
	"context"
	_ "embed"
	"fmt"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
)

// Independently coded Constrained Baseline pictures of the same raw planar
// 256x256 color blocks. The two streams differ in signaled nominal range.
// Both decode to identical raw sample values with an independent decoder.
//
//go:embed testdata/range-pc.h264
var rangeFull []byte

//go:embed testdata/range-tv.h264
var rangeLimited []byte

var rangeCodes = [...]byte{0, 16, 64, 128, 192, 235, 240, 255}

func rangePicture(phase int) *image.YCbCr {
	p := image.NewYCbCr(image.Rect(0, 0, 256, 256), image.YCbCrSubsampleRatio420)
	for i, plane := range [][]byte{p.Y, p.Cb, p.Cr} {
		w := 256
		if i != 0 {
			w /= 2
		}
		for y := range w {
			for x := range w {
				cell := 4*(y/(w/4)) + x/(w/4)
				plane[y*w+x] = rangeCodes[(cell+3*i+phase)%len(rangeCodes)]
			}
		}
	}
	return p
}

// Compare interior block samples, allowing small quantization error but not
// studio/full range conversion, channel swapping, or clipped extremes.
func checkRangePicture(got, want *image.YCbCr, tolerance int) error {
	if got == nil || got.Rect != want.Rect || got.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		return fmt.Errorf("hwcodec: planar range probe geometry")
	}
	for p, plane := range [][]byte{got.Y, got.Cb, got.Cr} {
		w, stride, ref := 256, got.YStride, want.Y
		if p != 0 {
			w, stride = 128, got.CStride
			ref = want.Cb
			if p == 2 {
				ref = want.Cr
			}
		}
		if stride < w || len(plane) < w || stride > (len(plane)-w)/(w-1) {
			return fmt.Errorf("hwcodec: planar range probe layout")
		}
		for by := range 4 {
			for bx := range 4 {
				x, y := bx*w/4+w/8, by*w/4+w/8
				a, b := int(plane[y*stride+x]), int(ref[y*w+x])
				if a-b > tolerance || b-a > tolerance {
					return fmt.Errorf("hwcodec: planar range probe channel %d code %d decoded as %d", p, b, a)
				}
			}
		}
	}
	return nil
}

// VerifiedYCbCrEncoderFactory performs a bounded local compatibility probe
// before advertising an optional hardware packed-component graphics codec.
// It first checks the decoder against two independently encoded streams,
// then checks two ordered pictures from the actual hardware encoder.
// The test is not a guarantee for every hardware, driver or coded size;
// callers must retain a non-video fallback. No external binary is used.
func VerifiedYCbCrEncoderFactory(ctx context.Context, o Options) (h264.YCbCrEncoderFactory, error) {
	enc, dec := YCbCrEncoderFactory(o), h264.YCbCrDecoderFactory(YCbCrDecoderFactory)
	if err := verifyRange(ctx, enc, dec); err != nil {
		return nil, err
	}
	// Opening and encoding failures are bounded at the application seam.
	return func(ctx context.Context, size image.Point) (h264.YCbCrEncoder, error) {
		open, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		e, err := enc(open, size)
		if err != nil {
			if e != nil {
				_ = e.Close()
			}
			return nil, err
		}
		if e == nil {
			return nil, fmt.Errorf("hwcodec: missing planar encoder")
		}
		return &boundedPlanarEncoder{YCbCrEncoder: e}, nil
	}, nil
}

type boundedPlanarEncoder struct{ h264.YCbCrEncoder }

func (e *boundedPlanarEncoder) EncodeYCbCr(ctx context.Context, p *image.YCbCr, reset bool) ([]byte, error) {
	call, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	return e.YCbCrEncoder.EncodeYCbCr(call, p, reset)
}

func verifyRange(ctx context.Context, ef h264.YCbCrEncoderFactory, df h264.YCbCrDecoderFactory) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, data := range [][]byte{rangeFull, rangeLimited} {
		d, err := df(ctx)
		if err != nil {
			if d != nil {
				_ = d.Close()
			}
			return err
		}
		if d == nil {
			return fmt.Errorf("hwcodec: missing probe decoder")
		}
		got, err := d.Decode(ctx, data)
		if err == nil {
			err = checkRangePicture(got, rangePicture(0), 3)
		}
		closeErr := d.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	e, err := ef(ctx, image.Pt(256, 256))
	if err != nil {
		if e != nil {
			_ = e.Close()
		}
		return err
	}
	if e == nil {
		return fmt.Errorf("hwcodec: missing probe encoder")
	}
	defer e.Close()
	d, err := df(ctx)
	if err != nil {
		if d != nil {
			_ = d.Close()
		}
		return err
	}
	if d == nil {
		return fmt.Errorf("hwcodec: missing probe decoder")
	}
	defer d.Close()
	for i, phase := range []int{0, 2} {
		p := rangePicture(phase)
		au, err := e.EncodeYCbCr(ctx, p, i == 0)
		if err != nil {
			return err
		}
		got, err := d.Decode(ctx, au)
		if err != nil {
			return err
		}
		if err = checkRangePicture(got, p, 6); err != nil {
			return err
		}
	}
	return nil
}
