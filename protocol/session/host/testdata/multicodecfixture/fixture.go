// Package multicodecfixture is a synthetic, prerecorded AV1 encoder and
// native source used only by host tests. It does not perform real encoding.
package multicodecfixture

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

var Size = image.Pt(160, 96)

const ConfigLen = 14
const FirstLen = 988

type Source struct {
	Surface    *frame.Surface
	Reads, CPU atomic.Uint64
}

func NewSource() (*Source, error) {
	s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Size: Size, Format: frame.SurfaceNV12}, 42, nil, func() {})
	if e != nil {
		return nil, e
	}
	return &Source{Surface: s}, nil
}
func (s *Source) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	s.CPU.Add(1)
	return frame.Frame{}, nil, errors.New("fixture CPU trap")
}
func (s *Source) SnapshotSurface(context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	f, e := s.Surface.Retain()
	seq := s.Reads.Add(1)
	return frame.SurfaceFrame{Surface: f, Sequence: seq, Time: time.Unix(10, 0).Add(time.Duration(seq) * 100 * time.Millisecond)}, nil, e
}

type Provider struct {
	Data     []byte
	OnPacket func()
}

func (p Provider) Probe(context.Context) ([]video.Capability, error) {
	return []video.Capability{{Codec: media.AV1, Backend: "test-fixture", Encode: true, NativeEncode: true}}, nil
}
func (p Provider) OpenDecoder(context.Context, video.DecoderConfig) (video.Decoder, error) {
	return nil, video.ErrUnsupported
}
func (p Provider) OpenEncoder(ctx context.Context, c video.EncoderConfig) (video.Encoder, error) {
	if c.Codec != media.AV1 || c.Size != Size || len(p.Data) <= FirstLen {
		return nil, fmt.Errorf("invalid fixture negotiation")
	}
	return &enc{p: p, c: c}, nil
}

type enc struct {
	p Provider
	c video.EncoderConfig
	q []media.Sample
}

func (e *enc) Send(ctx context.Context, i video.Input) error {
	if err := i.Validate(e.c); err != nil {
		return err
	}
	if e.p.OnPacket != nil {
		e.p.OnPacket()
	}
	sample := media.Sample{Codec: media.AV1, TimeScale: e.c.TimeScale, PTS: i.PTS, Keyframe: i.ForceKeyframe, Data: e.p.Data[FirstLen:]}
	if i.ForceKeyframe {
		e.q = append(e.q, media.Sample{Codec: media.AV1, TimeScale: e.c.TimeScale, Configuration: true, Data: e.p.Data[:ConfigLen]})
		sample.Data = e.p.Data[ConfigLen:FirstLen]
	}
	e.q = append(e.q, sample)
	return nil
}
func (e *enc) Receive(context.Context) (media.Sample, error) {
	if len(e.q) == 0 {
		return media.Sample{}, video.ErrAgain
	}
	v := e.q[0]
	e.q = e.q[1:]
	return v, nil
}
func (*enc) Flush(context.Context) error { return nil }
func (*enc) Close() error                { return nil }
func Config(data []byte, onPacket func()) session.ServerConfig {
	return session.ServerConfig{TrustedStream: true, NativeVideoOnly: true, VideoNative: true, VideoProvider: Provider{Data: data, OnPacket: onPacket}, VideoCodecs: []media.Codec{media.AV1}}
}

// CPU source for actual full/ROI hybrid wire acceptance. Only the target
// video rectangle changes substantially; a separate marker outside changes
// each frame and must remain exact in ROI mode.
type HybridSource struct {
	Frames [3]frame.Frame
	Reads  atomic.Uint64
	Idle   chan struct{}
	Region bool
}

var ROI = image.Rect(64, 32, 224, 128)

func NewHybridSource(region bool) *HybridSource {
	s := &HybridSource{Region: region, Idle: make(chan struct{})}
	size := Size
	if region {
		size = image.Pt(320, 192)
	}
	for seq := 1; seq <= 3; seq++ {
		b, _ := frame.New(size.X, size.Y, 0)
		for y := 0; y < size.Y; y++ {
			for x := 0; x < size.X; x++ {
				c := [4]byte{35, 26, 20, 255}
				moving := !region || image.Pt(x, y).In(ROI)
				if moving && seq > 1 {
					z := uint32(x)*0x9e3779b9 ^ uint32(y)*0x85ebca6b ^ uint32(seq)*0xc2b2ae35
					z ^= z >> 16
					z *= 0x7feb352d
					z ^= z >> 15
					c = [4]byte{byte(z), byte(z >> 8), byte(z >> 16), 255}
				}
				if region && x < 8 && y < 8 {
					c = [4]byte{byte(seq * 30), 200, 50, 255}
				}
				copy(b.Row(y, x, 1), c[:])
			}
		}
		s.Frames[seq-1] = frame.Frame{Buffer: b, Sequence: uint64(seq), Time: time.Unix(10, 0).Add(time.Duration(seq) * 100 * time.Millisecond)}
	}
	return s
}
func (s *HybridSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return frame.Frame{}, nil, e
	}
	return s.Frames[min(s.Reads.Add(1)-1, 2)], s.Idle, nil
}
func HybridConfig(data []byte, region bool, onPacket func()) session.ServerConfig {
	p := &session.AdaptiveVideoPolicy{EnterFraction: .8, EnterFrames: 1, IdleRepair: 80 * time.Millisecond}
	if region {
		p.Region = &session.RegionVideoPolicy{MinPixels: 10000, EnterFrames: 1, MinSavings: -1}
	}
	return session.ServerConfig{TrustedStream: true, Hybrid: p, VideoProvider: Provider{Data: data, OnPacket: onPacket}, VideoCodecs: []media.Codec{media.AV1}}
}
