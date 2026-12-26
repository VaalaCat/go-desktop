//go:build darwin

package hwcodec

import (
	"context"
	"errors"

	"github.com/VaalaCat/go-desktop/codec/video"
)

var _ video.BitrateController = (*darwinNativeVideoEncoder)(nil)

// SetBitrate changes the existing compression session's AverageBitRate.
// The session is not recreated and the reference chain, timestamps and
// pending picture ownership are unchanged.
func (e *darwinNativeVideoEncoder) SetBitrate(ctx context.Context, bitsPerSecond int) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.pending != nil {
		return video.ErrAgain
	}
	if err := video.ValidateBitrate(bitsPerSecond); err != nil {
		return err
	}
	if bitsPerSecond == e.cfg.Bitrate {
		return nil
	}
	controller, ok := e.enc.(video.BitrateController)
	if !ok {
		return video.ErrUnsupported
	}
	if err := controller.SetBitrate(ctx, bitsPerSecond); err != nil {
		return err
	}
	e.cfg.Bitrate = bitsPerSecond
	return nil
}

func (e *macSurfaceEncoder) SetBitrate(ctx context.Context, bitsPerSecond int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := video.ValidateBitrate(bitsPerSecond); err != nil {
		return err
	}
	if e.bitrate == bitsPerSecond {
		return nil
	}
	if e.session == 0 {
		return video.ErrClosed
	}
	bits := int32(bitsPerSecond)
	num := e.c.number(0, 3, &bits)
	if num == 0 {
		return errors.New("hwcodec: native bitrate property allocation")
	}
	defer e.c.release(num)
	if st := e.a.property(e.session, e.a.bitrate, num); st != 0 {
		err := vtError("VTSessionSetProperty AverageBitRate", st)
		// Documented VideoToolbox PropertyNotSupported / PropertyReadOnly.
		// Other driver errors cannot be treated as a guaranteed no-op.
		if st == -12900 || st == -12901 {
			return errors.Join(video.ErrUnsupported, err)
		}
		return err
	}
	e.bitrate = bitsPerSecond
	return nil
}

func (e *macRegionEncoder) SetBitrate(ctx context.Context, bitsPerSecond int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failed {
		return video.ErrClosed
	}
	// Keep the Metal destination and hardware encoder session intact.
	controller, ok := e.enc.(video.BitrateController)
	if !ok {
		return video.ErrUnsupported
	}
	return controller.SetBitrate(ctx, bitsPerSecond)
}
