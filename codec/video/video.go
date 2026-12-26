// Package video provides a transport-neutral multi-codec contract. A
// codec provider is explicit and optional; the core never loads a native
// library, starts a process, or assumes that a device supports a codec.
package video

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

var (
	ErrUnsupported  = errors.New("video: unsupported codec or output mode")
	ErrAgain        = errors.New("video: backpressure or no picture available")
	ErrClosed       = errors.New("video: closed")
	ErrNeedKeyframe = errors.New("video: keyframe required")
)

const DefaultTimeScale uint32 = 90000
const DefaultMaxSampleBytes = 16 << 20
const MaxLeases = 8

// Capability describes a provider's probe result. Hardware is true only if
// the backend reports hardware; WebCodecs may implement a codec in software.
type Capability struct {
	Codec                                                media.Codec
	Backend                                              string
	Decode, Encode, NativeDecode, NativeEncode, Hardware bool
	// NativeRegionEncode means system-backed cropping before encoding, without CPU readback.
	NativeRegionEncode bool
	// NativeOnly is a backend capability entry for native surfaces, not CPU pixels.
	NativeOnly bool
	MaxSize    image.Point
}

// DecoderConfig negotiates one track. Size may be empty for dynamically
// sized streams; nonempty Size is a strict maximum/expected coded picture.
type DecoderConfig struct {
	Codec                                  media.Codec
	Size                                   image.Point
	TimeScale                              uint32
	MaxSampleBytes, MaxPixels, MaxPictures int
	Native                                 bool
}

func validCodec(c media.Codec) bool {
	return c == media.H264 || c == media.H265 || c == media.AV1 || c == media.VP8 || c == media.VP9
}
func validSize(s image.Point, max int) bool {
	return s.X > 0 && s.Y > 0 && s.X <= 65535 && s.Y <= 65535 && int64(s.X)*int64(s.Y) <= int64(max)
}
func (c DecoderConfig) Normalize() (DecoderConfig, error) {
	if !validCodec(c.Codec) {
		return c, ErrUnsupported
	}
	if c.TimeScale == 0 {
		c.TimeScale = DefaultTimeScale
	}
	if c.MaxSampleBytes == 0 {
		c.MaxSampleBytes = DefaultMaxSampleBytes
	}
	if c.MaxPixels == 0 {
		c.MaxPixels = frame.DefaultMaxPixels
	}
	if c.MaxPictures == 0 {
		c.MaxPictures = 4
	}
	if c.TimeScale > math.MaxInt32 || c.MaxSampleBytes < 1 || c.MaxSampleBytes > 64<<20 || c.MaxPixels < 1 || c.MaxPixels > frame.DefaultMaxPixels || c.MaxPictures < 1 || c.MaxPictures > MaxLeases || c.Size != (image.Point{}) && !validSize(c.Size, c.MaxPixels) {
		return c, fmt.Errorf("video: invalid decoder configuration")
	}
	return c, nil
}

type EncoderConfig struct {
	Codec                                     media.Codec
	Size                                      image.Point
	TimeScale                                 uint32
	FPS                                       float64
	Bitrate, KeyframeInterval, MaxSampleBytes int
	Native                                    bool
	// SourceSize/Region opt into native cropping. Size is the encoded picture.
	SourceSize image.Point
	Region     image.Rectangle
}

