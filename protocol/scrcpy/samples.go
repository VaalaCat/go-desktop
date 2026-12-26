package scrcpy

import (
	"context"
	"fmt"
	"io"

	"github.com/VaalaCat/go-desktop/media"
)

// Samples adapts the packet stream to the existing media.Reader contract.
// Like the upstream v5.2 packet merger, the most recent configuration is
// prepended to every key frame. On capture rotation it is reset to avoid
// reusing parameter sets from an old encoder. One reader at a time.
type Samples struct {
	video         *Video
	session       Session
	config        []byte
	discontinuity bool
}

var _ media.Reader = (*Samples)(nil)

// OpenSamples has the same handshake and stream ownership as OpenVideo.
func OpenSamples(ctx context.Context, r io.ReadCloser, opts VideoOptions) (*Samples, error) {
	v, e := OpenVideo(ctx, r, opts)
	if e != nil {
		return nil, e
	}
	return &Samples{video: v}, nil
}

func (s *Samples) DeviceName() string { return s.video.DeviceName() }
func (s *Samples) Codec() media.Codec { return s.video.Codec() }

// Session returns the capture generation of the last returned sample.
// It may change even if two capture sessions have the same pixel dimensions.
// Call on the same goroutine as Next.
func (s *Samples) Session() Session { return s.session }

func (s *Samples) Close() error { return s.video.Close() }

func (s *Samples) Next(ctx context.Context) (media.Sample, error) {
	for {
		p, e := s.video.NextPacket(ctx)
		if e != nil {
			return media.Sample{}, e
		}
		switch p.Kind {
		case SessionPacket:
			s.config = nil
			s.discontinuity = true
		case ConfigPacket:
			s.discontinuity = true
			if s.video.Codec() != media.H264 && s.video.Codec() != media.H265 {
				// Upstream only merges H26x. Preserve other codec configuration
				// as its own owned setup packet, explicitly not a display frame.
				s.session = p.Session
				return media.Sample{Codec: s.video.Codec(), TrackID: 1, Data: p.Data, TimeScale: 1_000_000, Configuration: true, Discontinuity: true}, nil
			}
			s.config = p.Data
		case FramePacket:
			if s.discontinuity && !p.Keyframe {
				// A reset cannot expose undecodable interframes. Do not
				// manufacture a keyframe or carry stale configuration.
				continue
			}
			if p.Keyframe && len(s.config) != 0 {
				if len(p.Data) > s.video.opts.MaxPacketBytes-len(s.config) {
					_ = s.Close()
					return media.Sample{}, fmt.Errorf("%w: merged AU exceeds packet limit", ErrProtocol)
				}
				data := make([]byte, len(s.config)+len(p.Data))
				copy(data, s.config)
				copy(data[len(s.config):], p.Data)
				p.Data = data
			}
			sample := media.Sample{Codec: s.video.Codec(), TrackID: 1, Data: p.Data, PTS: p.PTS, TimeScale: 1_000_000, Keyframe: p.Keyframe, Discontinuity: s.discontinuity}
			s.session = p.Session
			s.discontinuity = false
			return sample, nil
		}
	}
}
