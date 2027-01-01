package host

import (
	"context"
	"errors"
	"io"

	"github.com/VaalaCat/go-desktop/internal/hostwake"
	"github.com/VaalaCat/go-desktop/media"

	native "github.com/VaalaCat/go-desktop/protocol/session"
)

var ErrVisualPending = errors.New("session host: no pending visual update")

type VisualInfo struct {
	Mode                                        native.VisualMode
	Width, Height, Stride                       int
	Sequence                                    uint64
	DeliveryID                                  uint32
	Reset                                       bool
	Bytes                                       int
	RegionX, RegionY, RegionWidth, RegionHeight int
	FrameBytes, VideoBytes                      int
	Codec                                       media.Codec
	ConfigBytes, DataBytes                      int
	PTS                                         int64
	TimeScale                                   uint32
	Keyframe                                    bool
}

func visualInfo(v native.VisualUpdate) VisualInfo {
	sz := v.Size()
	i := VisualInfo{Mode: v.Mode, Width: sz.X, Height: sz.Y, Sequence: v.Sequence(), DeliveryID: v.DeliveryID, Reset: v.Reset}
	if v.Mode == native.VisualH264 || v.Mode == native.VisualRegion {
		p := videoInfo(v.Video)
		i.VideoBytes = p.Bytes
		i.Codec = p.Codec
		i.ConfigBytes = p.ConfigBytes
		i.DataBytes = p.DataBytes
		i.PTS = p.PTS
		i.TimeScale = p.TimeScale
		i.Keyframe = p.Keyframe
	}
	if (v.Mode == native.VisualLossless || v.Mode == native.VisualRegion) && v.Frame.Buffer != nil {
		i.FrameBytes = len(v.Frame.Buffer.Pix)
		i.Stride = v.Frame.Buffer.Stride
	}
	i.Bytes = i.FrameBytes + i.VideoBytes
	if v.Mode == native.VisualRegion {
		i.RegionX, i.RegionY = v.Region.Min.X, v.Region.Min.Y
		i.RegionWidth, i.RegionHeight = v.Region.Dx(), v.Region.Dy()
	}
	return i
}
func (s *Session) visualLoop(ctx context.Context, c *native.Client) {
	for {
		v, err := c.NextVisual(ctx)
		if err != nil {
			s.finish(err)
			return
		}
		s.mu.Lock()
		if s.status != Ready {
			s.mu.Unlock()
			return
		}
		s.visual = v
		if v.Mode == native.VisualLossless {
			s.frameInfo = info(v.Frame)
		}
		s.mu.Unlock()
		hostwake.Signal(s.change.Wake())
		select {
		case <-ctx.Done():
			return
		case <-c.Done():
			s.finish(c.Err())
			return
		case <-s.visualConsumed:
		}
	}
}
func (s *Session) VisualInfo() (VisualInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := visualInfo(s.visual)
	return i, !s.videoOnly && s.status == Ready && i.Mode != native.VisualNone
}
func (s *Session) consumeVisualLocked() {
	s.lastVisualDelivery = s.visual.DeliveryID
	s.visual = native.VisualUpdate{}
	select {
	case s.visualConsumed <- struct{}{}:
	default:
	}
}

// TakeVisual transfers the one available ordered update to the Go host.
// Lossless Frame pixels are immutable; video Data belongs to the caller.
// Consuming either kind permits one further request, including idle repair.
func (s *Session) TakeVisual() (native.VisualUpdate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.videoOnly || s.status != Ready {
		return native.VisualUpdate{}, ErrClosed
	}
	v := s.visual
	if v.Mode == native.VisualNone {
		return v, ErrVisualPending
	}
	s.consumeVisualLocked()
	return v, nil
}

// CopyVisual atomically exports BGRA (lossless), Annex-B (H264), or BGRA
// followed by Annex-B (region). A short
// destination exposes metadata without consuming the pending visual credit.
func (s *Session) CopyVisual(dst []byte) (VisualInfo, error) {
	if s.MultiCodec() {
		return VisualInfo{}, native.ErrUnsupported
	}
	return s.CopyVisualV3(dst)
}

// CopyVisualV3 exports BGRA (if present), codec configuration, then access
// unit. Configuration and payload have independent lengths in VisualInfo.
func (s *Session) CopyVisualV3(dst []byte) (VisualInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.videoOnly || s.status != Ready {
		return VisualInfo{}, ErrClosed
	}
	if s.visual.Preview != nil {
		return VisualInfo{}, ErrVisualPending
	}
	i := visualInfo(s.visual)
	if i.Mode == native.VisualRaster {
		return i, native.ErrUnsupported
	}
	if i.Mode == native.VisualNone {
		return i, ErrVisualPending
	}
	if len(dst) < i.Bytes {
		return i, io.ErrShortBuffer
	}
	if i.FrameBytes > 0 {
		copy(dst[:i.FrameBytes], s.visual.Frame.Buffer.Pix)
	}
	if i.VideoBytes > 0 {
		copy(dst[i.FrameBytes:i.FrameBytes+i.ConfigBytes], s.visual.Video.Config)
		copy(dst[i.FrameBytes+i.ConfigBytes:i.Bytes], s.visual.Video.Payload())
	}
	s.consumeVisualLocked()
	return i, nil
}

// ReportPresentation indicates renderer progress for a reliable visual update.
// Use VisualSubmitted for Canvas draws and VisualPresented only for an actual
// presentation callback. It is nonblocking and does not grant picture credit.
func (s *Session) ReportPresentation(id uint32, stage native.VisualStage) error {
	c, err := s.sessionClient()
	if err != nil {
		return err
	}
	return c.ReportPresentation(id, stage)
}

// LastVisualDeliveryID returns the most recently consumed visual token for
// host ABIs that copy their visual payload into a caller-owned buffer.
func (s *Session) LastVisualDeliveryID() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastVisualDelivery
}
