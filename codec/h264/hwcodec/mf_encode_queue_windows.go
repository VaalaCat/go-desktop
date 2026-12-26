//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"
	"errors"
	"fmt"
	"io"

	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfwire"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// mfQueuedAV1Encoder accepts native input independently of output. Some
// AV1 hardware MFTs need additional real inputs or EOS before emitting data.
// All COM state and retained sample releases run on the dedicated MTA.
type mfQueuedAV1Encoder struct {
	cfg                                        video.EncoderConfig
	core                                       *mfSurfaceEncoder
	pending                                    mfEncodeQueue
	events                                     mfDecoderEvents
	clock                                      mfwire.RelativeClock
	lastPTS, lastMF                            int64
	accepted, flushed, drained, closed, failed bool
}

func (e *mfQueuedAV1Encoder) resetNative() {
	e.core.shutdownNative()
	e.pending.clear()
	e.events = mfDecoderEvents{}
	e.flushed, e.drained = false, false
}
func (e *mfQueuedAV1Encoder) fail(err error) error {
	e.failed = true
	_ = e.core.worker.run(func() error { e.resetNative(); return nil })
	return mfVideoError(err)
}
func (e *mfQueuedAV1Encoder) Send(ctx context.Context, input video.Input) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := input.Validate(e.cfg); err != nil {
		return err
	}
	// Never abandon already accepted pictures to honor a reset/keyframe.
	if e.flushed && !e.drained || input.ForceKeyframe && e.pending.Len() != 0 || e.pending.Full() {
		return video.ErrAgain
	}
	absolute, err := mfRescale(input.PTS, int64(input.TimeScale), mfTimeScale)
	if err != nil {
		return err
	}
	if e.accepted && (input.PTS <= e.lastPTS || absolute <= e.lastMF) {
		return errors.New("hwcodec: non-increasing native AV1 encoder PTS")
	}
	reset := !e.accepted || e.drained || input.ForceKeyframe || !e.core.started
	clock := e.clock
	// Present a zero-based generation epoch to the hardware while retaining
	// exact caller PTS for output correlation. Do not guess a driver offset.
	if reset {
		clock = mfwire.RelativeClock{Origin: input.PTS, Scale: int64(input.TimeScale)}
	}
	pts, err := clock.ToMF(input.PTS)
	if err != nil {
		return err
	}
	lease, err := input.Surface.Retain()
	if err != nil {
		return err
	}
	defer lease.Close()
	err = lease.Use(ctx, func(d frame.SurfaceDesc, native any) error {
		h, ok := native.(frame.D3D11TextureHandle)
		if !ok || d.Kind != frame.SurfaceD3D11Texture || d.Size != e.core.inputSize() {
			return fmt.Errorf("%w: incompatible AV1 encoder surface", frame.ErrSurfaceUnavailable)
		}
		return e.core.worker.run(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			// A retry after opening but before admission must not repeatedly
			// discard an asynchronously obtained NeedInput credit.
			if reset && e.core.transform != nil && e.core.started {
				e.resetNative()
			}
			if e.core.transform == nil {
				if err := e.core.open(h); err != nil {
					return err
				}
			}
			m := e.core.transform
			if err := e.events.poll(m); err != nil {
				return err
			}
			if m.events != nil && e.events.input == 0 {
				return video.ErrAgain
			}
			tex, sub, err := e.core.sampleTexture(d, h)
			if err != nil {
				return err
			}
			defer tex.Release()
			s, err := nativeTextureSample(tex, sub, pts, e.core.duration)
			if err != nil {
				return err
			}
			if !e.core.started {
				s.Attributes().SetUINT32(&sys.MFSampleExtension_Discontinuity, 1)
			}
			hr := m.t.ProcessInput(m.in, s, 0)
			if hr == sys.MF_E_NOTACCEPTING {
				s.Release()
				// Retry only after a fresh async credit (or synchronous output).
				if m.events != nil && e.events.input > 0 {
					e.events.input--
				}
				return video.ErrAgain
			}
			if hr.Failed() {
				s.Release()
				return mfCheck("AV1 native ProcessInput", hr)
			}
			if m.events != nil {
				e.events.input--
			}
			// The MFT takes its own reference to the snapshot on success.
			// Keep ours until matching output or shutdown as well, bounded by
			// the queue's count/byte admission. The caller can close its source.
			if err := e.pending.accept(mfEncodeItem{timestamp: pts, pts: input.PTS, reset: reset, release: s.Release}); err != nil {
				s.Release()
				// Already consumed: this is terminal, never ErrAgain.
				return err
			}
			e.core.started = true
			return nil
		})
	})
	if err != nil {
		if errors.Is(err, video.ErrAgain) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return e.fail(err)
	}
	e.clock = clock
	e.accepted = true
	e.lastPTS = input.PTS
	e.lastMF = absolute
	e.flushed = false
	return nil
}
func (e *mfQueuedAV1Encoder) Receive(ctx context.Context) (media.Sample, error) {
	if e.closed || e.failed {
		return media.Sample{}, video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return media.Sample{}, err
	}
	if e.drained {
		return media.Sample{}, io.EOF
	}
	var out media.Sample
	err := e.core.worker.run(func() error {
		m := e.core.transform
		if m == nil {
			return video.ErrAgain
		}
		if err := e.events.poll(m); err != nil {
			return err
		}
		if m.events != nil && e.events.output == 0 {
			if e.flushed && e.events.drain {
				return io.EOF
			}
			return video.ErrAgain
		}
		index := -1
		b, err := e.core.pullCorrelated(func(actual int64) (bool, error) {
			i, err := e.pending.match(actual)
			if err != nil {
				return false, err
			}
			index = i
			return e.pending.items[i].reset, nil
		}, true)
		if m.events != nil {
			e.events.output--
		}
		if errors.Is(err, errMFEncoderNoOutput) {
			if e.flushed && (m.events == nil || e.events.drain && e.events.output == 0) {
				return io.EOF
			}
			return video.ErrAgain
		}
		if err != nil {
			return err
		}
		if index < 0 {
			return errors.New("hwcodec: AV1 output lacks accepted input")
		}
		item := e.pending.items[index]
		key, err := mfPacketHasKey(e.core.spec, b, e.core.header)
		if err != nil || item.reset && !key || len(b) == 0 || len(b) > e.cfg.MaxSampleBytes {
			return errors.New("hwcodec: invalid AV1 encoder packet or missing reset keyframe")
		}
		out = media.Sample{Codec: media.AV1, Data: b, PTS: item.pts, TimeScale: e.cfg.TimeScale, Keyframe: key, Discontinuity: item.reset}
		if e.core.hasDTS {
			out.DTS, err = e.clock.FromMF(e.core.lastDTS)
			if err != nil {
				return err
			}
			out.HasDTS = true
		}
		e.pending.remove(index)
		return nil
	})
	if errors.Is(err, io.EOF) {
		if e.pending.Len() != 0 {
			return media.Sample{}, e.fail(fmt.Errorf("hwcodec: AV1 encoder drain ended with %d accepted pictures missing", e.pending.Len()))
		}
		e.drained = true
		return media.Sample{}, io.EOF
	}
	if err != nil && !errors.Is(err, video.ErrAgain) {
		return media.Sample{}, e.fail(err)
	}
	return out, err
}
func (e *mfQueuedAV1Encoder) Flush(ctx context.Context) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.flushed {
		return nil
	}
	e.flushed = true
	if !e.accepted || e.drained || !e.core.started {
		e.drained = true
		return nil
	}
	err := e.core.worker.run(func() error {
		for _, msg := range []uint32{sys.MFT_MESSAGE_NOTIFY_END_OF_STREAM, sys.MFT_MESSAGE_COMMAND_DRAIN} {
			if hr := e.core.transform.t.ProcessMessage(msg, uintptr(e.core.transform.in)); hr.Failed() {
				return mfCheck("native AV1 encoder drain", hr)
			}
		}
		return nil
	})
	if err != nil {
		return e.fail(err)
	}
	return nil
}
func (e *mfQueuedAV1Encoder) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	_ = e.core.worker.run(func() error { e.resetNative(); return nil })
	return e.core.Close()
}
