package host

import (
	"bytes"
	"errors"
	"image"
	"io"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/protocol/session/host/testdata/multicodecfixture"
)

func TestMultiCodecHostRealPeer(t *testing.T) {
	data, e := os.ReadFile("../../scrcpy/testdata/source.av1")
	if e != nil {
		t.Fatal(e)
	}
	src, e := multicodecfixture.NewSource()
	if e != nil {
		t.Fatal(e)
	}
	defer src.Surface.Close()
	peer, ctx, e := newSession(83, 100000, true, Options{})
	if e != nil {
		t.Fatal(e)
	}
	peer.status = Ready
	defer peer.Close()
	done := make(chan error, 1)
	go func() { done <- native.NewServer(src, multicodecfixture.Config(data, nil)).ServeConn(ctx, peer.stream) }()
	codecs := []media.Codec{media.VP9, media.AV1}
	c, e := NewVideoClient(101, 100000, true, Options{VideoCodecs: codecs})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	codecs[1] = media.VP8 // session owns independent list
	pumpHost(t, peer, c, func() bool { _, ok := c.VideoInfo(); return ok })
	if _, e = c.CopyVideo(nil); !errors.Is(e, native.ErrUnsupported) {
		t.Fatal("legacy API accepted modern handle", e)
	}
	i, e := c.CopyVideoV2(nil)
	if !errors.Is(e, io.ErrShortBuffer) || i.Codec != media.AV1 || i.Sequence != 1 || !i.Keyframe || !i.Reset || i.PTS != 0 || i.TimeScale != 90000 || i.ConfigBytes != multicodecfixture.ConfigLen || i.Bytes != multicodecfixture.FirstLen {
		t.Fatalf("bad metadata %+v %v", i, e)
	}
	dst := make([]byte, i.Bytes)
	got, e := c.CopyVideoV2(dst)
	if e != nil || got != i || !bytes.Equal(dst, data[:multicodecfixture.FirstLen]) {
		t.Fatal("wrong payload", got, e)
	}
	pumpHost(t, peer, c, func() bool { _, ok := c.VideoInfo(); return ok })
	p, e := c.TakeVideo()
	if e != nil || p.Codec != media.AV1 || p.Sequence != 2 || p.Keyframe || p.Reset || p.PTS != 9000 || p.TimeScale != 90000 || len(p.Config) != 0 || len(p.AnnexB) != 0 || !bytes.Equal(p.Payload(), data[multicodecfixture.FirstLen:]) {
		t.Fatal("wrong second packet", p, e)
	}
	if src.CPU.Load() != 0 {
		t.Fatal("CPU path used")
	}
	c.Close()
	peer.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("server stuck")
	}
}
func TestMultiCodecVisualCopyAtomic(t *testing.T) {
	buf, e := frame.New(6, 4, 24)
	if e != nil {
		t.Fatal(e)
	}
	for j := range buf.Pix {
		buf.Pix[j] = byte(j)
	}
	v := native.VisualUpdate{Mode: native.VisualRegion, Reset: true, Frame: frame.Frame{Buffer: buf, Sequence: 7}, Region: image.Rect(2, 0, 6, 2), Video: native.VideoPacket{Size: image.Pt(4, 2), Sequence: 7, Reset: true, Codec: media.VP9, PTS: 1200, TimeScale: 90000, Keyframe: true, Config: []byte{1, 2}, Data: []byte{3, 4, 5}}}
	// Fixture checks host atomic copy format independently of codec encoding.
	s := &Session{status: Ready, opt: Options{VideoCodecs: []media.Codec{media.VP9}}, visual: v, visualConsumed: make(chan struct{}, 1)}
	if _, e = s.CopyVisual(nil); !errors.Is(e, native.ErrUnsupported) {
		t.Fatal(e)
	}
	i, e := s.CopyVisualV3(nil)
	if !errors.Is(e, io.ErrShortBuffer) || i.FrameBytes != 96 || i.ConfigBytes != 2 || i.DataBytes != 3 || i.VideoBytes != 5 || i.Bytes != 101 || i.PTS != 1200 || i.Codec != media.VP9 {
		t.Fatalf("%+v %v", i, e)
	}
	dst := make([]byte, i.Bytes)
	got, e := s.CopyVisualV3(dst)
	if e != nil || got != i || !bytes.Equal(dst[:96], buf.Pix) || !bytes.Equal(dst[96:], []byte{1, 2, 3, 4, 5}) {
		t.Fatal(got, e)
	}
	if _, e = s.CopyVisualV3(dst); !errors.Is(e, ErrVisualPending) {
		t.Fatal(e)
	}
	if len(s.visualConsumed) != 1 {
		t.Fatal("visual credit")
	}
}
func TestMultiCodecRejectedOptions(t *testing.T) {
	for _, o := range []Options{{VideoCodecs: []media.Codec{"unknown"}}, {VideoCodecs: []media.Codec{media.VP8, media.VP8}}} {
		if c, e := NewVideoClient(128, 10000, true, o); e == nil {
			c.Close()
			t.Fatal("invalid offer accepted")
		}
	}
	if c, e := NewClient(128, 10000, true, Options{VideoCodecs: []media.Codec{media.VP8}}); e == nil {
		c.Close()
		t.Fatal("exact clients cannot offer codecs")
	}
}

