package host

import (
	"context"
	"errors"
	"io"

	"github.com/VaalaCat/go-desktop/internal/hostwake"
	"github.com/VaalaCat/go-desktop/media"

	native "github.com/VaalaCat/go-desktop/protocol/session"
)

// ErrVideoPending indicates that the next encoded packet has not arrived.
// It is not a lost or skipped packet. Continue pumping the host transport.
var ErrVideoPending = errors.New("session host: no pending video packet")

type VideoInfo struct {
	Width, Height          int
	Sequence               uint64
	Reset                  bool
	Bytes                  int // total configuration + payload bytes
	Codec                  media.Codec
	ConfigBytes, DataBytes int
	PTS                    int64
	TimeScale              uint32
	Keyframe               bool
}

func videoInfo(p native.VideoPacket) VideoInfo {
	return VideoInfo{Width: p.Size.X, Height: p.Size.Y, Sequence: p.Sequence, Reset: p.Reset, Bytes: len(p.Config) + len(p.Payload()), Codec: p.Codec, ConfigBytes: len(p.Config), DataBytes: len(p.Payload()), PTS: p.PTS, TimeScale: p.TimeScale, Keyframe: p.Keyframe}
}
func (s *Session) videoLoop(ctx context.Context, c *native.Client) {
	for {
		p, e := c.NextVideo(ctx)
		if e != nil {
			s.finish(e)
			return
		}
		s.mu.Lock()
		if s.status != Ready {
			s.mu.Unlock()
			return
		}
		s.videoPacket = p
		s.mu.Unlock()
		hostwake.Signal(s.change.Wake())
		// Video dependencies must not be silently overwritten. A consumer who
		// stops reading pauses the visual request stream, not input or metadata.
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

// VideoOnly reports whether the client consumes only encoded video packets.
func (s *Session) VideoOnly() bool { return s.videoOnly }

func (s *Session) VideoInfo() (VideoInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := videoInfo(s.videoPacket)
	return i, s.videoOnly && i.Bytes > 0 && s.status == Ready
}
func (s *Session) consumeVideoLocked() {
	s.videoPacket = native.VideoPacket{}
	select {
	case s.visualConsumed <- struct{}{}:
	default:
	}
}

// TakeVideo transfers ownership of the next packet. Consuming it lets the
// client refill its two-request window.
func (s *Session) TakeVideo() (native.VideoPacket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.videoOnly || s.status != Ready {
		return native.VideoPacket{}, ErrClosed
	}
	if len(s.videoPacket.Payload()) == 0 {
		return native.VideoPacket{}, ErrVideoPending
	}
	p := s.videoPacket
	s.consumeVideoLocked()
	return p, nil
}

// CopyVideo copies a single complete packet and atomically consumes it. An
// undersized destination returns metadata + io.ErrShortBuffer without consuming.
func (s *Session) CopyVideo(dst []byte) (VideoInfo, error) {
	if s.MultiCodec() {
		return VideoInfo{}, native.ErrUnsupported
	}
	return s.CopyVideoV2(dst)
}

// CopyVideoV2 exports configuration followed by the complete encoded access
// unit. A short buffer never consumes the ordered packet. Legacy H264 has
// no separate configuration and the payload remains the exact Annex-B bytes.
func (s *Session) CopyVideoV2(dst []byte) (VideoInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.videoOnly || s.status != Ready {
		return VideoInfo{}, ErrClosed
	}
	i := videoInfo(s.videoPacket)
	if i.Bytes == 0 {
		return i, ErrVideoPending
	}
	if len(dst) < i.Bytes {
		return i, io.ErrShortBuffer
	}
	copy(dst[:i.ConfigBytes], s.videoPacket.Config)
	copy(dst[i.ConfigBytes:i.Bytes], s.videoPacket.Payload())
	s.consumeVideoLocked()
	return i, nil
}
