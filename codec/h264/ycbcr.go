package h264

import (
	"context"
	"image"
)

// YCbCrDecoder decodes a H.264 access unit into native 8-bit planar 4:2:0
// samples. This is intentionally distinct from the BGRA or native Surface
// contracts. RDP AVC444 carries packed chroma in 4:2:0 pictures: converting
// through RGB or changing sample ranges would corrupt that representation.
// Decoder preserves the source sample values, frame order and origin (0,0).
// Returned planes are borrowed until the next Decode or Close, nil is allowed
// when a valid input carries only parameter sets and no picture.
type YCbCrDecoder interface {
	Decode(context.Context, []byte) (*image.YCbCr, error)
	Close() error
}

// YCbCrDecoderFactory creates a decoder for a single independently coded
// video stream. The encoded stream determines dimensions.
type YCbCrDecoderFactory func(context.Context) (YCbCrDecoder, error)

// YCbCrEncoder consumes exact origin-zero planar 8-bit 4:2:0 samples.
// The caller retains ownership until EncodeYCbCr returns. Implementations
// must not round-trip through RGB or remap sample range (RDP AVC444 uses
// packed component pictures), delay or reorder results. As with ordinary
// H264 coding, quantization is lossy. Reset starts an independent IDR AU.
type YCbCrEncoder interface {
	EncodeYCbCr(context.Context, *image.YCbCr, bool) ([]byte, error)
	Close() error
}
type YCbCrEncoderFactory func(context.Context, image.Point) (YCbCrEncoder, error)
