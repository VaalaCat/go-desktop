package cli

import (
	"bytes"
	"context"
	"errors"
	"image"
	"io"
	"log"
	"net"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

// A deliberately non-codec mock validates CLI negotiation, sequence,
// ownership and diagnostic orchestration. It is never injected in a binary.
type cliMockProvider struct{ caps []video.Capability }

func (p cliMockProvider) Probe(context.Context) ([]video.Capability, error) { return p.caps, nil }
func (p cliMockProvider) OpenEncoder(_ context.Context, c video.EncoderConfig) (video.Encoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	return &cliMockEncoder{cfg: c}, nil
}
func (p cliMockProvider) OpenDecoder(_ context.Context, c video.DecoderConfig) (video.Decoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	return &cliMockDecoder{cfg: c}, nil
}

type cliMockEncoder struct {
	cfg    video.EncoderConfig
	packet media.Sample
}

func (e *cliMockEncoder) Send(_ context.Context, i video.Input) error {
	if err := i.Validate(e.cfg); err != nil {
		return err
	}
	if len(e.packet.Data) > 0 {
		return video.ErrAgain
	}
	e.packet = media.Sample{Codec: e.cfg.Codec, Data: bytes.Clone(i.Buffer.Pix), PTS: i.PTS, TimeScale: i.TimeScale, Keyframe: i.ForceKeyframe}
	return nil
}
func (e *cliMockEncoder) Receive(context.Context) (media.Sample, error) {
	p := e.packet
	e.packet = media.Sample{}
	if len(p.Data) == 0 {
		return p, video.ErrAgain
	}
	return p, nil
}
func (e *cliMockEncoder) Flush(context.Context) error { return nil }
func (e *cliMockEncoder) Close() error                { return nil }

type cliMockDecoder struct {
	cfg    video.DecoderConfig
	packet media.Sample
}

func (d *cliMockDecoder) Send(_ context.Context, p media.Sample) error {
	if p.Configuration {
		return nil
	}
	if len(d.packet.Data) > 0 {
		return video.ErrAgain
	}
	d.packet = p
	return nil
}
func (d *cliMockDecoder) Receive(context.Context) (*video.Picture, error) {
	p := d.packet
	d.packet = media.Sample{}
	if len(p.Data) == 0 {
		return nil, video.ErrAgain
	}
	b := &frame.Buffer{Width: d.cfg.Size.X, Height: d.cfg.Size.Y, Stride: d.cfg.Size.X * 4, Pix: p.Data}
	return video.NewPixels(b, p.PTS, p.TimeScale, func() {})
}
func (d *cliMockDecoder) Flush(context.Context) error { return io.EOF }
func (d *cliMockDecoder) Close() error                { return nil }

func TestMultiVideoFlagsAndProbeOrder(t *testing.T) {
	p := cliMockProvider{caps: []video.Capability{
		{Codec: media.H265, Hardware: true, Encode: true},
		{Codec: media.AV1, Hardware: true, Encode: true, Decode: true, NativeEncode: true, NativeDecode: true},
		{Codec: media.VP9, Hardware: false, Encode: true, Decode: true},
	}}
	f := VideoFactories{Provider: func(string) video.Provider { return p }}
	ctx := context.Background()
	logger := log.New(io.Discard, "", 0)
	if err := validateVideoFlags("rfb", "multi", "", ""); err == nil {
		t.Fatal("RFB multi accepted")
	}
	if err := validateVideoFlags("session", "off", "h264", ""); err == nil {
		t.Fatal("unused codec flags accepted")
	}
	if _, err := parseVideoCodecs("av1,av1"); err == nil {
		t.Fatal("duplicate codec accepted")
	}
	_, c, err := selectVideo(ctx, f, logger, "av1,h265,vp9", "", false, true)
	if err != nil || len(c) != 2 || c[0] != media.AV1 || c[1] != media.H265 {
		t.Fatal(c, err)
	}
	_, c, err = selectVideo(ctx, f, logger, "h265,av1", "", true, true)
	if err != nil || len(c) != 1 || c[0] != media.AV1 {
		t.Fatal(c, err)
	}
	if _, _, err = selectVideo(ctx, f, logger, "h264", "", false, true); !errors.Is(err, video.ErrUnsupported) {
		t.Fatal(err)
	}
	var cfg session.ServerConfig
	if err = configureSessionVideo(ctx, &cfg, f, logger, "native-multi", "av1", "", 30, 2_000_000); err != nil || !cfg.NativeVideoOnly || !cfg.VideoNative || cfg.VideoProvider == nil || cfg.Pacing != nil {
		t.Fatal(cfg, err)
	}
	cfg = session.ServerConfig{}
	if err = configureSessionVideo(ctx, &cfg, f, logger, "multi-adaptive", "av1", "", 30, 2_000_000); err != nil || cfg.NativeVideoOnly || cfg.VideoNative || cfg.Hybrid == nil || cfg.Hybrid.Region == nil || cfg.Pacing == nil {
		t.Fatal(cfg, err)
	}
	cfg = session.ServerConfig{}
	if err = configureSessionVideo(ctx, &cfg, f, logger, "native-multi-adaptive", "av1", "", 30, 2_000_000); err != nil || cfg.NativeVideoOnly || !cfg.VideoNative || cfg.Hybrid == nil || cfg.Hybrid.Region == nil || cfg.Pacing == nil {
		t.Fatal(cfg, err)
	}
}

func TestSyntheticMultiSessionDiagnosticFlow(t *testing.T) {
	for _, codec := range []media.Codec{media.H265, media.AV1, media.VP9} {
		t.Run(string(codec), func(t *testing.T) {
			p := cliMockProvider{caps: []video.Capability{{Codec: codec, Hardware: true, Encode: true, Decode: true}}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var d codecDiagnostic
			if err := checkSyntheticCodec(ctx, p, codec, &d); err != nil {
				t.Fatal(err)
			}
			if d.Frames != 2 || d.Bytes <= 0 || d.DecodedRGB != d.ExpectedRGB {
				t.Fatal(d)
			}
		})
	}
}
func TestNativeMetadataRejectsCPU(t *testing.T) {
	p, e := video.NewPixels(&frame.Buffer{Width: 1, Height: 1, Stride: 4, Pix: []byte{0, 0, 0, 255}}, 0, 90000, func() {})
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	if e = saveNativeDecode(p, session.VideoPacket{Size: image.Pt(1, 1)}, t.TempDir()+"/report.json"); e == nil {
		t.Fatal("CPU picture accepted as native")
	}
}

func TestNativeMetadataNeverMapsOrSerializesHandle(t *testing.T) {
	released := 0
	s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: image.Pt(64, 32)}, uint64(987654321), nil, func() { released++ })
	if e != nil {
		t.Fatal(e)
	}
	p, e := video.NewSurface(s, 3000, 90000, func() {})
	if e != nil {
		t.Fatal(e)
	}
	path := t.TempDir() + "/native.json"
	e = saveNativeDecode(p, session.VideoPacket{Codec: media.H265, Size: image.Pt(64, 32), Sequence: 3}, path)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(raw, []byte("987654321")) || !bytes.Contains(raw, []byte("dmabuf")) {
		t.Fatal("wrong descriptor report")
	}
	if released != 0 {
		t.Fatal("report closed a borrowed lease")
	}
	_ = p.Close()
	if released != 1 {
		t.Fatal("native release mismatch")
	}
}

