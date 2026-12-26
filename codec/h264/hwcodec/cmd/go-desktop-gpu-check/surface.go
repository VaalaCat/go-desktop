package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/roicheck"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

//go:embed native-fixture.h264
var nativeFixture []byte

//go:embed native-fixture-large.h264
var nativeFixtureLarge []byte

type nativeResult struct {
	Result, Error      string
	Frames             []nativeMeasurement
	DiagnosticBuffered bool
	BitrateChange      bitrateResult
}

type bitrateResult struct {
	Previous, Requested int
	Status, Error       string
}

type nativeMeasurement struct {
	Descriptor                     frame.SurfaceDesc
	DecodeNativeMS, EncodeNativeMS float64
	EncodedBytes                   int
	PNG                            string
	NonFlat                        bool
}

func runSurface(out string, r *nativeResult) error {
	r.Result = "not verified"
	r.BitrateChange = bitrateResult{Previous: 2_000_000, Requested: 1_000_000, Status: "not exercised"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	size := image.Pt(320, 180)
	dec, e := hwcodec.SurfaceDecoderFactory(ctx, size)
	if e != nil {
		return e
	}
	defer dec.Close()
	enc, e := hwcodec.SurfaceEncoderFactory(hwcodec.Options{FPS: 30, Bitrate: 2_000_000})(ctx, size)
	if e != nil {
		return e
	}
	defer enc.Close()
	// Independent normal CPU decoder verifies the compressed output. Its
	// readback is diagnostic only, not part of the native transcode path.
	var packets [][]byte
	reader := annexb.NewReader(bytes.NewReader(nativeFixture), "h264")
	for i := 0; ; i++ {
		au, e := reader.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return e
		}
		if i == 1 {
			if control, ok := enc.(video.BitrateController); ok {
				x := control.SetBitrate(ctx, r.BitrateChange.Requested)
				switch {
				case x == nil:
					r.BitrateChange.Status = "driver accepted; awaiting second picture verification"
				case errors.Is(x, video.ErrUnsupported):
					r.BitrateChange.Status = "runtime change unsupported by active backend"
					r.BitrateChange.Error = x.Error()
				default:
					r.BitrateChange.Status = "failed"
					r.BitrateChange.Error = x.Error()
					return fmt.Errorf("runtime bitrate change: %w", x)
				}
			} else {
				r.BitrateChange.Status = "runtime change unsupported by backend"
			}
		}
		t := time.Now()
		f, e := dec.DecodeSurface(ctx, au)
		if e != nil {
			return fmt.Errorf("native synthetic frame %d decoder surface: %w", i+1, e)
		}
		decodeMS := float64(time.Since(t)) / 1e6
		desc, e := f.Surface.Desc()
		if e != nil {
			f.Close()
			return e
		}
		t = time.Now()
		data, e := enc.EncodeSurface(ctx, f, i == 0)
		encodeMS := float64(time.Since(t)) / 1e6
		f.Close()
		if e != nil {
			return fmt.Errorf("native synthetic frame %d encoder surface: %w", i+1, e)
		}
		packets = append(packets, data)
		r.Frames = append(r.Frames, nativeMeasurement{Descriptor: desc, DecodeNativeMS: decodeMS, EncodeNativeMS: encodeMS, EncodedBytes: len(data)})
		if len(packets) > 2 {
			return errors.New("unexpected native diagnostic picture count")
		}
	}
	pictures, buffered, e := verifyH264Pictures(ctx, size, packets)
	r.DiagnosticBuffered = buffered
	if e != nil {
		return fmt.Errorf("native CPU diagnostic batch: %w", e)
	}
	for i, got := range pictures {
		m := &r.Frames[i]
		if got.Width != size.X || got.Height != size.Y {
			return errors.New("native diagnostic decoded wrong image size")
		}
		im := image.NewNRGBA(got.Bounds())
		first := got.Row(0, 0, 1)
		different := false
		for y := 0; y < got.Height; y++ {
			for x := 0; x < got.Width; x++ {
				p := got.Row(y, x, 1)
				j := y*im.Stride + x*4
				im.Pix[j], im.Pix[j+1], im.Pix[j+2], im.Pix[j+3] = p[2], p[1], p[0], 255
				for k := 0; k < 3; k++ {
					if p[k] != first[k] {
						different = true
					}
				}
			}
		}
		name := fmt.Sprintf("native-transcode-decoded-%d.png", i+1)
		file, e := os.Create(filepath.Join(out, name))
		if e != nil {
			return e
		}
		e = png.Encode(file, im)
		file.Close()
		if e != nil {
			return e
		}
		m.PNG, m.NonFlat = name, different
		if !different {
			return errors.New("native transcode verification picture is flat")
		}
		fmt.Printf("native surface %d: %s %v, %.2fms decode -> %.2fms direct encode, %d compressed bytes\n", i+1, m.Descriptor.Kind, m.Descriptor.Size, m.DecodeNativeMS, m.EncodeNativeMS, m.EncodedBytes)
	}
	if len(r.Frames) != 2 {
		return errors.New("native diagnostic did not exercise both pictures")
	}
	if r.BitrateChange.Status == "driver accepted; awaiting second picture verification" {
		r.BitrateChange.Status = "driver accepted and both pictures independently decoded; rate convergence not measured"
	}
	fmt.Println("Native live bitrate:", r.BitrateChange.Status)
	r.Result = "PASS native hardware decoder -> retained surface -> hardware encoder, no SDK pixel readback"
	if buffered {
		r.Result += "; independent diagnostic required buffering/drain (not a low-delay decode pass)"
	}
	return nil
}

