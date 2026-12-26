package cli

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"image"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// This synthetic two-picture AV1 bitstream is the same generated fixture as
// protocol/scrcpy/testdata/source.av1 (160x96, 8-bit Main, first AU 988 bytes).
// Embedding it lets decode-only hardware be exercised from a standalone binary.
//
//go:embed testdata/native-check.av1
var nativeCheckAV1 []byte

type nativeCodecDiagnostic struct {
	Codec                                           media.Codec
	Result, Mode                                    string
	Error                                           string `json:",omitempty"`
	DecodeSupported, EncodeSupported                bool
	NativeFrames, ReencodedFrames, Bytes            int
	Width, Height                                   int
	Kind                                            frame.SurfaceKind   `json:",omitempty"`
	Format                                          frame.SurfaceFormat `json:",omitempty"`
	ExpectedRGB, DecodedRGB                         [3]byte
	ColorVerified                                   bool
	LeaseAfterClose                                 bool
	EncodeSourceCodec                               media.Codec `json:",omitempty"`
	SourceNativeFrames, EncodedBytes                int         `json:",omitempty"`
	EncodeLeaseAfterClose                           bool        `json:",omitempty"`
	NativeEncodeDeferred, IndependentDecodeDeferred bool
	NativeEncodeDrained, IndependentDecodeDrained   bool
	VerifiedFrames                                  int
}

func nativeCheck(ctx context.Context, p video.Provider, caps []video.Capability, codec media.Codec) (nativeCodecDiagnostic, error) {
	d := nativeCodecDiagnostic{Codec: codec, Result: "unavailable",
		DecodeSupported: supportsVideo(caps, codec, true, false), EncodeSupported: supportsVideo(caps, codec, true, true)}
	if !d.DecodeSupported {
		// Optional targeted probe (Windows) preserves the Media Foundation
		// negotiation error instead of a false "unsupported" on a driver
		// whose decoder only accepts the diagnostic's actual geometry.
		if probe, ok := p.(interface {
			ProbeNativeDecoderSize(context.Context, video.DecoderConfig) error
		}); ok {
			size := image.Pt(320, 192)
			if codec == media.AV1 {
				size = image.Pt(160, 96)
			}
			if e := probe.ProbeNativeDecoderSize(ctx, video.DecoderConfig{Codec: codec, Size: size, Native: true}); e != nil {
				d.Error = fmt.Sprintf("native decoder probe at %v: %v", size, e)
				return d, nil
			}
			d.DecodeSupported = true
		}
	}
	switch {
	case !d.DecodeSupported:
		d.Error = "native decode unavailable; not attempted"
		return d, nil
	case codec == media.AV1 && (!d.EncodeSupported || !supportsVideo(caps, codec, false, true) || !supportsVideo(caps, codec, false, false)):
		d.Mode = "decode-only"
		if err := nativeFixtureCheck(ctx, p, &d); err != nil {
			d.Result = "FAIL"
			d.Error = err.Error()
			return d, err
		}
		// AV1 native encoder may be available even if the CPU-input encoder
		// is not. Use a real HEVC hardware surface as the input, not CPU
		// upload or an unvalidated capability claim. Probe-sized 640x360
		// avoids tiny resolutions rejected by desktop GPU encoders.
		if d.EncodeSupported && supportsVideo(caps, codec, false, false) && supportsVideo(caps, media.H265, false, true) && supportsVideo(caps, media.H265, true, false) {
			d.Mode = "decode-only+cross-codec-encode"
			d.EncodeSourceCodec = media.H265
			enc := nativeCodecDiagnostic{Codec: codec}
			err := nativeRoundtripCheckFrom(ctx, p, &enc, media.H265, image.Pt(640, 360))
			d.ReencodedFrames = enc.ReencodedFrames
			d.SourceNativeFrames = enc.NativeFrames
			d.EncodedBytes = enc.Bytes
			d.EncodeLeaseAfterClose = enc.LeaseAfterClose
			d.ExpectedRGB, d.DecodedRGB = enc.ExpectedRGB, enc.DecodedRGB
			d.ColorVerified = enc.ColorVerified
			d.NativeEncodeDeferred, d.NativeEncodeDrained = enc.NativeEncodeDeferred, enc.NativeEncodeDrained
			d.IndependentDecodeDeferred, d.IndependentDecodeDrained = enc.IndependentDecodeDeferred, enc.IndependentDecodeDrained
			d.VerifiedFrames = enc.VerifiedFrames
			if err != nil {
				d.Result = "FAIL"
				d.Error = fmt.Sprintf("AV1 native encode from HEVC surface: %v", err)
				return d, err
			}
		}
	case (codec == media.H264 || codec == media.H265 || codec == media.AV1) && d.EncodeSupported && supportsVideo(caps, codec, false, true) && supportsVideo(caps, codec, false, false):
		d.Mode = "decode-encode-color"
		if err := nativeRoundtripCheck(ctx, p, &d); err != nil {
			d.Result = "FAIL"
			d.Error = err.Error()
			return d, err
		}
	default:
		d.Error = "no embedded decode fixture or no CPU codec pair for independent roundtrip"
		return d, nil
	}
	d.Result = "PASS"
	return d, nil
}

