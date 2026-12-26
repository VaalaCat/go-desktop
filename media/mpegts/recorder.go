// Package mpegts records encoded media samples independently of their origin.
package mpegts

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	tscodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	"io"
)

// Recorder muxes an H264 track directly into MPEG-TS; no video decode or
// re-encode. Caller owns file/writer and segmentation/retention. Start at a
// random access point; a discontinuity after writing begins requires a new
// segment rather than creating an undecodable continuous recording.
type Recorder struct {
	w           *mpegts.Writer
	track       *mpegts.Track
	buf         *bufio.Writer
	dts         *h264.DTSExtractor
	closed      bool
	started     bool
	trackID     uint32
	explicitDTS bool
	failure     error
}

func NewRecorder(out io.Writer) (*Recorder, error) {
	if out == nil {
		return nil, errors.New("mpegts: nil recorder writer")
	}
	b := bufio.NewWriter(out)
	track := &mpegts.Track{Codec: &tscodecs.H264{}}
	w := &mpegts.Writer{W: b, Tracks: []*mpegts.Track{track}}
	if e := w.Initialize(); e != nil {
		return nil, e
	}
	return &Recorder{w: w, track: track, buf: b}, nil
}
func (r *Recorder) WriteSample(ctx context.Context, s media.Sample) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if r.closed {
		return io.ErrClosedPipe
	}
	if r.failure != nil {
		return r.failure
	}
	if e := s.Validate(0); e != nil {
		return e
	}
	if s.Codec != media.H264 || s.TimeScale != 90000 || s.Configuration {
		return fmt.Errorf("mpegts: recorder requires H264 at 90kHz")
	}
	if r.started && (s.TrackID != r.trackID || s.HasDTS != r.explicitDTS) {
		return fmt.Errorf("mpegts: track or DTS mode changed; create a new segment")
	}
	if r.started && s.Discontinuity {
		return fmt.Errorf("mpegts: discontinuity requires segment rollover")
	}
	if !r.started && !s.Keyframe {
		return fmt.Errorf("mpegts: segment must begin at random access point")
	}
	var au h264.AnnexB
	if e := au.Unmarshal(s.Data); e != nil {
		return e
	}
	dts := s.DTS
	if !s.HasDTS {
		if r.dts == nil {
			r.dts = &h264.DTSExtractor{}
			r.dts.Initialize()
		}
		var e error
		dts, e = r.dts.Extract(au, s.PTS)
		if e != nil {
			r.failure = e
			return e
		}
	}
	if e := r.w.WriteH264(r.track, s.PTS, dts, au); e != nil {
		r.failure = e
		return e
	}
	r.trackID = s.TrackID
	r.explicitDTS = s.HasDTS
	r.started = true
	return nil
}
func (r *Recorder) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.buf.Flush()
}

var _ media.Writer = (*Recorder)(nil)
