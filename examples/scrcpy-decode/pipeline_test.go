// Package scrcpydecode demonstrates the hardware decoder integration without
// Android orchestration, networking or presentation.
package scrcpydecode

import (
	"bytes"
	"context"
	"errors"
	"image"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/codec/video/hwcodec"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/VaalaCat/go-desktop/protocol/scrcpy"
)

type fragmented struct{ io.ReadCloser }

func (f fragmented) Read(b []byte) (int, error) { return f.ReadCloser.Read(b[:min(len(b), 17)]) }

func openFixture(t *testing.T, c media.Codec) *scrcpy.Samples {
	t.Helper()
	path := filepath.Join("../../protocol/scrcpy/testdata", "stream-v5.2-"+string(c)+".bin")
	f, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	s, e := scrcpy.OpenSamples(context.Background(), fragmented{f}, scrcpy.VideoOptions{ServerVersion: scrcpy.Version, Codec: c, ForwardDummy: true})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = s.Close() })
	if s.Codec() != c || s.DeviceName() != "fixture-device" {
		t.Fatal("handshake metadata", s.Codec(), s.DeviceName())
	}
	return s
}

func TestOfficialMultiCodecWire(t *testing.T) {
	ctx := context.Background()
	for _, c := range []media.Codec{media.H265, media.AV1} {
		t.Run(string(c), func(t *testing.T) {
			s := openFixture(t, c)
			source, e := os.ReadFile(filepath.Join("../../protocol/scrcpy/testdata", "source."+string(c)))
			if e != nil {
				t.Fatal(e)
			}
			split, configStart, configEnd := 4619, 0, 84
			if c == media.AV1 {
				split, configStart, configEnd = 988, 2, 14
			}
			first := source[:split]
			if c == media.AV1 {
				first = source[configEnd:split]
			}
			expected := [][]byte{first, source[split:], first}
			var pics, configs int
			for {
				p, e := s.Next(ctx)
				if errors.Is(e, io.EOF) {
					break
				}
				if e != nil {
					t.Fatal(e)
				}
				if p.Codec != c || p.TimeScale != 1000000 || p.HasDTS || p.TrackID != 1 || s.Session().Size != image.Pt(160, 96) {
					t.Fatal("bad sample or session", p.Codec, p.PTS, s.Session())
				}
				if p.Configuration {
					configs++
					if p.Keyframe || !p.Discontinuity || !bytes.Equal(p.Data, source[configStart:configEnd]) {
						t.Fatal("config incorrectly flagged")
					}
					continue
				}
				wantPTS := []int64{1000, 501000, 1001000}
				if pics >= len(wantPTS) || p.PTS != wantPTS[pics] || p.Keyframe != (pics != 1) || p.Discontinuity != (pics != 1) || !bytes.Equal(p.Data, expected[pics]) {
					t.Fatal("bad picture sample", pics, p.PTS)
				}
				generation := uint64(1)
				if pics == 2 {
					generation = 2
				}
				if s.Session().Generation != generation || s.Session().ClientResized != (generation == 2) {
					t.Fatal("generation", s.Session())
				}
				pics++
			}
			wantConfig := 0
			if c == media.AV1 {
				wantConfig = 2
			}
			if pics != 3 || configs != wantConfig {
				t.Fatal("wire record count", pics, configs)
			}
		})
	}
}

// The real generic hardware-provider path invokes the system libva with
// an explicitly isolated simulated driver. No mock decoder is substituted,
// and no FFmpeg subprocess or CGO is used. Its generated pixels are simulated.
func TestScrcpyToGenericHardwareDecoder(t *testing.T) {
	if os.Getenv("GO_DESKTOP_OWNED_FAKE_VA") != "1" {
		t.Skip("requires explicit isolated libva simulated driver")
	}
	ctx := context.Background()
	for _, c := range []media.Codec{media.H265, media.AV1} {
		t.Run(string(c), func(t *testing.T) {
			s := openFixture(t, c)
			dec, e := (hwcodec.Provider{}).OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: image.Pt(160, 96), TimeScale: 1000000, MaxPictures: 1})
			if e != nil {
				t.Fatal(e)
			}
			defer dec.Close()
			pictures, configs := 0, 0
			var previous []byte
			for {
				sample, e := s.Next(ctx)
				if errors.Is(e, io.EOF) {
					break
				}
				if e != nil {
					t.Fatal(e)
				}
				if e = dec.Send(ctx, sample); e != nil {
					t.Fatal("hardware send", sample.PTS, e)
				}
				if sample.Configuration {
					configs++
					if _, e = dec.Receive(ctx); !errors.Is(e, video.ErrAgain) {
						t.Fatal("configuration produced a picture", e)
					}
					continue
				}
				p, e := dec.Receive(ctx)
				if e != nil {
					t.Fatal("hardware receive", sample.PTS, e)
				}
				if p.Buffer == nil || p.Buffer.Validate(0) != nil || p.Buffer.Bounds().Size() != s.Session().Size || p.PTS != sample.PTS || p.TimeScale != sample.TimeScale {
					p.Close()
					t.Fatal("wrong decoded picture geometry/clock")
				}
				// The isolated driver paints different synthetic patterns for
				// successive pictures. This asserts actual output storage and
				// lease lifetime, not physical decoded-pixel accuracy.
				current := bytes.Clone(p.Buffer.Pix)
				if len(current) < 160*96*4 {
					p.Close()
					t.Fatal("invalid BGRA output")
				}
				if pictures == 1 && bytes.Equal(current, previous) {
					p.Close()
					t.Fatal("simulated second picture did not change")
				}
				if _, e = dec.Receive(ctx); !errors.Is(e, video.ErrAgain) {
					p.Close()
					t.Fatal("MaxPictures lease bound", e)
				}
				p.Close()
				p.Close()
				previous = current
				pictures++
			}
			if pictures != 3 || c == media.H265 && configs != 0 || c == media.AV1 && configs != 2 {
				t.Fatal("unexpected decoded/config count", pictures, configs)
			}
			if e = dec.Flush(ctx); e != nil {
				t.Fatal(e)
			}
			if _, e = dec.Receive(ctx); !errors.Is(e, io.EOF) {
				t.Fatal("unexpected residual output after drain", e)
			}
			t.Logf("%s: actual v5.2 wire -> OpenSamples -> hardware provider -> libva simulated driver; %d decoded pictures, %d explicit config packets, 2 session generations", c, pictures, configs)
		})
	}
}