func TestSessionVideoAuto(t *testing.T) {
	for _, tc := range []struct {
		name       string
		provider   video.Provider
		peerCodecs []media.Codec
		wantCodec  media.Codec
	}{
		{name: "no provider", peerCodecs: []media.Codec{media.H264}},
		{name: "no hardware", provider: cliMockProvider{}, peerCodecs: []media.Codec{media.H264}},
		{name: "no common codec", provider: cliMockProvider{caps: []video.Capability{{Codec: media.H265, Encode: true, Hardware: true}}}, peerCodecs: []media.Codec{media.AV1}},
		{name: "server preference", provider: cliMockProvider{caps: []video.Capability{{Codec: media.H265, Encode: true, Hardware: true}, {Codec: media.H264, Encode: true, Hardware: true}, {Codec: media.AV1, Encode: true, Hardware: true}}}, peerCodecs: []media.Codec{media.AV1, media.H265, media.H264}, wantCodec: media.H264},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var f VideoFactories
			if tc.provider != nil {
				f.Provider = func(string) video.Provider { return tc.provider }
			}
			cfg := session.ServerConfig{TrustedStream: true}
			if err := configureSessionVideo(ctx, &cfg, f, log.New(io.Discard, "", 0), "auto", "", "", 30, 4_000_000); err != nil {
				t.Fatal(err)
			}
			if cfg.VideoFPS != 30 || cfg.VideoBitrate != 4_000_000 || cfg.Pacing == nil {
				t.Fatal("incorrect encoder defaults")
			}
			pixels, err := frame.New(64, 48, 0)
			if err != nil {
				t.Fatal(err)
			}
			source, err := memory.New(pixels)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			srv, cli := net.Pipe()
			defer cli.Close()
			done := make(chan error, 1)
			go func() { done <- session.NewServer(source, cfg).ServeConn(ctx, srv) }()
			requested := session.FeatureFrames | session.FeatureHybridVisual | session.FeatureRetainedExact | session.FeatureRegionVisual | session.FeatureVisualRaster
			peer, err := session.Connect(ctx, cli, session.ClientConfig{TrustedStream: true, Requested: requested, VideoCodecs: tc.peerCodecs})
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			got := peer.Features()
			if peer.VideoCodec() != tc.wantCodec || !got.Has(session.FeatureVisualRaster|session.FeatureHybridVisual|session.FeatureRetainedExact) || got.Has(session.FeatureRegionVisual) != (tc.wantCodec != "") {
				t.Fatalf("codec=%q features=%#x", peer.VideoCodec(), got)
			}
			if first, err := peer.NextVisual(ctx); err != nil || first.Mode != session.VisualLossless {
				t.Fatal("no exact starting frame", err)
			}
			peer.Close()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPictureLatencyFlags(t *testing.T) {
	for _, tc := range []struct {
		proto, mode string
		target      time.Duration
		valid       bool
	}{
		{"session", "auto", 120 * time.Millisecond, true},
		{"session", "auto", time.Second, true},
		{"session", "auto", 5 * time.Millisecond, false},
		{"session", "auto", 3 * time.Second, false},
		{"session", "off", 120 * time.Millisecond, false},
		{"rfb", "off", 120 * time.Millisecond, false},
		{"rfb", "off", 0, true},
	} {
		if err := validatePictureLatency(tc.proto, tc.mode, tc.target); (err == nil) != tc.valid {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}
