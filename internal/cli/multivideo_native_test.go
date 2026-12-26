package cli

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// Deliberately not a codec: verifies scheduling, opaque native lease ownership,
// independent CPU output oracle and unavailable/fail reporting.
type nativeFlowProvider struct {
	cliMockProvider
	released int
	corrupt  bool
}
type nativeFlowDecoder struct {
	cliMockDecoder
	p *nativeFlowProvider
}
type nativeFlowEncoder struct {
	cliMockEncoder
	p *nativeFlowProvider
}

func (p *nativeFlowProvider) OpenDecoder(ctx context.Context, c video.DecoderConfig) (video.Decoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if !c.Native {
		return p.cliMockProvider.OpenDecoder(ctx, c)
	}
	return &nativeFlowDecoder{cliMockDecoder: cliMockDecoder{cfg: c}, p: p}, nil
}
func (p *nativeFlowProvider) OpenEncoder(ctx context.Context, c video.EncoderConfig) (video.Encoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if !c.Native {
		return p.cliMockProvider.OpenEncoder(ctx, c)
	}
	return &nativeFlowEncoder{cliMockEncoder: cliMockEncoder{cfg: c}, p: p}, nil
}
func (d *nativeFlowDecoder) Receive(ctx context.Context) (*video.Picture, error) {
	s := d.packet
	d.packet = media.Sample{}
	if len(s.Data) == 0 {
		return nil, video.ErrAgain
	}
	surface, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: d.cfg.Size}, bytes.Clone(s.Data), nil, func() { d.p.released++ })
	if e != nil {
		return nil, e
	}
	return video.NewSurface(surface, s.PTS, s.TimeScale, func() {})
}
func (e *nativeFlowEncoder) Send(ctx context.Context, i video.Input) error {
	if err := i.Validate(e.cfg); err != nil {
		return err
	}
	return i.Surface.Use(ctx, func(_ frame.SurfaceDesc, h any) error {
		raw, ok := h.([]byte)
		if !ok {
			return fmt.Errorf("not the borrowed mock handle")
		}
		data := bytes.Clone(raw)
		if e.p.corrupt {
			for j := range data {
				data[j] = 0
			}
		}
		e.packet = media.Sample{Codec: e.cfg.Codec, Data: data, PTS: i.PTS, TimeScale: i.TimeScale, Keyframe: i.ForceKeyframe}
		return nil
	})
}
func TestNativeVideoDiagnosticFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	caps := []video.Capability{{Codec: media.H265, Hardware: true, Decode: true, Encode: true, NativeDecode: true, NativeEncode: true}, {Codec: media.AV1, Hardware: true, Decode: true, NativeDecode: true}}
	p := &nativeFlowProvider{}
	d, e := nativeCheck(ctx, p, caps, media.H265)
	if e != nil || d.Result != "PASS" || d.Mode != "decode-encode-color" || d.NativeFrames != 2 || d.ReencodedFrames != 2 || !d.ColorVerified || !d.LeaseAfterClose || p.released != 2 {
		t.Fatal(d, e, p.released)
	}
	d, e = nativeCheck(ctx, p, caps, media.AV1)
	if e != nil || d.Result != "PASS" || d.NativeFrames != 2 || d.Mode != "decode-only" || d.ColorVerified || !d.LeaseAfterClose || d.Width != 160 || d.Height != 96 || p.released != 4 {
		t.Fatal(d, e, p.released)
	}
	d, e = nativeCheck(ctx, p, caps, media.H264)
	if e != nil || d.Result != "unavailable" {
		t.Fatal(d, e)
	}
	p.corrupt = true
	d, e = nativeCheck(ctx, p, caps, media.H265)
	if e == nil || d.Result != "FAIL" || d.ColorVerified || p.released != 6 {
		t.Fatal(d, e, p.released)
	}
}
func TestNativeVideoDiagnosticRejectsPixels(t *testing.T) {
	p, e := video.NewPixels(&frame.Buffer{Width: 1, Height: 1, Stride: 4, Pix: []byte{0, 0, 0, 255}}, 3, video.DefaultTimeScale, func() {})
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	if e = inspectNativeCheckPicture(p, image.Pt(1, 1), 3, &nativeCodecDiagnostic{}); e == nil {
		t.Fatal("CPU pixels accepted")
	}
}

