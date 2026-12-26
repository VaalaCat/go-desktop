//go:build darwin

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/internal/checkpattern"
	"os"
	"time"

	"github.com/VaalaCat/go-desktop/backend/darwin/nativecapture"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// This check runs only with the explicit --capture-surface flag. It neither
// requests a grant nor writes real desktop pixels or a screenshot to disk.
func runCaptureSurface(displayID string, automated bool, r *nativeCaptureResult) (ret error) {
	r.Result = "not verified"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p := nativecapture.NewProvider(nativecapture.Options{FPS: 15, ShowsCursor: true})
	c, e := p.Open(ctx, desktop.Spec{DisplayID: displayID})
	if e != nil {
		return e
	}
	defer func() {
		ret = errors.Join(ret, c.Close())
		if stats, ok := c.(desktop.CaptureCallbackStatsSource); ok {
			v := stats.CaptureCallbackStats()
			r.CloseCallbacks = &v
		}
	}()
	if backend, ok := c.(interface{ Backend() string }); ok {
		r.Backend = backend.Backend()
	}
	if stats, ok := c.(desktop.CaptureStatsSource); ok {
		defer func() { r.Stats = stats.CaptureStats() }()
	}
	if stats, ok := c.(desktop.CaptureCallbackStatsSource); ok {
		defer func() { r.Callbacks = stats.CaptureCallbackStats() }()
	}
	src := c.(frame.SurfaceSource)
	first, ch, e := src.SnapshotSurface(ctx)
	if e != nil {
		return e
	}
	desc, e := first.Surface.Desc()
	if e != nil {
		first.Close()
		return e
	}
	enc, e := hwcodec.SurfaceEncoderFactory(hwcodec.Options{FPS: 15, Bitrate: 6_000_000})(ctx, desc.Size)
	if e != nil {
		first.Close()
		return e
	}
	defer enc.Close()
	verify, e := hwcodec.DecoderFactory(ctx, desc.Size)
	if e != nil {
		first.Close()
		return e
	}
	defer verify.Close()
	if automated {
		restore, e := checkpattern.Prepare()
		if e != nil {
			first.Close()
			return e
		}
		defer restore()
		checkpattern.Begin(os.Stdout)
		defer checkpattern.End(os.Stdout)
		checkpattern.Paint(os.Stdout, checkpattern.Magenta)
	} else {
		fmt.Println("Native capture opened. Move a window or otherwise change the selected display visibly during the next 15 seconds. No desktop screenshot will be written.")
	}
	var patternA *frame.Buffer
	var last [sha256.Size]byte
	var haveLast bool
	check := func(f frame.SurfaceFrame) error {
		m := nativeCaptureMeasurement{Descriptor: desc, Sequence: f.Sequence}
		t := time.Now()
		data, e := enc.EncodeSurface(ctx, f, len(r.Frames) == 0)
		m.NativeEncodeMS = float64(time.Since(t)) / 1e6
		// Release the captured surface immediately after encoder completion.
		f.Close()
		if e != nil {
			return e
		}
		m.EncodedBytes = len(data)
		b, e := verify.Decode(ctx, data)
		if e != nil {
			return e
		}
		if b.Width != desc.Size.X || b.Height != desc.Size.Y {
			return errors.New("native capture transcode dimensions mismatch")
		}
		digest := sha256.Sum256(b.Pix)
		if automated {
			if patternA == nil && checkpattern.Count(b, checkpattern.Magenta) >= checkpattern.MinimumPixels {
				patternA = b.Clone()
				checkpattern.Paint(os.Stdout, checkpattern.Green)
			} else if patternA != nil {
				n := checkpattern.Transition(patternA, b)
				if n >= checkpattern.MinimumPixels {
					r.FixtureTransitionPixels = n
					r.DistinctDecodedPictures = true
				}
			}
		} else if haveLast && digest != last {
			r.DistinctDecodedPictures = true
		}
		last = digest
		haveLast = true
		r.Frames = append(r.Frames, m)
		if !automated {
			fmt.Printf("native display surface sequence=%d, %s %v, %.2fms, %d compressed bytes\n", m.Sequence, m.Descriptor.Kind, m.Descriptor.Size, m.NativeEncodeMS, m.EncodedBytes)
		}
		return nil
	}
	seq := first.Sequence
	if e = check(first); e != nil {
		return e
	}
	limit := 8
	if automated {
		limit = 180
	}
	for len(r.Frames) < limit && !r.DistinctDecodedPictures {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
		f, next, e := src.SnapshotSurface(ctx)
		if e != nil {
			return e
		}
		ch = next
		if f.Sequence == seq {
			f.Close()
			continue
		}
		seq = f.Sequence
		if e = check(f); e != nil {
			return e
		}
	}
	if !r.DistinctDecodedPictures {
		return errors.New("native capture emitted frames, but no changed decoded picture was verified")
	}
	r.Result = "PASS actual ScreenCaptureKit -> native IOSurface -> VideoToolbox hardware encoder; distinct pictures verified"
	if automated {
		r.Result = "PASS actual ScreenCaptureKit -> IOSurface -> VideoToolbox; automatic color transition verified"
	}
	return nil
}
