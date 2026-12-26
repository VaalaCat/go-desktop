package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/checkpattern"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

type nativeSessionResult struct {
	Result, Error                           string
	Frames                                  int
	EncodedPackets                          int
	EncodedBytes                            uint64
	Bytes                                   uint64
	MagentaPixels, GreenPixels, CyanPixels  int
	BaselineMagentaPixels, NewMagentaPixels int
	MaxObservedPhasePixels                  int
	IdleMS                                  int64
	NativeDecoded                           frame.SurfaceDesc
	CPUReadbackCalls                        uint64
	CaptureStats                            desktop.CaptureStats
	CallbackStats                           desktop.CaptureCallbackStats
}
type strictSessionSource struct {
	src   frame.SurfaceSource
	calls atomic.Uint64
}

func (s *strictSessionSource) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return s.src.SnapshotSurface(ctx)
}
func (s *strictSessionSource) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	s.calls.Add(1)
	return frame.Frame{}, nil, errors.New("diagnostic: server CPU readback prohibited")
}

// Runs only with the explicit --native-session flag. The terminal paints
// A/B/C, native renderer path receives leased surfaces; a separate diagnostic
// CPU-buffer decoder checks the colors of the exact same compressed packets.
// No desktop pictures are written, and the local pipe never opens a socket.
func runNativeSession(display, renderNode string, r *nativeSessionResult) (ret error) {
	r.Result = "not verified"
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	restore, err := checkpattern.Prepare()
	if err != nil {
		return err
	}
	defer restore()
	p, err := nativeSessionProvider(renderNode)
	if err != nil {
		return err
	}
	d, err := p.Open(ctx, desktop.Spec{DisplayID: display})
	if err != nil {
		return err
	}
	defer func() {
		ret = errors.Join(ret, d.Close())
		if ret != nil {
			r.Result = "not verified"
		}
	}()
	source, ok := d.(frame.SurfaceSource)
	if !ok {
		return frame.ErrSurfaceUnavailable
	}
	strict := &strictSessionSource{src: source}
	defer func() {
		r.CPUReadbackCalls = strict.calls.Load()
		if x, ok := d.(desktop.CaptureStatsSource); ok {
			r.CaptureStats = x.CaptureStats()
		}
		if x, ok := d.(desktop.CaptureCallbackStatsSource); ok {
			r.CallbackStats = x.CaptureCallbackStats()
		}
	}()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- session.NewServer(strict, session.ServerConfig{TrustedStream: true, NativeVideoOnly: true, VideoEncoder: hwcodec.SurfaceEncoderFactory(hwcodec.Options{FPS: 15, Bitrate: 6_000_000})}).ServeConn(ctx, a)
	}()
	defer func() {
		cancel()
		a.Close()
		b.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			ret = errors.Join(ret, errors.New("diagnostic: server teardown timeout"))
		}
	}()
	c, err := session.Connect(ctx, b, session.ClientConfig{TrustedStream: true, Requested: session.FeatureNativeVideo})
	if err != nil {
		return err
	}
	defer c.Close()
	v := &session.VideoDecoder{Factory: hwcodec.SurfaceDecoderFactory}
	defer v.Close()
	var verify h264.Decoder
	defer func() {
		if verify != nil {
			verify.Close()
		}
	}()
	// Decode before painting the terminal fixture, so a stray magenta
	// desktop pixel cannot satisfy phase A and prematurely advance B.
	readPixels := func(phase context.Context) (*frame.Buffer, error) {
		p, err := c.NextVideo(phase)
		if err != nil {
			return nil, err
		}
		r.EncodedPackets++
		r.EncodedBytes += uint64(len(p.AnnexB))
		f, err := v.Decode(phase, p)
		if err != nil {
			return nil, err
		}
		r.NativeDecoded, err = f.Surface.Desc()
		f.Close()
		if err != nil {
			return nil, err
		}
		if p.Reset {
			if verify != nil {
				verify.Close()
			}
			verify, err = hwcodec.DecoderFactory(phase, p.Size)
			if err != nil {
				return nil, err
			}
		}
		if verify == nil {
			return nil, errors.New("diagnostic: missing reset packet")
		}
		pixels, err := verify.Decode(phase, p.AnnexB)
		if err != nil {
			return nil, err
		}
		r.Frames++
		r.Bytes += uint64(len(p.AnnexB))
		return pixels, nil
	}
	before, err := readPixels(ctx)
	if err != nil {
		return fmt.Errorf("native Session baseline: %w", err)
	}
	before = before.Clone()
	r.BaselineMagentaPixels = checkpattern.Count(before, checkpattern.Magenta)
	checkpattern.Begin(os.Stdout)
	defer checkpattern.End(os.Stdout)
	waitPhase := func(previous *frame.Buffer, from, to checkpattern.Phase) (*frame.Buffer, int, error) {
		checkpattern.Paint(os.Stdout, to)
		phase, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		best := 0
		for {
			pixels, err := readPixels(phase)
			if err != nil {
				return nil, best, err
			}
			count := checkpattern.Introduced(before, pixels, to)
			if previous != nil {
				count = checkpattern.IntroducedTransition(before, previous, pixels, from, to)
			}
			best = max(best, count)
			r.MaxObservedPhasePixels = max(r.MaxObservedPhasePixels, count)
			if count >= checkpattern.MinimumPixels {
				return pixels.Clone(), count, nil
			}
		}
	}
	first, n, err := waitPhase(nil, checkpattern.Magenta, checkpattern.Magenta)
	r.NewMagentaPixels = n
	if first != nil {
		r.MagentaPixels = checkpattern.Count(first, checkpattern.Magenta)
	}
	if err != nil {
		return fmt.Errorf("native Session A: %w", err)
	}
	second, n, err := waitPhase(first, checkpattern.Magenta, checkpattern.Green)
	r.GreenPixels = n
	if err != nil {
		return fmt.Errorf("native Session B: %w", err)
	}
	t := time.Now()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(1250 * time.Millisecond):
	}
	r.IdleMS = time.Since(t).Milliseconds()
	_, n, err = waitPhase(second, checkpattern.Green, checkpattern.Cyan)
	r.CyanPixels = n
	if err != nil {
		return fmt.Errorf("native Session C: %w", err)
	}
	if strict.calls.Load() != 0 {
		return errors.New("diagnostic: server CPU fallback")
	}
	if x, ok := d.(desktop.CaptureCallbackStatsSource); ok && x.CaptureCallbackStats().CPUMaps != 0 {
		return errors.New("diagnostic: native capture mapped CPU pixels")
	}
	r.Result = "PASS actual native capture -> hardware H264 -> native Session -> native decoder; separate diagnostic color validation A/B/idle/C"
	return nil
}