func (c EncoderConfig) Normalize() (EncoderConfig, error) {
	if !validCodec(c.Codec) {
		return c, ErrUnsupported
	}
	if c.TimeScale == 0 {
		c.TimeScale = DefaultTimeScale
	}
	if c.FPS == 0 {
		c.FPS = 30
	}
	if c.Bitrate == 0 {
		c.Bitrate = 4000000
	}
	if c.KeyframeInterval == 0 {
		c.KeyframeInterval = 60
	}
	if c.MaxSampleBytes == 0 {
		c.MaxSampleBytes = DefaultMaxSampleBytes
	}
	if c.SourceSize != (image.Point{}) || !c.Region.Empty() {
		if !c.Native || !validSize(c.SourceSize, frame.DefaultMaxPixels) || c.Region.Empty() || c.Region.Size() != c.Size || !c.Region.In(image.Rectangle{Max: c.SourceSize}) {
			return c, fmt.Errorf("video: invalid native crop geometry")
		}
	}
	if !validSize(c.Size, frame.DefaultMaxPixels) || c.TimeScale > math.MaxInt32 || math.IsNaN(c.FPS) || math.IsInf(c.FPS, 0) || c.FPS < 1 || c.FPS > 120 || ValidateBitrate(c.Bitrate) != nil || c.KeyframeInterval < 1 || c.KeyframeInterval > 10000 || c.MaxSampleBytes < 1 || c.MaxSampleBytes > 64<<20 {
		return c, fmt.Errorf("video: invalid encoder configuration")
	}
	return c, nil
}

// Picture owns a read-only CPU or native GPU lease. Close it when rendering
// and asynchronous consumers have finished. The provider must not reuse
// the frame while leased. Picture must not be copied by value.
type Picture struct {
	Buffer    *frame.Buffer
	Surface   *frame.Surface
	PTS       int64
	TimeScale uint32
	once      sync.Once
	release   func()
}

func NewPixels(b *frame.Buffer, pts int64, timescale uint32, release func()) (*Picture, error) {
	if timescale == 0 || b == nil || b.Validate(0) != nil || release == nil {
		return nil, fmt.Errorf("video: invalid pixel lease")
	}
	return &Picture{Buffer: b, PTS: pts, TimeScale: timescale, release: release}, nil
}
func NewSurface(s *frame.Surface, pts int64, timescale uint32, release func()) (*Picture, error) {
	if timescale == 0 || s == nil || release == nil {
		return nil, fmt.Errorf("video: invalid surface lease")
	}
	d, e := s.Desc()
	if e != nil || d.Validate() != nil {
		return nil, fmt.Errorf("video: invalid surface")
	}
	return &Picture{Surface: s, PTS: pts, TimeScale: timescale, release: func() { _ = s.Close(); release() }}, nil
}
func (p *Picture) Close() error {
	if p == nil {
		return nil
	}
	p.once.Do(func() {
		if p.release != nil {
			p.release()
		}
	})
	return nil
}

type Input struct {
	Buffer        *frame.Buffer
	Surface       *frame.Surface
	PTS           int64
	TimeScale     uint32
	ForceKeyframe bool
}

func (i Input) Validate(c EncoderConfig) error {
	if i.TimeScale != c.TimeScale {
		return fmt.Errorf("video: timestamp scale mismatch")
	}
	if c.Native {
		if i.Surface == nil || i.Buffer != nil {
			return ErrUnsupported
		}
		d, e := i.Surface.Desc()
		size := c.Size
		if c.SourceSize != (image.Point{}) {
			size = c.SourceSize
		}
		if e != nil || d.Size != size {
			return fmt.Errorf("video: invalid native input geometry")
		}
		return nil
	}
	if i.Surface != nil || i.Buffer == nil || i.Buffer.Validate(0) != nil || i.Buffer.Bounds().Size() != c.Size {
		return fmt.Errorf("video: invalid CPU input geometry")
	}
	return nil
}

// Send accepts one owned-by-caller access unit until return. Configuration
// never emits a picture. Discontinuity abandons old output. ErrAgain means
// the input was not consumed; receive/release outstanding pictures then retry.
// Receive is nonblocking, yielding ErrAgain if no output is ready, io.EOF
// after Flush drains. Single calling goroutine; Picture.Close is concurrent safe.
type Decoder interface {
	Send(context.Context, media.Sample) error
	Receive(context.Context) (*Picture, error)
	Flush(context.Context) error
	Close() error
}
type Encoder interface {
	Send(context.Context, Input) error
	Receive(context.Context) (media.Sample, error)
	Flush(context.Context) error
	Close() error
}
type Provider interface {
	Probe(context.Context) ([]Capability, error)
	OpenDecoder(context.Context, DecoderConfig) (Decoder, error)
	OpenEncoder(context.Context, EncoderConfig) (Encoder, error)
}
