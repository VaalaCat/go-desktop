package host

import (
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

type Lane uint8

const (
	Control Lane = iota
	Picture
	Preview
)

func (s *Session) lanes() native.Lanes {
	l := native.Lanes{Control: s.stream}
	if s.picture != nil {
		l.Picture = s.picture
	}
	if s.preview != nil {
		l.Preview = s.preview
	}
	return l
}

// LaneState exposes host queue capacity without subscribing/blocking.
// Picture is reliable stream bytes; Preview.OutputReady is one datagram's
// size, not a stream byte count. False means the lane was not configured.
func (s *Session) LaneState(l Lane) (queue.State, bool) {
	switch l {
	case Control:
		return s.stream.StateSnapshot(), true
	case Picture:
		if s.picture != nil {
			return s.picture.StateSnapshot(), true
		}
	case Preview:
		if s.preview != nil {
			return s.preview.StateSnapshot(), true
		}
	}
	return queue.State{}, false
}

// FeedLane is partial for reliable streams, atomic for Preview. Never retry
// a declined Preview packet: discard it rather than queuing stale imagery.
func (s *Session) FeedLane(l Lane, b []byte) (int, error) {
	switch l {
	case Control:
		return s.stream.Feed(b)
	case Picture:
		if s.picture != nil {
			return s.picture.Feed(b)
		}
	case Preview:
		if s.preview != nil {
			return s.preview.Feed(b)
		}
	}
	return 0, ErrClosed
}

// DrainLane is partial for reliable streams, atomic for Preview (a short
// destination leaves the packet pending). Only drain optional datagrams when
// the transport has actual writing capacity; a drained packet may be dropped.
func (s *Session) DrainLane(l Lane, b []byte) (int, error) {
	switch l {
	case Control:
		return s.stream.Drain(b), nil
	case Picture:
		if s.picture != nil {
			return s.picture.Drain(b), nil
		}
	case Preview:
		if s.preview != nil {
			return s.preview.Drain(b)
		}
	}
	return 0, ErrClosed
}
func (s *Session) EndLane(l Lane) error {
	switch l {
	case Control:
		s.stream.EndInput()
		return nil
	case Picture:
		if s.picture != nil {
			s.picture.EndInput()
			return nil
		}
	case Preview:
		if s.preview != nil {
			return s.preview.Close()
		}
	}
	return ErrClosed
}
