//go:build darwin

package hwcodec

import (
	"context"
	"errors"
	"image"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

func assertNativePicture(t *testing.T, ctx context.Context, p *video.Picture, size image.Point, pts int64) {
	t.Helper()
	if p == nil || p.Buffer != nil || p.Surface == nil || p.PTS != pts || p.TimeScale != 90000 {
		t.Fatal("wrong native picture or timing")
	}
	if e := p.Surface.Use(ctx, func(d frame.SurfaceDesc, h any) error {
		pb, ok := h.(CVPixelBuffer)
		if !ok || pb.PixelBuffer == 0 || pb.IOSurface == 0 || d.Kind != frame.SurfaceCVPixelBuffer || d.Format != frame.SurfaceNV12 || d.Size != size {
			return errors.New("unexpected IOSurface NV12 descriptor")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}

// Requires a real Darwin hardware VideoToolbox implementation. This operates
// only on committed synthetic fixtures, not the system display or clipboard.
// It verifies codec/lease execution without mapping any decoded pixels.
func TestDarwinNativeVideoFixtures(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_DARWIN_NATIVE_VIDEO") != "1" {
		t.Skip("opt in on Darwin hardware with GO_DESKTOP_TEST_DARWIN_NATIVE_VIDEO=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	caps, e := ProbeDarwinNativeVideo(ctx)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("native VideoToolbox capabilities: %+v", caps)
	supported := map[media.Codec]video.Capability{}
	for _, c := range caps {
		supported[c.Codec] = c
	}
	var source *video.Picture
	var sourceSize image.Point
	defer func() {
		if source != nil {
			_ = source.Close()
		}
	}()
	for _, codec := range []media.Codec{media.H264, media.H265, media.AV1} {
		cap := supported[codec]
		if !cap.NativeDecode {
			t.Logf("%s native decode unavailable; not attempted", codec)
			continue
		}
		t.Run(string(codec)+"-decode", func(t *testing.T) {
			size := image.Pt(160, 96)
			var a, b []byte
			if codec == media.AV1 {
				f, e := os.ReadFile("../../../protocol/scrcpy/testdata/source.av1")
				if e != nil {
					t.Fatal(e)
				}
				if len(f) != 1781 {
					t.Fatal("fixture changed")
				}
				a, b = f[:988], f[988:]
			} else {
				a, b = vtFixtureAUs(t, codec)
				if codec == media.H264 {
					size = image.Pt(320, 180)
				}
			}
			d, e := OpenDarwinNativeVideoDecoder(ctx, video.DecoderConfig{Codec: codec, Size: size, Native: true, MaxPictures: 2})
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			sample := func(data []byte, pts int64, key bool) media.Sample {
				return media.Sample{Codec: codec, Data: data, PTS: pts, TimeScale: 90000, Keyframe: key}
			}
			if e = d.Send(ctx, sample(a, 3000, true)); e != nil {
				t.Fatal(e)
			}
			if e = d.Send(ctx, sample(b, 6000, false)); !errors.Is(e, video.ErrAgain) {
				t.Fatal("pending picture backpressure", e)
			}
			p, e := d.Receive(ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer func() {
				if p != nil {
					_ = p.Close()
				}
			}()
			assertNativePicture(t, ctx, p, size, 3000)
			if e = d.Send(ctx, sample(b, 6000, false)); e != nil {
				t.Fatal(e)
			}
			q, e := d.Receive(ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer q.Close()
			assertNativePicture(t, ctx, q, size, 6000)
			if e = d.Close(); e != nil {
				t.Fatal(e)
			}
			assertNativePicture(t, ctx, p, size, 3000)
			assertNativePicture(t, ctx, q, size, 6000)
			if source == nil {
				source = p
				sourceSize = size
				p = nil
			}
			t.Logf("%s native decoder returned two IOSurface NV12 leases, both usable after close", codec)
		})
	}
	if source == nil {
		t.Fatal("no native decoder source available for fixture")
	}
	for _, codec := range []media.Codec{media.H264, media.H265} {
		cap := supported[codec]
		if !cap.NativeEncode {
			t.Logf("%s native encode unavailable; not attempted", codec)
			continue
		}
		for _, roi := range []bool{false, true} {
			if roi && !cap.NativeRegionEncode {
				continue
			}
			name := string(codec) + "-encode"
			if roi {
				name += "-roi"
			}
			t.Run(name, func(t *testing.T) {
				cfg := video.EncoderConfig{Codec: codec, Size: sourceSize, Native: true, Bitrate: 2_000_000}
				if roi {
					cfg.SourceSize = sourceSize
					cfg.Region = image.Rect(16, 16, sourceSize.X-16, sourceSize.Y-16)
					cfg.Size = cfg.Region.Size()
				}
				enc, e := OpenDarwinNativeVideoEncoder(ctx, cfg)
				if e != nil {
					t.Fatal(e)
				}
				defer enc.Close()
				packets := make([]media.Sample, 0, 2)
				for _, pts := range []int64{3000, 6000} {
					if e = enc.Send(ctx, video.Input{Surface: source.Surface, PTS: pts, TimeScale: 90000, ForceKeyframe: pts == 3000}); e != nil {
						t.Fatal(e)
					}
					p, e := enc.Receive(ctx)
					if e != nil {
						t.Fatal(e)
					}
					if p.PTS != pts || p.Codec != codec || len(p.Data) == 0 || pts == 3000 && !p.Keyframe {
						t.Fatal("invalid native packet")
					}
					packets = append(packets, p)
				}
				if cap.NativeDecode {
					dec, e := OpenDarwinNativeVideoDecoder(ctx, video.DecoderConfig{Codec: codec, Size: cfg.Size, Native: true})
					if e != nil {
						t.Fatal(e)
					}
					defer dec.Close()
					for _, p := range packets {
						if e = dec.Send(ctx, p); e != nil {
							t.Fatal(e)
						}
						pic, e := dec.Receive(ctx)
						if e != nil {
							t.Fatal(e)
						}
						assertNativePicture(t, ctx, pic, cfg.Size, p.PTS)
						_ = pic.Close()
					}
				}
				t.Logf("%s native encode roi=%t: packet bytes %d,%d; no CPU pixels requested", codec, roi, len(packets[0].Data), len(packets[1].Data))
			})
		}
	}
}
