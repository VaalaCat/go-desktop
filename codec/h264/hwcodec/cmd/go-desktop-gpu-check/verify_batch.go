package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// Diagnostic-only verification of a finite sequence. Some MFTs hold a picture
// until the next AU or end of stream. Feed complete AUs once, drain once, and
// validate exact PTS/geometry. A delayed picture is never a low-latency pass.
func verifyVideoBatch(ctx context.Context, dec video.Decoder, sz image.Point, packets [][]byte) ([]*frame.Buffer, bool, error) {
	if len(packets) == 0 || len(packets) > 8 {
		return nil, false, errors.New("invalid diagnostic batch size")
	}
	var out []*frame.Buffer
	buffered := false
	pull := func() (bool, error) {
		p, e := dec.Receive(ctx)
		if e != nil {
			return false, e
		}
		if p == nil {
			return false, errors.New("missing verification picture")
		}
		defer p.Close()
		if len(out) >= len(packets) {
			return false, errors.New("unexpected extra verification picture")
		}
		wantPTS := int64(len(out)+1) * 3000
		if p.PTS != wantPTS || p.TimeScale != video.DefaultTimeScale {
			return false, fmt.Errorf("verification picture timestamp: got %d/%d, wanted %d/%d", p.PTS, p.TimeScale, wantPTS, video.DefaultTimeScale)
		}
		if p.Buffer == nil || p.Surface != nil {
			return false, fmt.Errorf("unexpected verification output mode: buffer=%t surface=%t", p.Buffer != nil, p.Surface != nil)
		}
		if p.Buffer.Bounds().Size() != sz || p.Buffer.Validate(0) != nil {
			return false, fmt.Errorf("verification picture geometry: got %v wanted %v", p.Buffer.Bounds().Size(), sz)
		}
		// Diagnostic consumes a finite batch; copy the verified pixels before
		// releasing a potentially reusable decoder lease.
		b, e := frame.New(sz.X, sz.Y, 0)
		if e != nil {
			return false, e
		}
		for y := 0; y < sz.Y; y++ {
			copy(b.Row(y, 0, sz.X), p.Buffer.Row(y, 0, sz.X))
		}
		out = append(out, b)
		return true, nil
	}
	pause := func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
			return nil
		}
	}
	for i, data := range packets {
		s := media.Sample{Codec: media.H264, Data: data, PTS: int64(i+1) * 3000, TimeScale: video.DefaultTimeScale, Keyframe: i == 0}
		for {
			e := dec.Send(ctx, s)
			if e == nil {
				break
			}
			if !errors.Is(e, video.ErrAgain) {
				return nil, buffered, fmt.Errorf("verification input %d: %w", i, e)
			}
			if _, e = pull(); e != nil && !errors.Is(e, video.ErrAgain) {
				return nil, buffered, e
			}
			if e = pause(); e != nil {
				return nil, buffered, e
			}
		}
		for {
			_, e := pull()
			if errors.Is(e, video.ErrAgain) {
				break
			}
			if e != nil {
				return nil, buffered, e
			}
		}
		if len(out) < i+1 {
			buffered = true
		}
	}
	if e := dec.Flush(ctx); e != nil {
		return nil, buffered, fmt.Errorf("verification drain: %w", e)
	}
	for {
		_, e := pull()
		if errors.Is(e, io.EOF) {
			break
		}
		if errors.Is(e, video.ErrAgain) {
			if e = pause(); e != nil {
				return nil, buffered, e
			}
			continue
		}
		if e != nil {
			return nil, buffered, e
		}
	}
	if len(out) != len(packets) {
		return nil, buffered, fmt.Errorf("verification decoded %d of %d pictures", len(out), len(packets))
	}
	return out, buffered, nil
}
