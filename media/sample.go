// Package media supplies protocol-independent encoded access units for
// live camera ingest, recording and playback. It is deliberately distinct
// from desktop.Source (CPU framebuffer snapshots) and desktop.InputSink.
package media

import (
	"context"
	"fmt"
)

type Codec string

const (
	H264 Codec = "h264"
	H265 Codec = "h265"
	AV1  Codec = "av1"
	VP8  Codec = "vp8"
	VP9  Codec = "vp9"
)

// Sample is an owned compressed access unit. PTS is in TimeScale ticks and
// may differ from decode order for B frames. HasDTS distinguishes an explicit
// decode timestamp from unavailable DTS; consumers must not infer it from PTS. H264 and H265 Data use Annex-B; other codecs carry their native access-unit bytes. Configuration marks a codec setup packet (no displayable picture or meaningful PTS). Discontinuity requires resynchronization.
type Sample struct {
	// TrackID is stable within a source; zero means an unspecified single track.
	TrackID       uint32
	Codec         Codec
	Data          []byte
	PTS           int64
	DTS           int64
	HasDTS        bool
	TimeScale     uint32
	Keyframe      bool
	Configuration bool
	Discontinuity bool
}

func (s Sample) Validate(maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = 16 << 20
	}
	if s.Codec == "" || s.TimeScale == 0 || len(s.Data) == 0 || len(s.Data) > maxBytes || (s.Configuration && (s.Keyframe || s.HasDTS)) {
		return fmt.Errorf("media: invalid sample")
	}
	return nil
}

type Reader interface {
	Next(context.Context) (Sample, error)
	Close() error
}
type Writer interface {
	WriteSample(context.Context, Sample) error
	Close() error
}
