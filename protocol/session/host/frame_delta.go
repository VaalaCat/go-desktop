package host

import (
	"github.com/VaalaCat/go-desktop/frame"
	native "github.com/VaalaCat/go-desktop/protocol/session"
)

// CopyFrameDelta atomically copies the pending exact update as packed BGRA
// rectangles. The supplied after sequence must refer to the host's actual
// rendered pixels. A short buffer never consumes the ordered visual credit.
// Video and other visual modes use their dedicated ordered APIs instead.
func (s *Session) CopyFrameDelta(after uint64, dst []byte) (frame.PixelDelta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil || s.videoOnly {
		return frame.PixelDelta{}, ErrClosed
	}
	if s.visual.Mode != native.VisualLossless {
		return frame.PixelDelta{}, ErrVisualPending
	}
	f := frame.AsPixelFrame(s.visual.Frame)
	if s.visual.Reset {
		after = 0
	}
	d, err := f.CopyDelta(after, dst)
	if err == nil {
		s.consumeVisualLocked()
	}
	return d, err
}
