package scrcpy

import (
	"bytes"
	"context"
	"encoding/binary"
	"github.com/VaalaCat/go-desktop/media"
	"io"
	"os"
	"os/exec"
	"testing"
)

// Real independent encoded fixtures. The scrcpy v5.2 framing is generated
// from official codec IDs, session metadata and media packet headers.
func TestVideoCodecRealFixtures(t *testing.T) {
	for _, tc := range []struct {
		codec                 media.Codec
		name, demux           string
		first, second, config int
	}{
		{media.H265, "source.h265", "hevc", 4619, 1733, 84},
		{media.AV1, "source.av1", "obu", 988, 793, 0},
		{media.VP8, "source.vp8.ivf", "ivf", 3955, 1528, 0},
		{media.VP9, "source.vp9.ivf", "ivf", 3738, 1397, 0},
	} {
		t.Run(string(tc.codec), func(t *testing.T) {
			input, e := os.ReadFile("testdata/" + tc.name)
			if e != nil {
				t.Fatal(e)
			}
			id := string(tc.codec)
			if len(id) == 3 {
				id = "\x00" + id
			}
			wire := append(make([]byte, 64), []byte(id)...)
			wire = append(wire, sessionHeader(160, 96)...)
			var a, b []byte
			if tc.demux == "ivf" {
				a = input[44 : 44+tc.first]
				b = input[44+tc.first+12:]
				if len(b) != tc.second {
					t.Fatal("ivf length")
				}
			} else {
				a = input[:tc.first]
				b = input[tc.first:]
				if len(b) != tc.second {
					t.Fatal("length")
				}
			}
			if tc.config > 0 {
				wire = append(wire, header(flagConfig, uint32(tc.config))...)
				wire = append(wire, a[:tc.config]...)
			}
			wire = append(wire, header(flagKey|1000, uint32(len(a)-tc.config))...)
			wire = append(wire, a[tc.config:]...)
			wire = append(wire, header(501000, uint32(len(b)))...)
			wire = append(wire, b...)
			ctx := context.Background()
			s, e := OpenSamples(ctx, oneByte{io.NopCloser(bytes.NewReader(wire))}, VideoOptions{ServerVersion: Version, Codec: tc.codec})
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			var output bytes.Buffer
			if tc.demux == "ivf" {
				output.Write(input[:32])
			}
			for i, want := range [][]byte{a, b} {
				sample, e := s.Next(ctx)
				if e != nil || !bytes.Equal(sample.Data, want) || sample.Codec != tc.codec || sample.Keyframe != (i == 0) || sample.Configuration {
					t.Fatal("sample", i, e)
				}
				if tc.demux == "ivf" {
					var h [12]byte
					binary.LittleEndian.PutUint32(h[:4], uint32(len(sample.Data)))
					binary.LittleEndian.PutUint64(h[4:], uint64(i))
					output.Write(h[:])
				}
				output.Write(sample.Data)
			}
			if _, e = s.Next(ctx); e != io.EOF {
				t.Fatal(e)
			}
			if !bytes.Equal(output.Bytes(), input) {
				t.Fatal("encoded packet stream changed")
			}
			if _, e = exec.LookPath("ffmpeg"); e == nil {
				cmd := exec.Command("ffmpeg", "-v", "error", "-f", tc.demux, "-i", "pipe:0", "-f", "framemd5", "-")
				cmd.Stdin = bytes.NewReader(output.Bytes())
				data, e := cmd.CombinedOutput()
				if e != nil {
					t.Fatal(e, string(data))
				}
				// Each non-comment nonempty line is one decoded frame.
				count := 0
				for _, l := range bytes.Split(data, []byte("\n")) {
					if len(l) > 0 && l[0] != '#' {
						count++
					}
				}
				if count != 2 {
					t.Fatal("expected 2 real pictures", count, string(data))
				}
				t.Logf("%s: 2 exact packet roundtrips, independent FFmpeg decode passed", tc.codec)
			}
		})
	}
}
func TestNonH26xConfigurationIsNotFakeFrame(t *testing.T) {
	wire := append(make([]byte, 64), 0, 'a', 'v', '1')
	wire = append(wire, sessionHeader(64, 64)...)
	wire = append(wire, header(flagConfig, 2)...)
	wire = append(wire, 1, 2)
	wire = append(wire, header(1000, 2)...)
	wire = append(wire, 3, 4)
	wire = append(wire, header(flagKey|2000, 2)...)
	wire = append(wire, 5, 6)
	ctx := context.Background()
	s, e := OpenSamples(ctx, io.NopCloser(bytes.NewReader(wire)), VideoOptions{ServerVersion: Version, Codec: media.AV1})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	cfg, e := s.Next(ctx)
	if e != nil || !cfg.Configuration || cfg.Keyframe || cfg.Validate(16) != nil {
		t.Fatal(cfg, e)
	}
	p, e := s.Next(ctx)
	if e != nil || p.Configuration || !p.Keyframe || !p.Discontinuity || !bytes.Equal(p.Data, []byte{5, 6}) {
		t.Fatal(p, e)
	}
}
