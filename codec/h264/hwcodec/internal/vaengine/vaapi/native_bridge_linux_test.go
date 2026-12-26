//go:build linux && !android

package vaapi

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/vaapi/sys"
	vaalmedia "github.com/VaalaCat/go-desktop/media"
	media "github.com/shibukawa/hwmediacodec/mediaformat"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
	"io"
	"os"
	"sync"
	"testing"
)

// Optional isolated fake VA driver fixture, never installed or used by the
// production SDK. It validates native libva ABI and surface ownership, not
// compression correctness or physical hardware acceleration.
func TestDirectBridgeFakeDriver(t *testing.T) {
	if os.Getenv("GO_DESKTOP_OWNED_FAKE_VA") != "1" {
		t.Skip("requires explicit isolated fake driver")
	}
	if e := sys.Load(); e != nil {
		t.Fatal(e)
	}
	fd, e := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer fd.Close()
	d := sys.GetDisplayDRM(int32(fd.Fd()))
	if d == 0 {
		t.Fatal("fake VA display")
	}
	var major, minor int32
	if st := sys.Initialize(d, &major, &minor); st != 0 {
		t.Fatalf("fake VA init %x", st)
	}
	defer sys.Terminate(d)
	ctx := context.Background()
	enc, e := NewNativeH264(d, 320, 180, 30, 500000, 60)
	if e != nil {
		t.Fatal(e)
	}
	// Feed native surfaces directly from actual decode driver writes to the
	// encoder on the same display; no pixel image API is called.
	dec, e := NewNativeH264Decoder(d)
	if e != nil {
		t.Fatal(e)
	}
	f, e := os.Open("../../../testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	r := annexb.NewReader(f, media.H264)
	var pics []NativePicture
	for i := 0; i < 2; i++ {
		au, e := r.Next()
		if e != nil {
			t.Fatal(e)
		}
		if e = dec.Send(ctx, au, int64(i)); e != nil {
			t.Fatal(e)
		}
		p, e := dec.ReceiveNative(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if p.Width != 320 || p.Height != 180 || p.PTS != int64(i) {
			t.Fatalf("bad native picture %+v", p)
		}
		pics = append(pics, p)
		packet, e := enc.Encode(ctx, p.ID, int64(i*3000), i == 0)
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			if e = h264.ValidateStart(packet); e != nil {
				t.Fatal(e)
			}
		}
	}
	if e = enc.Close(); e != nil {
		t.Fatal(e)
	}
	if pics[0].ID == pics[1].ID {
		t.Fatal("decoder reused retained native surface")
	}
	if e = dec.Close(); e == nil {
		t.Fatal("decoder destroyed live native surface")
	}
	var wg sync.WaitGroup
	for _, p := range pics {
		wg.Add(1)
		go func() { defer wg.Done(); p.Release(); p.Release() }()
	}
	wg.Wait()
	if e = dec.Close(); e != nil {
		t.Fatal(e)
	}
	t.Log("PASS direct external VA surface encoder, native decoder leases and borrowed-display lifetime through actual libva/fake driver (no GPU)")
}

func TestDirectMultiCodecFakeDriver(t *testing.T) {
	if os.Getenv("GO_DESKTOP_OWNED_FAKE_VA") != "1" {
		t.Skip("requires explicit isolated fake driver")
	}
	if e := sys.Load(); e != nil {
		t.Fatal(e)
	}
	fd, e := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer fd.Close()
	d := sys.GetDisplayDRM(int32(fd.Fd()))
	if d == 0 {
		t.Fatal("fake VA display")
	}
	var major, minor int32
	if st := sys.Initialize(d, &major, &minor); st != 0 {
		t.Fatalf("fake VA init %x", st)
	}
	defer sys.Terminate(d)
	ctx := context.Background()
	for _, format := range []vaalmedia.Codec{vaalmedia.H265, vaalmedia.AV1} {
		t.Run(string(format), func(t *testing.T) {
			var au [][]byte
			if format == vaalmedia.H265 {
				f, e := os.Open("../../../../../../protocol/scrcpy/testdata/source.h265")
				if e != nil {
					t.Fatal(e)
				}
				defer f.Close()
				r := annexb.NewReader(f, media.HEVC)
				for {
					data, e := r.Next()
					if e == io.EOF {
						break
					}
					if e != nil {
						t.Fatal(e)
					}
					au = append(au, data)
				}
			} else {
				data, e := os.ReadFile("../../../../../../protocol/scrcpy/testdata/source.av1")
				if e != nil {
					t.Fatal(e)
				}
				au = [][]byte{data[:988], data[988:]}
			}
			if len(au) != 2 {
				t.Fatal("fixture AUs")
			}
			dec, e := NewNativeVideoDecoder(d, format, 1000000)
			if e != nil {
				t.Fatal(e)
			}
			enc, e := NewNativeVideoEncoder(d, vaalmedia.H265, 160, 96, 30, 500000, 60, 1000000)
			if e != nil {
				t.Fatal(e)
			}
			var pictures []NativePicture
			for i, data := range au {
				if e = dec.Send(ctx, data, int64(i)*500000); e != nil {
					t.Fatal(e)
				}
				p, e := dec.ReceiveNative(ctx)
				if e != nil {
					t.Fatal(e)
				}
				if p.Width != 160 || p.Height != 96 || p.PTS != int64(i)*500000 {
					t.Fatal("native decoded geometry/timing")
				}
				pictures = append(pictures, p)
				packet, e := enc.EncodePacket(ctx, p.ID, p.PTS, i == 0)
				if e != nil {
					t.Fatal(e)
				}
				if len(packet.Data) == 0 || packet.Keyframe != (i == 0) {
					t.Fatal("bad direct HEVC encode output")
				}
			}
			if pictures[0].ID == pictures[1].ID {
				t.Fatal("outstanding picture was reused")
			}
			if e = dec.Close(); e == nil {
				t.Fatal("native surface lease destroyed")
			}
			for _, p := range pictures {
				p.Release()
				p.Release()
			}
			if e = enc.Close(); e != nil {
				t.Fatal(e)
			}
			if e = dec.Close(); e != nil {
				t.Fatal(e)
			}
		})
	}
	t.Log("PASS direct HEVC/AV1 hardware decode surface leases -> direct HEVC encode; actual VA ABI simulated driver, no CPU picture mapping")
}
