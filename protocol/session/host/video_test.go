package host

import (
	"bytes"
	"context"
	"errors"
	"image"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	native "github.com/VaalaCat/go-desktop/protocol/session"
)

type videoFixture struct {
	surface    *frame.Surface
	reads, cpu atomic.Uint64
}

func (f *videoFixture) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	f.cpu.Add(1)
	return frame.Frame{}, nil, errors.New("CPU capture not permitted")
}
func (f *videoFixture) SnapshotSurface(context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	s, e := f.surface.Retain()
	return frame.SurfaceFrame{Surface: s, Sequence: f.reads.Add(1)}, nil, e
}

type fixtureEncoder struct{ data []byte }

func (f fixtureEncoder) EncodeSurface(_ context.Context, _ frame.SurfaceFrame, _ bool) ([]byte, error) {
	return f.data, nil
}
func (f fixtureEncoder) Close() error { return nil }

func TestVideoHostPreservesPacketBackpressure(t *testing.T) {
	synctest.Test(t, testVideoHostPreservesPacketBackpressure)
}

func testVideoHostPreservesPacketBackpressure(t *testing.T) {
	data, e := os.ReadFile("../../../codec/h264/hwcodec/testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	source := &videoFixture{}
	source.surface, e = frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Size: image.Pt(320, 180), Format: frame.SurfaceNV12}, 42, nil, func() {})
	if e != nil {
		t.Fatal(e)
	}
	defer source.surface.Close()
	peer, ctx, e := newSession(83, 100000, true, Options{})
	if e != nil {
		t.Fatal(e)
	}
	peer.status = Ready
	defer peer.Close()
	done := make(chan error, 1)
	go func() {
		done <- native.NewServer(source, native.ServerConfig{TrustedStream: true, NativeVideoOnly: true, VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) { return fixtureEncoder{data}, nil }}).ServeConn(ctx, peer.stream)
	}()
	client, e := NewVideoClient(101, 100000, true, Options{})
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	until := onChangePump(t, peer, client)
	until("first encoded video packet", func() bool { _, ok := client.VideoInfo(); return ok })
	i, e := client.CopyVideo(nil)
	if !errors.Is(e, io.ErrShortBuffer) || i.Sequence != 1 || !i.Reset || i.Bytes != len(data) {
		t.Fatalf("query consumed or invalid: %+v %v", i, e)
	}
	// Pump the prefetched reply through the transport without consuming the first packet.
	until("prefetched video", func() bool { return source.reads.Load() >= 2 })
	synctest.Wait()
	if reads := source.reads.Load(); reads != 2 {
		t.Fatalf("unconsumed video advanced source to %d (window is 2)", reads)
	}
	dst := make([]byte, i.Bytes)
	p, e := client.CopyVideo(dst)
	if e != nil || p != i || !bytes.Equal(dst, data) {
		t.Fatal("first packet mismatch", p, e)
	}
	until("next encoded video packet", func() bool { _, ok := client.VideoInfo(); return ok })
	second, e := client.TakeVideo()
	if e != nil || second.Sequence != 2 || second.Reset || !bytes.Equal(second.AnnexB, data) {
		t.Fatalf("next packet %+v %v", second, e)
	}
	if source.cpu.Load() != 0 || client.FrameInfo().Sequence != 0 {
		t.Fatal("video path requested CPU frame")
	}
	client.Close()
	peer.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("server did not close")
	}
}
func TestVideoHostNoFallbackWhenUnavailable(t *testing.T) {
	peer, e := NewServer(83, 10000, 32, 32, true, Options{Cursor: true})
	if e != nil {
		t.Fatal(e)
	}
	defer peer.Close()
	c, e := NewVideoClient(101, 10000, true, Options{Cursor: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	pumpHost(t, peer, c, func() bool { st, _, _ := c.State(); return st == Failed || st == Closed })
	st, _, err := c.State()
	if st != Failed || !errors.Is(err, native.ErrUnsupported) {
		t.Fatalf("unexpected state %d %v", st, err)
	}
}