// An async MFT may not yet have granted input credit. ErrAgain is an
// unaccepted input; bounded retries do not submit an extra picture.
func waitNativeInput(ctx context.Context, send func() error) error {
	for {
		e := send()
		if !errors.Is(e, video.ErrAgain) {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}
func waitNativeSample(ctx context.Context, e video.Encoder) (media.Sample, error) {
	for {
		s, err := e.Receive(ctx)
		if err == nil {
			return s, nil
		}
		if !errors.Is(err, video.ErrAgain) {
			return s, err
		}
		select {
		case <-ctx.Done():
			return s, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}
func waitNativePicture(ctx context.Context, d video.Decoder) (*video.Picture, error) {
	for {
		p, err := d.Receive(ctx)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, video.ErrAgain) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}
func inspectNativeCheckPicture(p *video.Picture, size image.Point, pts int64, r *nativeCodecDiagnostic) error {
	if p == nil {
		return fmt.Errorf("missing native picture, expected PTS=%d", pts)
	}
	if p.Buffer != nil || p.Surface == nil {
		return fmt.Errorf("unexpected native picture output mode: buffer=%t surface=%t", p.Buffer != nil, p.Surface != nil)
	}
	if p.PTS != pts || p.TimeScale != video.DefaultTimeScale {
		return fmt.Errorf("native picture timestamp: got %d/%d expected %d/%d", p.PTS, p.TimeScale, pts, video.DefaultTimeScale)
	}
	desc, err := p.Surface.Desc()
	if err != nil {
		return err
	}
	if desc.Size != size {
		return fmt.Errorf("native picture geometry %v != %v", desc.Size, size)
	}
	r.Width, r.Height = desc.Size.X, desc.Size.Y
	r.Kind, r.Format = desc.Kind, desc.Format
	return nil
}
func nativeFixtureCheck(ctx context.Context, p video.Provider, r *nativeCodecDiagnostic) (err error) {
	if len(nativeCheckAV1) != 1781 {
		return fmt.Errorf("embedded AV1 fixture changed")
	}
	size := image.Pt(160, 96)
	d, err := p.OpenDecoder(ctx, video.DecoderConfig{Codec: media.AV1, Size: size, Native: true})
	if err != nil {
		return err
	}
	defer func() {
		if d != nil {
			err = errors.Join(err, d.Close())
		}
	}()
	var last *video.Picture
	defer func() {
		if last != nil {
			err = errors.Join(err, last.Close())
		}
	}()
	for i, data := range [][]byte{nativeCheckAV1[:988], nativeCheckAV1[988:]} {
		pts := int64(i+1) * 3000
		s := media.Sample{Codec: media.AV1, Data: data, PTS: pts, TimeScale: video.DefaultTimeScale, Keyframe: i == 0}
		if err = waitNativeInput(ctx, func() error { return d.Send(ctx, s) }); err != nil {
			return err
		}
		pic, e := waitNativePicture(ctx, d)
		if e != nil {
			return e
		}
		if last != nil {
			last.Close()
		}
		last = pic
		if err = inspectNativeCheckPicture(pic, size, pts, r); err != nil {
			return err
		}
		r.NativeFrames++
		r.Bytes += len(data)
	}
	err = d.Close()
	d = nil
	if err != nil {
		return err
	}
	if err = inspectNativeCheckPicture(last, size, 6000, r); err != nil {
		return err
	}
	// Use only descriptor/opaque handle while holding lease. Never map pixels.
	if err = last.Surface.Use(ctx, func(_ frame.SurfaceDesc, handle any) error {
		if handle == nil {
			return fmt.Errorf("native lease has no retained handle")
		}
		return nil
	}); err != nil {
		return err
	}
	r.LeaseAfterClose = true
	return nil
}

func nativeRoundtripCheck(ctx context.Context, p video.Provider, r *nativeCodecDiagnostic) error {
	return nativeRoundtripCheckFrom(ctx, p, r, r.Codec, image.Pt(320, 192))
}
func nativeRoundtripCheckFrom(ctx context.Context, p video.Provider, r *nativeCodecDiagnostic, source media.Codec, size image.Point) (err error) {
	cfg := video.EncoderConfig{Codec: r.Codec, Size: size, TimeScale: video.DefaultTimeScale, FPS: 30, Bitrate: 2_000_000}
	sourceCfg := cfg
	sourceCfg.Codec = source
	cpuEnc, err := p.OpenEncoder(ctx, sourceCfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cpuEnc.Close()) }()
	nativeDec, err := p.OpenDecoder(ctx, video.DecoderConfig{Codec: source, Size: size, Native: true, TimeScale: cfg.TimeScale})
	if err != nil {
		return err
	}
	defer func() {
		if nativeDec != nil {
			err = errors.Join(err, nativeDec.Close())
		}
	}()
	cfg.Native = true
	nativeEnc, err := p.OpenEncoder(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, nativeEnc.Close()) }()
	cpuDec, err := p.OpenDecoder(ctx, video.DecoderConfig{Codec: r.Codec, Size: size, TimeScale: cfg.TimeScale})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cpuDec.Close()) }()

	colors := [][3]byte{{32, 92, 155}, {178, 58, 36}}
	// AV1 drivers can buffer a small number of frames. Exercise enough
	// distinct real input pictures to obtain output, then explicitly drain.
	if r.Codec == media.AV1 {
		colors = append(colors, [3]byte{42, 160, 92}, [3]byte{202, 125, 34})
	}
	var packets []media.Sample
	pullPacket := func() error {
		s, e := nativeEnc.Receive(ctx)
		if e != nil {
			return e
		}
		i := len(packets)
		if i >= len(colors) || s.Codec != r.Codec || s.PTS != int64(i+1)*3000 || s.TimeScale != cfg.TimeScale || len(s.Data) == 0 || i == 0 && !s.Keyframe {
			return fmt.Errorf("wrong native encoded access unit: sequence=%d pts=%d bytes=%d", i, s.PTS, len(s.Data))
		}
		s.Data = append([]byte(nil), s.Data...)
		packets = append(packets, s)
		r.ReencodedFrames++
		r.Bytes += len(s.Data)
		return nil
	}
	for i, want := range colors {
		pts := int64(i+1) * 3000
		b, e := frame.New(size.X, size.Y, 0)
		if e != nil {
			return e
		}
		for y := 0; y < size.Y; y++ {
			for x := 0; x < size.X; x++ {
				c := [3]byte{22, 40, 66}
				if x >= size.X/8 && x < size.X*7/8 && y >= size.Y/6 && y < size.Y*5/6 {
					c = want
				}
				k := y*b.Stride + x*4
				b.Pix[k], b.Pix[k+1], b.Pix[k+2], b.Pix[k+3] = c[2], c[1], c[0], 255
			}
		}
		e = func() error {
			if e := waitNativeInput(ctx, func() error {
				return cpuEnc.Send(ctx, video.Input{Buffer: b, PTS: pts, TimeScale: cfg.TimeScale, ForceKeyframe: i == 0})
			}); e != nil {
				return fmt.Errorf("CPU source encode: %w", e)
			}
			sample, e := waitNativeSample(ctx, cpuEnc)
			if e != nil {
				return fmt.Errorf("CPU source receive: %w", e)
			}
			if sample.Codec != source || sample.PTS != pts || sample.TimeScale != cfg.TimeScale || len(sample.Data) == 0 || !sample.Keyframe && i == 0 {
				return fmt.Errorf("wrong CPU encoded access unit")
			}
			if e = waitNativeInput(ctx, func() error { return nativeDec.Send(ctx, sample) }); e != nil {
				return fmt.Errorf("native decode: %w", e)
			}
			pic, e := waitNativePicture(ctx, nativeDec)
			if e != nil {
				return fmt.Errorf("native picture: %w", e)
			}
			if pic != nil {
				defer pic.Close()
			}
			if e = inspectNativeCheckPicture(pic, size, pts, r); e != nil {
				return e
			}
			r.NativeFrames++
			// On the last frame close the producer before encoding, to verify that the
			// retained surface owns its resources even after decoder teardown.
			if i == len(colors)-1 {
				e = nativeDec.Close()
				nativeDec = nil
				if e != nil {
					return e
				}
				if e = inspectNativeCheckPicture(pic, size, pts, r); e != nil {
					return e
				}
				r.LeaseAfterClose = true
			}
			// A buffered encoder may require previous outputs to be consumed
			// before it accepts the next real surface. Never resend accepted input.
			for {
				e = nativeEnc.Send(ctx, video.Input{Surface: pic.Surface, PTS: pic.PTS, TimeScale: pic.TimeScale, ForceKeyframe: i == 0})
				if e == nil {
					break
				}
				if !errors.Is(e, video.ErrAgain) {
					return fmt.Errorf("native surface encode: %w", e)
				}
				if e = pullPacket(); e != nil && !errors.Is(e, video.ErrAgain) {
					return fmt.Errorf("native encode while awaiting input credit: %w", e)
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Millisecond):
				}
			}
			for {
				e = pullPacket()
				if errors.Is(e, video.ErrAgain) {
					break
				}
				if e != nil {
					return fmt.Errorf("native encode receive: %w", e)
				}
			}
			if len(packets) < i+1 {
				r.NativeEncodeDeferred = true
			}
			return nil
		}()
		if e != nil {
			return e
		}
	}
	if len(packets) < len(colors) {
		r.NativeEncodeDrained = true
		if e := nativeEnc.Flush(ctx); e != nil {
			return fmt.Errorf("native encode drain: %w", e)
		}
		for {
			e := pullPacket()
			if errors.Is(e, io.EOF) {
				break
			}
			if errors.Is(e, video.ErrAgain) {
				select {
				case <-ctx.Done():
					return fmt.Errorf("native encode drain: %w", ctx.Err())
				case <-time.After(time.Millisecond):
				}
				continue
			}
			if e != nil {
				return e
			}
		}
	}
	if len(packets) != len(colors) {
		return fmt.Errorf("native encoder produced %d of %d real pictures", len(packets), len(colors))
	}
	// All native inputs were genuine GPU surfaces. Independent verification
	// receives only the compressed AUs, in order. A driver may hold one or
	// more output pictures until the next AU or explicit end-of-stream.
	pullColor := func() error {
		out, e := cpuDec.Receive(ctx)
		if e != nil {
			return e
		}
		if out == nil {
			return errors.New("missing independent CPU picture")
		}
		defer out.Close()
		i := r.VerifiedFrames
		if i >= len(colors) || out.Buffer == nil || out.Surface != nil || out.Buffer.Bounds().Size() != size || out.PTS != int64(i+1)*3000 || out.TimeScale != cfg.TimeScale || out.Buffer.Validate(0) != nil {
			return fmt.Errorf("invalid independent CPU picture: index=%d pts=%d clock=%d buffer=%t surface=%t", i, out.PTS, out.TimeScale, out.Buffer != nil, out.Surface != nil)
		}
		v := out.Buffer.Row(size.Y/2, size.X/2, 1)
		got := [3]byte{v[2], v[1], v[0]}
		want := colors[i]
		r.ExpectedRGB, r.DecodedRGB = want, got
		for k := range got {
			diff := int(got[k]) - int(want[k])
			if diff < -28 || diff > 28 {
				return fmt.Errorf("native re-encoded color mismatch picture %d got %v want %v", i+1, got, want)
			}
		}
		r.VerifiedFrames++
		return nil
	}
	for i, sample := range packets {
		for {
			e := cpuDec.Send(ctx, sample)
			if e == nil {
				break
			}
			if !errors.Is(e, video.ErrAgain) {
				return fmt.Errorf("independent color decode: %w", e)
			}
			if e = pullColor(); e != nil && !errors.Is(e, video.ErrAgain) {
				return e
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}
		for {
			e := pullColor()
			if errors.Is(e, video.ErrAgain) {
				break
			}
			if e != nil {
				return fmt.Errorf("independent color receive: %w", e)
			}
		}
		if r.VerifiedFrames < i+1 {
			r.IndependentDecodeDeferred = true
		}
	}
	if r.VerifiedFrames < len(colors) {
		r.IndependentDecodeDrained = true
		if e := cpuDec.Flush(ctx); e != nil {
			return fmt.Errorf("independent color drain: %w", e)
		}
		for {
			e := pullColor()
			if errors.Is(e, io.EOF) {
				break
			}
			if errors.Is(e, video.ErrAgain) {
				select {
				case <-ctx.Done():
					return fmt.Errorf("independent color drain: %w", ctx.Err())
				case <-time.After(time.Millisecond):
				}
				continue
			}
			if e != nil {
				return e
			}
		}
	}
	if r.VerifiedFrames != len(colors) {
		return fmt.Errorf("independent decoder verified %d of %d real pictures", r.VerifiedFrames, len(colors))
	}
	r.ColorVerified = true
	return nil
}