func TestMultiCodecHybridRealPeer(t *testing.T) {
	data, e := os.ReadFile("../../scrcpy/testdata/source.av1")
	if e != nil {
		t.Fatal(e)
	}
	for _, region := range []bool{false, true} {
		name := "full"
		if region {
			name = "region"
		}
		t.Run(name, func(t *testing.T) {
			src := multicodecfixture.NewHybridSource(region)
			peer, ctx, e := newSession(83, 100000, true, Options{})
			if e != nil {
				t.Fatal(e)
			}
			peer.status = Ready
			defer peer.Close()
			done := make(chan error, 1)
			go func() {
				done <- native.NewServer(src, multicodecfixture.HybridConfig(data, region, nil)).ServeConn(ctx, peer.stream)
			}()
			newClient := NewHybridClient
			if region {
				newClient = NewRegionClient
			}
			c, e := newClient(101, 100000, true, Options{VideoCodecs: []media.Codec{media.VP8, media.AV1}})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			for k := 1; k <= 3; k++ {
				pumpHost(t, peer, c, func() bool { _, ok := c.VisualInfo(); return ok })
				i, e := c.CopyVisualV3(nil)
				if !errors.Is(e, io.ErrShortBuffer) || i.Sequence != uint64(k) {
					t.Fatal(i, e)
				}
				dst := make([]byte, i.Bytes)
				got, e := c.CopyVisualV3(dst)
				if e != nil || got != i {
					t.Fatal(got, e)
				}
				if k == 1 {
					if i.Mode != native.VisualLossless || i.Codec != "" || !bytes.Equal(dst, src.Frames[0].Buffer.Pix) {
						t.Fatal("initial exact", i)
					}
					continue
				}
				if i.Codec != media.AV1 || i.Reset != (k == 2) || i.Keyframe != (k == 2) || i.TimeScale != 90000 {
					t.Fatal("video metadata", i)
				}
				want := data[multicodecfixture.FirstLen:]
				if k == 2 {
					want = data[:multicodecfixture.FirstLen]
				}
				if !bytes.Equal(dst[i.FrameBytes:], want) {
					t.Fatal("wrong video bytes")
				}
				if region {
					if i.Mode != native.VisualRegion || i.RegionX != multicodecfixture.ROI.Min.X || i.RegionY != multicodecfixture.ROI.Min.Y || i.RegionWidth != 160 || i.RegionHeight != 96 || !bytes.Equal(dst[:4], src.Frames[k-1].Buffer.Pix[:4]) {
						t.Fatal("wrong ROI metadata/outside exact", i)
					}
				} else if i.Mode != native.VisualVideo {
					t.Fatal("wrong full video mode", i)
				}
			}
			c.Close()
			peer.Close()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("server stuck")
			}
		})
	}
}
