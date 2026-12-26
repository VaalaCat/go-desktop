package session

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"os"
	"sync/atomic"
	"testing"
)

type decoderFixture struct {
	size             image.Point
	released, closed *atomic.Int32
}

func (d *decoderFixture) DecodeSurface(context.Context, []byte) (frame.SurfaceFrame, error) {
	s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Size: d.size, Format: frame.SurfaceNV12}, uintptr(7), nil, func() { d.released.Add(1) })
	return frame.SurfaceFrame{Surface: s}, e
}
func (d *decoderFixture) Close() error { d.closed.Add(1); return nil }
func TestVideoDecoderOwnsContextNotLease(t *testing.T) {
	ctx := context.Background()
	data, e := os.ReadFile("../../codec/h264/hwcodec/testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	var release, closeCount atomic.Int32
	d := VideoDecoder{Factory: func(_ context.Context, size image.Point) (h264.SurfaceDecoder, error) {
		return &decoderFixture{size, &release, &closeCount}, nil
	}}
	p := VideoPacket{Size: image.Pt(320, 180), Sequence: 1, Reset: true, AnnexB: data}
	f, e := d.Decode(ctx, p)
	if e != nil || f.Sequence != 1 {
		t.Fatal(f, e)
	}
	p.Sequence = 2
	p.Reset = false
	second, e := d.Decode(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.Decode(ctx, p); e == nil {
		t.Fatal("stale video accepted")
	}
	p.Sequence = 3
	p.Reset = true
	third, e := d.Decode(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	if closeCount.Load() != 1 || release.Load() != 0 {
		t.Fatal("reset released retained frame")
	}
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	if _, e = f.Surface.Desc(); e != nil {
		t.Fatal("decoder close invalidated frame lease")
	}
	f.Close()
	second.Close()
	third.Close()
	if release.Load() != 3 || closeCount.Load() != 2 {
		t.Fatal(release.Load(), closeCount.Load())
	}
}

func TestVisualDecoderRepairRetainsOutstandingSurface(t *testing.T) {
	key, _ := testAU(t)
	size := image.Pt(320, 180)
	var releases, closes atomic.Int32
	d := VisualDecoder{Factory: func(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
		return &decoderFixture{size, &releases, &closes}, nil
	}}
	video, err := d.Decode(context.Background(), VisualUpdate{Mode: VisualH264, Reset: true, Video: VideoPacket{Size: size, Sequence: 2, Reset: true, AnnexB: key}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := frame.New(size.X, size.Y, 0)
	exact, err := d.Decode(context.Background(), VisualUpdate{Mode: VisualLossless, Reset: true, Frame: frame.Frame{Buffer: b, Sequence: 2}})
	if err != nil || exact.Frame.Buffer != b || closes.Load() != 1 || releases.Load() != 0 {
		t.Fatal(err, closes.Load(), releases.Load())
	}
	if _, err = video.Surface.Surface.Desc(); err != nil {
		t.Fatal(err)
	}
	video.Close()
	if releases.Load() != 1 {
		t.Fatal(releases.Load())
	}
	d.Close()
}
