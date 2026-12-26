package session

import (
	"context"
	"errors"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
)

// Legacy H.264 factories capture their initial bitrate in a caller-owned
// closure. Only apply runtime changes if the caller supplies that initial
// budget explicitly and the returned encoder supports live updates. Unlike
// the generic provider, reopening the legacy factory cannot set a new rate.
type legacyRateBinding struct {
	bitrate  int
	changed  time.Time
	disabled bool
}

func (r *legacyRateBinding) closed() {
	r.bitrate = 0
	r.changed = time.Time{}
	// A rejected setter remains disabled for the session; do not hammer it
	// each time the hybrid policy switches back to native video.
}

func (r *legacyRateBinding) encode(ctx context.Context, rate *rateController, initial int, encoder any, run func() ([]byte, error)) ([]byte, error) {
	if rate == nil {
		return run()
	}
	start := time.Now()
	defer func() { rate.codecTime += time.Since(start) }()
	if !r.disabled && initial >= 1000 && initial <= 100_000_000 {
		if r.bitrate == 0 {
			r.bitrate = initial
		}
		want := rate.bitrate
		delta := want - r.bitrate
		if delta < 0 {
			delta = -delta
		}
		if want != r.bitrate && (delta >= r.bitrate/8 || want == rate.minRate || want == rate.maxRate) && (r.changed.IsZero() || start.Sub(r.changed) >= liveRateInterval) {
			err := setEncoderRate(ctx, encoder, want)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err == nil {
				r.bitrate, r.changed = want, start
			} else {
				r.disabled = true
				if !errors.Is(err, video.ErrUnsupported) {
					// Caller abandons the possibly damaged encoder and follows
					// the existing lossless fallback or reset-on-failure path.
					return nil, err
				}
			}
		}
	}
	return run()
}

// The public video.BitrateController contract is structural, keeping legacy
// H.264 encoder interfaces and third-party video providers source compatible.
func setEncoderRate(ctx context.Context, encoder any, want int) error {
	controller, ok := encoder.(interface {
		SetBitrate(context.Context, int) error
	})
	if !ok {
		return video.ErrUnsupported
	}
	cc, cancel := context.WithTimeout(ctx, codecFrameTimeout)
	defer cancel()
	return controller.SetBitrate(cc, want)
}