// The same synthetic AU is decoded twice: native crop/encode stays on GPU,
// independent CPU reads verify the actual output dimensions and content.
// No screen is captured and no GPU pointer crosses a process boundary.
type regionMeasurement struct {
	Result, Error, Stage           string
	Source, Region                 image.Rectangle
	Attempts                       []regionAttempt
	EncodedBytes                   int
	DiagnosticBuffered             bool
	EncodeMS, MeanAbsoluteRGBError float64
}

type regionAttempt struct {
	Source, Region image.Rectangle
	Error, Stage   string
}

func runSurfaceRegion(r *regionMeasurement, checkpoint func(string)) error {
	return runSurfaceRegionWithMeasure(r, checkpoint, measureSurfaceRegion)
}

type regionMeasure func(context.Context, *regionMeasurement, image.Point, image.Rectangle, []byte) error

func runSurfaceRegionWithMeasure(r *regionMeasurement, checkpoint func(string), measure regionMeasure) error {
	// Small true crop, followed by larger genuine crop if hardware rejects
	// the first. Checkpoint the actual in-progress attempt before native I/O.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var attempts []regionAttempt
	var lastErr error
	for _, c := range []struct {
		source  image.Point
		roi     image.Rectangle
		fixture []byte
	}{
		{image.Pt(320, 180), image.Rect(80, 40, 240, 136), nativeFixture},
		{image.Pt(640, 360), image.Rect(128, 80, 448, 272), nativeFixtureLarge},
	} {
		a := regionAttempt{Source: image.Rectangle{Max: c.source}, Region: c.roi}
		*r = regionMeasurement{Result: "not verified", Source: a.Source, Region: a.Region, Attempts: append(attempts, a)}
		mark := func(stage string) {
			r.Stage = stage
			r.Attempts[len(r.Attempts)-1].Stage = stage
			if checkpoint != nil {
				checkpoint(stage)
			}
		}
		mark("start ROI attempt")
		err := measure(roicheck.WithStage(ctx, mark), r, c.source, c.roi, c.fixture)
		if err != nil {
			r.Error = err.Error()
			r.Result = "FAIL synthetic native GPU ROI"
			if errors.Is(err, frame.ErrSurfaceUnavailable) {
				r.Result = "UNAVAILABLE synthetic native GPU ROI"
			}
			lastErr = err
			r.Attempts[len(r.Attempts)-1].Error = r.Error
		} else {
			r.Result = "PASS synthetic native GPU ROI encoding, independent decoded crop geometry and content"
			if r.DiagnosticBuffered {
				r.Result += "; independent diagnostic required buffering/drain"
			}
			mark("complete ROI attempt")
		}
		// Save failed stage before replacing the measurement with the next
		// attempt. If a runtime fatal exit occurs, JSON still has geometry
		// and the exact last stage.
		if checkpoint != nil {
			checkpoint(r.Stage)
		}
		attempts = r.Attempts
		if err == nil {
			return nil
		}
	}
	return lastErr
}
func measureSurfaceRegion(ctx context.Context, r *regionMeasurement, sz image.Point, roi image.Rectangle, fixture []byte) (err error) {
	r.Result = "not verified"
	r.Source = image.Rectangle{Max: sz}
	r.Region = roi
	mark := func(stage string) { roicheck.Stage(ctx, stage) }
	// Close errors are also failures. Preserve the original failed stage
	// on successful cleanup, but persist a cleanup label before each native
	// close in case a native runtime abort happens during release.
	closeAt := func(stage string, closeFn func() error) {
		before := r.Stage
		mark(stage)
		e := closeFn()
		if e != nil {
			if err == nil {
				err = fmt.Errorf("%s: %w", stage, e)
			} else {
				err = errors.Join(err, fmt.Errorf("%s: %w", stage, e))
				mark(before)
			}
		} else {
			mark(before)
		}
	}
	mark("parse synthetic fixture")
	au, err := annexb.NewReader(bytes.NewReader(fixture), "h264").Next()
	if err != nil {
		return err
	}
	mark("open native ROI source decoder")
	d, err := hwcodec.SurfaceDecoderFactory(ctx, sz)
	if err != nil {
		return err
	}
	defer closeAt("close native ROI source decoder", d.Close)
	mark("decode native ROI source")
	f, err := d.DecodeSurface(ctx, au)
	if err != nil {
		return fmt.Errorf("native ROI source: %w", err)
	}
	defer closeAt("release native ROI source surface", f.Close)
	mark("open native ROI encoder")
	enc, err := hwcodec.SurfaceRegionEncoderFactory(hwcodec.Options{FPS: 30, Bitrate: 2_000_000})(ctx, sz, roi)
	if err != nil {
		return fmt.Errorf("native ROI encoder: %w", err)
	}
	defer closeAt("close native ROI encoder", enc.Close)
	mark("encode native ROI")
	start := time.Now()
	packet, err := enc.EncodeSurface(ctx, f, true)
	r.EncodeMS = float64(time.Since(start)) / 1e6
	if err != nil {
		return fmt.Errorf("native ROI encode: %w", err)
	}
	r.EncodedBytes = len(packet)
	// Explicit diagnostic readback; not part of the native crop pipeline.
	mark("decode ROI reference picture")
	sources, bufferedRef, err := verifyH264Pictures(ctx, sz, [][]byte{au})
	if err != nil {
		return fmt.Errorf("reference CPU decode: %w", err)
	}
	mark("decode cropped ROI verification picture")
	gotPictures, bufferedCrop, err := verifyH264Pictures(ctx, roi.Size(), [][]byte{packet})
	r.DiagnosticBuffered = bufferedRef || bufferedCrop
	if err != nil {
		return fmt.Errorf("cropped CPU diagnostic decode: %w", err)
	}
	if len(sources) != 1 || len(gotPictures) != 1 {
		return errors.New("missing ROI verification picture")
	}
	source, got := sources[0], gotPictures[0]
	mark("verify ROI geometry and pixels")
	if got == nil || source == nil || got.Bounds().Size() != roi.Size() || source.Bounds().Size() != sz {
		return errors.New("native ROI diagnostic geometry mismatch")
	}
	var total, n int64
	for y := 0; y < got.Height; y++ {
		for x := 0; x < got.Width; x++ {
			a, b := source.Row(y+roi.Min.Y, x+roi.Min.X, 1), got.Row(y, x, 1)
			for k := 0; k < 3; k++ {
				v := int(a[k]) - int(b[k])
				if v < 0 {
					v = -v
				}
				total += int64(v)
				n++
			}
		}
	}
	r.MeanAbsoluteRGBError = float64(total) / float64(n)
	if r.MeanAbsoluteRGBError > 20 {
		return fmt.Errorf("native ROI RGB mean absolute error %.2f > 20", r.MeanAbsoluteRGBError)
	}
	return nil
}
