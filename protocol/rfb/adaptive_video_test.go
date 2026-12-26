package rfb

import (
	"context"
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

// A deterministic stand-in tests protocol selection/repair, not actual
// H264 compression quality; real FFmpeg codec fixture lives in video_test.
type hybridEncoder struct{ calls *atomic.Int32 }

func (e hybridEncoder) Encode(context.Context, frame.Frame, bool) ([]byte, error) {
	e.calls.Add(1)
	return []byte{0, 0, 1, 0x67, 66, 0, 0, 1, 0x68, 0, 0, 1, 0x65, 1, 2}, nil
}
func (hybridEncoder) Close() error { return nil }

type hybridDecoder struct{ size image.Point }

func (d hybridDecoder) Decode(context.Context, []byte) (*frame.Buffer, error) {
	b, e := frame.New(d.size.X, d.size.Y, 0)
	if e != nil {
		return nil, e
	}
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i] = 99
		b.Pix[i+3] = 255
	}
	return b, nil
}
func (hybridDecoder) Close() error { return nil }
func TestAdaptiveVideoKeepsTextLosslessAndRepairsIdle(t *testing.T) {
	src := picture(128, 96)
	var calls atomic.Int32
	cfg := ServerConfig{AllowNone: true, H264Encoder: func(context.Context, image.Point) (h264.Encoder, error) { return hybridEncoder{&calls}, nil }, AdaptiveVideo: &AdaptiveVideoPolicy{EnterFraction: .30, ExitFraction: .15, EnterFrames: 2, IdleRepair: 40 * time.Millisecond}}
	s := connectTest(t, src, ClientConfig{AllowNone: true, H264Decoder: func(_ context.Context, size image.Point) (h264.Decoder, error) { return hybridDecoder{size}, nil }}, cfg, false)
	assertPixels(t, src, request(t, s.c, src.Bounds(), false).Buffer)
	if calls.Load() != 0 {
		t.Fatal("initial UI must be lossless")
	}
	p := src.Clone()
	p.Pix[0] ^= 255
	s.d.Publish(p)
	assertPixels(t, p, request(t, s.c, p.Bounds(), true).Buffer)
	if calls.Load() != 0 {
		t.Fatal("sparse UI video")
	}
	dense := func(base *frame.Buffer) *frame.Buffer {
		b := base.Clone()
		for i := 0; i < len(b.Pix); i += 4 {
			b.Pix[i] ^= 255
			b.Pix[i+1] ^= 255
		}
		return b
	}
	a := dense(p)
	s.d.Publish(a)
	assertPixels(t, a, request(t, s.c, a.Bounds(), true).Buffer)
	if calls.Load() != 0 {
		t.Fatal("single dense frame should not start video")
	}
	b := dense(a)
	s.d.Publish(b)
	u := request(t, s.c, b.Bounds(), true)
	if calls.Load() != 1 || u.Buffer.Pix[0] != 99 {
		t.Fatal("sustained dense motion did not negotiate video")
	}
	begin := time.Now()
	u = request(t, s.c, b.Bounds(), true)
	assertPixels(t, b, u.Buffer)
	if calls.Load() != 1 || time.Since(begin) < 20*time.Millisecond {
		t.Fatal("idle lossless repair did not happen")
	}
}
