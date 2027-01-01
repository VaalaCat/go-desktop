package hwcodec

import (
	"context"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/h264"
)

type rangeEncoder struct{}

func (rangeEncoder) EncodeYCbCr(_ context.Context, p *image.YCbCr, reset bool) ([]byte, error) {
	if reset {
		return []byte{0}, nil
	}
	return []byte{2}, nil
}
func (rangeEncoder) Close() error { return nil }

type rangeDecoder struct {
	shift      bool
	badEncoder bool
}

func (d rangeDecoder) Decode(_ context.Context, au []byte) (*image.YCbCr, error) {
	phase := 0
	if len(au) == 1 {
		phase = int(au[0])
		if d.badEncoder {
			phase = 0
		}
	}
	p := rangePicture(phase)
	if d.shift {
		for i, v := range p.Y {
			p.Y[i] = byte(16 + int(v)*219/255)
		}
	}
	return p, nil
}
func (rangeDecoder) Close() error { return nil }

func TestRangeProbeRejectsRangeConversionAndDelayedPictures(t *testing.T) {
	ef := func(context.Context, image.Point) (h264.YCbCrEncoder, error) { return rangeEncoder{}, nil }
	for _, tc := range []struct {
		name string
		d    rangeDecoder
		ok   bool
	}{
		{"valid", rangeDecoder{}, true},
		{"limited-conversion", rangeDecoder{shift: true}, false},
		{"stale-second-picture", rangeDecoder{badEncoder: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			df := func(context.Context) (h264.YCbCrDecoder, error) { return tc.d, nil }
			if err := verifyRange(t.Context(), ef, df); (err == nil) != tc.ok {
				t.Fatal(err)
			}
		})
	}
}

func TestRangeFixturesAreBaseline(t *testing.T) {
	for _, au := range [][]byte{rangeFull, rangeLimited} {
		if e := h264.ValidateStart(au); e != nil {
			t.Fatal(e)
		}
	}
}
