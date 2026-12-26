package hwcodec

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
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	hw "github.com/shibukawa/hwmediacodec"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

type mockDecoder struct {
	sent            []hw.Packet
	frames          []*hw.Frame
	again           bool
	closed, flushed bool
}

func (m *mockDecoder) Send(_ context.Context, p hw.Packet) error {
	if m.again {
		m.again = false
		return hw.ErrAgain
	}
	p.Data = bytes.Clone(p.Data)
	m.sent = append(m.sent, p)
	return nil
}
func (m *mockDecoder) Receive(context.Context) (*hw.Frame, error) {
	if len(m.frames) == 0 {
		if m.flushed {
			return nil, io.EOF
		}
		return nil, hw.ErrAgain
	}
	out := m.frames[0]
	m.frames = m.frames[1:]
	return out, nil
}
func (m *mockDecoder) Flush(context.Context) error { m.flushed = true; return nil }
func (m *mockDecoder) Close() error                { m.closed = true; return nil }

func TestConfigurationDiscontinuityAndLease(t *testing.T) {
	ctx := context.Background()
	cfg, _ := (video.DecoderConfig{Codec: media.AV1, Size: image.Pt(2, 2), TimeScale: 1000000, MaxPictures: 1}).Normalize()
	var engines []*mockDecoder
	d, e := openDecoder(ctx, cfg, func(context.Context) (hw.Decoder, error) {
		m := &mockDecoder{}
		engines = append(engines, m)
		return m, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	sample := func(data []byte, key, config, disc bool) media.Sample {
		return media.Sample{Codec: media.AV1, Data: data, TimeScale: 1000000, Keyframe: key, Configuration: config, Discontinuity: disc}
	}
	if e = d.Send(ctx, sample([]byte{0x12}, false, false, false)); !errors.Is(e, video.ErrNeedKeyframe) {
		t.Fatal(e)
	}
	if e = d.Send(ctx, sample([]byte{1, 2}, false, true, true)); e != nil {
		t.Fatal(e)
	}
	engines[0].again = true
	k := sample([]byte{3, 4}, true, false, true)
	if e = d.Send(ctx, k); !errors.Is(e, video.ErrAgain) {
		t.Fatal(e)
	}
	if e = d.Send(ctx, k); e != nil {
		t.Fatal(e)
	}
	if len(engines) != 1 || !bytes.Equal(engines[0].sent[0].Data, []byte{1, 2, 3, 4}) {
		t.Fatal("configuration lost or repeated reset")
	}
	raw := make([]byte, 16)
	engines[0].frames = []*hw.Frame{{Width: 2, Height: 2, Format: hw.BGRA, Planes: [][]byte{raw}, Strides: []int{8}, PTS: 23}, {Width: 2, Height: 2, Format: hw.BGRA, Planes: [][]byte{make([]byte, 16)}, Strides: []int{8}, PTS: 24}}
	f, e := d.Receive(ctx)
	if e != nil || f.PTS != 23 || &f.Buffer.Pix[0] != &raw[0] {
		t.Fatal("lease not shared", e)
	}
	if _, e = d.Receive(ctx); !errors.Is(e, video.ErrAgain) {
		t.Fatal("unbounded leases", e)
	}
	if e = d.Send(ctx, sample([]byte{5}, false, true, true)); e != nil {
		t.Fatal(e)
	}
	if len(engines) != 2 || !engines[0].closed {
		t.Fatal("old output not discarded")
	}
	f.Close()
	f.Close()
	if e = d.Send(ctx, sample([]byte{6}, true, false, true)); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(engines[1].sent[0].Data, []byte{5, 6}) {
		t.Fatal("new configuration missing")
	}
	if e = d.Flush(ctx); e != nil {
		t.Fatal(e)
	}
	if e = d.Send(ctx, sample([]byte{7}, true, false, false)); !errors.Is(e, video.ErrAgain) {
		t.Fatal("undrained flush discarded", e)
	}
	if _, e = d.Receive(ctx); !errors.Is(e, io.EOF) {
		t.Fatal(e)
	}
	if e = d.Send(ctx, sample([]byte{7}, true, false, false)); e != nil {
		t.Fatal(e)
	}
}
func TestUnsupportedNativeCodecAndClock(t *testing.T) {
	ctx := context.Background()
	for _, c := range []media.Codec{media.VP8, media.VP9} {
		if _, e := (Provider{}).OpenDecoder(ctx, video.DecoderConfig{Codec: c}); !errors.Is(e, video.ErrUnsupported) {
			t.Fatal(c, e)
		}
	}
	cfg, _ := (video.DecoderConfig{Codec: media.H265}).Normalize()
	d, e := openDecoder(ctx, cfg, func(context.Context) (hw.Decoder, error) { return &mockDecoder{}, nil })
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	if e = d.Send(ctx, media.Sample{Codec: media.H265, Data: []byte{1}, TimeScale: 1, Keyframe: true}); e == nil {
		t.Fatal("wrong clock accepted")
	}
}
func readAUs(t *testing.T, c media.Codec) [][]byte {
	t.Helper()
	name := "source.h265"
	if c == media.AV1 {
		name = "source.av1"
	}
	data, e := os.ReadFile(filepath.Join("../../../protocol/scrcpy/testdata", name))
	if e != nil {
		t.Fatal(e)
	}
	if c == media.AV1 {
		return [][]byte{data[:988], data[988:]}
	}
	r := annexb.NewReader(bytes.NewReader(data), hw.HEVC)
	var out [][]byte
	for {
		p, e := r.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		out = append(out, p)
	}
	return out
}

// Uses the system libva with the isolated upstream simulated driver. This
// validates native protocol/binding and real codec bitstream parsing, not
// actual GPU compression quality or driver compatibility.
func TestRealLibvaGenericCodec(t *testing.T) {
	if os.Getenv("GO_DESKTOP_OWNED_FAKE_VA") != "1" {
		t.Skip("requires isolated libva fake driver")
	}
	ctx := context.Background()
	p := Provider{}
	caps, e := p.Probe(ctx)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("reported simulated native capability: %v", caps)
	for _, c := range []media.Codec{media.H265, media.AV1} {
		t.Run(string(c), func(t *testing.T) {
			d, e := p.OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: image.Pt(160, 96), TimeScale: 1000000})
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			aus := readAUs(t, c)
			if len(aus) != 2 {
				t.Fatalf("bad fixture %d packets", len(aus))
			}
			for i, au := range aus {
				if e = d.Send(ctx, media.Sample{Codec: c, Data: au, PTS: int64(i * 500000), TimeScale: 1000000, TrackID: 1, Keyframe: i == 0, Discontinuity: i == 0}); e != nil {
					t.Fatal(e)
				}
				picture, e := d.Receive(ctx)
				if e != nil {
					t.Fatal(e)
				}
				if picture.Buffer == nil || picture.Buffer.Bounds().Size() != image.Pt(160, 96) || picture.PTS != int64(i*500000) {
					t.Fatal("native picture missing/geometry/timestamp mismatch")
				}
				picture.Close()
			}
		})
	}
	enc, e := p.OpenEncoder(ctx, video.EncoderConfig{Codec: media.H265, Size: image.Pt(160, 96), TimeScale: 1000000})
	if e != nil {
		t.Fatal(e)
	}
	defer enc.Close()
	b, _ := frame.New(160, 96, 0)
	for i := range b.Pix {
		b.Pix[i] = byte(i)
	}
	for i := 0; i < 2; i++ {
		if e = enc.Send(ctx, video.Input{Buffer: b, PTS: int64(i * 33333), TimeScale: 1000000}); e != nil {
			t.Fatal(e)
		}
		s, e := enc.Receive(ctx)
		if e != nil || s.Codec != media.H265 || len(s.Data) == 0 || s.Keyframe != (i == 0) {
			t.Fatal("native HEVC encoder", s.Codec, len(s.Data), e)
		}
	}
	t.Log("PASS H265/AV1 actual bitstream parse + native simulated VA decode, H265 encode through same generic SDK contract")
}

func TestDecoderErrAgainDoesNotBindTrack(t *testing.T) {
	ctx := context.Background()
	cfg, _ := (video.DecoderConfig{Codec: media.AV1, TimeScale: 1000000}).Normalize()
	m := &mockDecoder{again: true}
	d, e := openDecoder(ctx, cfg, func(context.Context) (hw.Decoder, error) { return m, nil })
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	p := media.Sample{Codec: media.AV1, Data: []byte{0x12}, TimeScale: 1000000, TrackID: 42, Keyframe: true}
	if e = d.Send(ctx, p); !errors.Is(e, video.ErrAgain) || d.track != 0 || d.started {
		t.Fatal("unconsumed sample bound track", d.track, e)
	}
	p.TrackID = 43
	if e = d.Send(ctx, p); e != nil || d.track != 43 || !d.started {
		t.Fatal("accepted sample did not bind track", d.track, e)
	}
}
