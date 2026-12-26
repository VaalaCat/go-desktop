package session

import (
	"context"
	"encoding/binary"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// DigitizerInfo is the capability and coordinate mapping for a picture the
// caller has already received and rendered. It is not a request to capture a
// newer screen. Request it again after a presentation reset or source change.
type DigitizerInfo struct {
	Geometry     desktop.InputGeometry
	Capabilities desktop.PointerCapabilities
}

// geometryLedger retains only the current contiguous geometry epoch. A frame
// encoded under a prior generation cannot be mapped onto a newer same-sized
// source. No additional frame bytes, pixel copies or per-frame OS calls.
type geometryLedger struct {
	mu                      sync.RWMutex
	generation, first, last uint64
	size                    image.Point
}

func (g *geometryLedger) record(seq uint64, f frame.PixelFrame) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if seq == 0 || f.Buffer == nil {
		g.first, g.last, g.size = 0, 0, image.Point{}
		return
	}
	generation, size := f.Generation, f.Buffer.Bounds().Size()
	if f.InputGeneration != 0 {
		// Scalable views report native coordinates. The ledger spans every
		// output size as long as the native source remains the same.
		generation, size = f.InputGeneration, image.Point{}
	}
	if g.first == 0 || g.generation != generation || g.size != size || seq < g.last {
		g.generation, g.first, g.size = generation, seq, size
	}
	g.last = seq
}
func (g *geometryLedger) matches(seq uint64, actual desktop.InputGeometry) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	// Generation zero denotes a fixed lifetime raw source. The supplied
	// geometry token is still checked by its injector; never guess a size.
	return g.first != 0 && seq >= g.first && seq <= g.last && (g.size == (image.Point{}) || actual.Size == g.size) &&
		(g.generation == 0 || actual.Generation == g.generation)
}
func (g *geometryLedger) current(actual desktop.InputGeometry) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.first != 0 && actual.Size == g.size && (g.generation == 0 || actual.Generation == g.generation)
}

func digitizerFeatures(source desktop.Source) Features {
	d, ok := source.(desktop.PointerDevice)
	if !ok {
		return 0
	}
	// Server disconnect must release its own injected contacts.
	if _, ok := source.(desktop.InputResetter); !ok {
		return 0
	}
	c := d.PointerCapabilities()
	var f Features
	if _, ok := source.(desktop.TouchSink); ok && c.MaxTouches > 0 {
		f |= FeatureTouch
	}
	if _, ok := source.(desktop.PenSink); ok && c.Pen {
		f |= FeaturePen
	}
	return f
}
func (s *Server) digitizerControl(ctx context.Context, n negotiation, m message, g *geometryLedger) ([]byte, error) {
	f := n.features
	if f&(FeatureTouch|FeaturePen) == 0 {
		return nil, ErrUnsupported
	}
	d, ok := s.Source.(desktop.PointerDevice)
	if !ok {
		return nil, ErrUnsupported
	}
	_, scalable := s.Source.(desktop.OutputSizer)
	switch m.k {
	case getDigitizer:
		if len(m.body) != 8 {
			return nil, ErrProtocol
		}
		seq := binary.BigEndian.Uint64(m.body)
		actual, e := d.InputGeometry(ctx)
		if e != nil {
			return nil, e
		}
		if e = actual.Validate(); e != nil {
			return nil, e
		}
		if !g.matches(seq, actual) {
			return nil, desktop.ErrStaleInputGeometry
		}
		c := d.PointerCapabilities()
		if !f.Has(FeatureTouch) {
			c.MaxTouches, c.TouchPressure = 0, false
		}
		if !f.Has(FeaturePen) {
			c.Pen, c.PenPressure, c.PenTilt, c.PenHover = false, false, false, false
		}
		return jsonBody(DigitizerInfo{actual, c})
	case touch:
		if !f.Has(FeatureTouch) {
			return nil, ErrUnsupported
		}
		var in desktop.TouchFrame
		if e := parseJSON(m.body, &in); e != nil {
			return nil, e
		}
		if e := in.Validate(); e != nil {
			return nil, e
		}
		if !scalable && !g.current(in.Geometry) {
			return nil, desktop.ErrStaleInputGeometry
		}
		return nil, s.Source.(desktop.TouchSink).Touch(ctx, in)
	case pen:
		if !f.Has(FeaturePen) {
			return nil, ErrUnsupported
		}
		var in desktop.PenEvent
		if e := parseJSON(m.body, &in); e != nil {
			return nil, e
		}
		if e := in.Validate(); e != nil {
			return nil, e
		}
		if !scalable && !g.current(in.Geometry) {
			return nil, desktop.ErrStaleInputGeometry
		}
		return nil, s.Source.(desktop.PenSink).Pen(ctx, in)
	}
	return nil, ErrProtocol
}

// Digitizer obtains a native touch/pen mapping for an actually rendered
// NextFrame/NextVisual sequence. A prior-geometry request fails explicitly.
func (c *Client) Digitizer(ctx context.Context, displayedSequence uint64) (DigitizerInfo, error) {
	var f Features
	if c.n.features.Has(FeatureTouch) {
		f = FeatureTouch
	} else if c.n.features.Has(FeaturePen) {
		f = FeaturePen
	} else {
		return DigitizerInfo{}, ErrUnsupported
	}
	if displayedSequence == 0 {
		return DigitizerInfo{}, desktop.ErrStaleInputGeometry
	}
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], displayedSequence)
	out, e := c.call(ctx, f, getDigitizer, b[:])
	if e != nil {
		return DigitizerInfo{}, e
	}
	var v DigitizerInfo
	if e = parseJSON(out, &v); e != nil {
		return DigitizerInfo{}, e
	}
	if e = v.Geometry.Validate(); e != nil {
		return DigitizerInfo{}, e
	}
	if v.Capabilities.MaxTouches > desktop.MaxTouchContacts {
		return DigitizerInfo{}, ErrProtocol
	}
	return v, nil
}

// Touch and Pen preserve ordering on the same control lane as mouse/key
// input. Like Input, returned nil only confirms sending; platform errors are
// delivered asynchronously by InputErrors.
func (c *Client) Touch(ctx context.Context, in desktop.TouchFrame) error {
	if e := in.Validate(); e != nil {
		return e
	}
	b, e := jsonBody(in)
	if e != nil {
		return e
	}
	return c.beginCall(ctx, FeatureTouch, touch, b, nil)
}
func (c *Client) Pen(ctx context.Context, in desktop.PenEvent) error {
	if e := in.Validate(); e != nil {
		return e
	}
	b, e := jsonBody(in)
	if e != nil {
		return e
	}
	return c.beginCall(ctx, FeaturePen, pen, b, nil)
}