func TestNativeOnlyProbeDoesNotAdvertiseCPU(t *testing.T) {
	caps := []video.Capability{{Codec: media.H265, Hardware: true, Decode: true, Encode: true, NativeDecode: true, NativeEncode: true, NativeOnly: true}}
	if supportsVideo(caps, media.H265, false, true) || supportsVideo(caps, media.H265, false, false) {
		t.Fatal("native-only capability advertised CPU")
	}
	if !supportsVideo(caps, media.H265, true, true) || !supportsVideo(caps, media.H265, true, false) {
		t.Fatal("native capability lost")
	}
}

type failedSizedProbe struct{ nativeFlowProvider }

func (*failedSizedProbe) ProbeNativeDecoderSize(context.Context, video.DecoderConfig) error {
	return fmt.Errorf("fixture SetInputType rejection")
}
func TestNativeVideoDiagnosticPreservesUnavailableReason(t *testing.T) {
	d, e := nativeCheck(context.Background(), &failedSizedProbe{}, nil, media.H264)
	if e != nil || d.Result != "unavailable" || d.Error != "native decoder probe at (320,192): fixture SetInputType rejection" {
		t.Fatal(d, e)
	}
}

func TestAV1NativeEncodeWithoutCPUEncoder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	p := &nativeFlowProvider{}
	caps := []video.Capability{
		{Codec: media.H265, Hardware: true, Encode: true, Decode: true, NativeDecode: true, NativeEncode: true},
		{Codec: media.AV1, Hardware: true, Decode: true},
		{Codec: media.AV1, Hardware: true, Decode: true, Encode: true, NativeOnly: true, NativeDecode: true, NativeEncode: true},
	}
	d, e := nativeCheck(ctx, p, caps, media.AV1)
	if e != nil || d.Result != "PASS" || d.Mode != "decode-only+cross-codec-encode" || d.NativeFrames != 2 || d.SourceNativeFrames != 4 || d.ReencodedFrames != 4 || d.EncodeSourceCodec != media.H265 || !d.ColorVerified || !d.EncodeLeaseAfterClose {
		t.Fatal(d, e)
	}
}

type delayedOracleProvider struct{ nativeFlowProvider }

func (p *delayedOracleProvider) OpenDecoder(ctx context.Context, c video.DecoderConfig) (video.Decoder, error) {
	if c.Native {
		return p.nativeFlowProvider.OpenDecoder(ctx, c)
	}
	cfg, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	return &delayedOracle{base: cliMockDecoder{cfg: cfg}}, nil
}

type delayedOracle struct {
	base    cliMockDecoder
	pending []media.Sample
	flushed bool
}

func (d *delayedOracle) Send(_ context.Context, s media.Sample) error {
	d.pending = append(d.pending, s)
	return nil
}
func (d *delayedOracle) Receive(ctx context.Context) (*video.Picture, error) {
	if len(d.pending) == 0 {
		if d.flushed {
			return nil, io.EOF
		}
		return nil, video.ErrAgain
	}
	if len(d.pending) < 2 && !d.flushed {
		return nil, video.ErrAgain
	}
	d.base.packet = d.pending[0]
	d.pending = d.pending[1:]
	return d.base.Receive(ctx)
}
func (d *delayedOracle) Flush(context.Context) error { d.flushed = true; return nil }
func (d *delayedOracle) Close() error                { return nil }
func TestNativeColorOracleBufferedDrain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p := &delayedOracleProvider{}
	caps := []video.Capability{{Codec: media.H264, Hardware: true, Encode: true, Decode: true, NativeDecode: true, NativeEncode: true}}
	d, e := nativeCheck(ctx, p, caps, media.H264)
	if e != nil || d.Result != "PASS" || !d.ColorVerified || d.VerifiedFrames != 2 || !d.IndependentDecodeDeferred || !d.IndependentDecodeDrained {
		t.Fatal(d, e)
	}
}
