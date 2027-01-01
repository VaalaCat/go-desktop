package engine

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// AttachViewport creates a fixed-size presentation of the shared capture.
// A zero size keeps the original Attach path, including native surface leases.
// This changes only the attached output, never the platform display mode.
func (s *Session) AttachViewport(allowInput bool, size image.Point) (desktop.Desktop, error) {
	if size == (image.Point{}) {
		return s.Attach(allowInput), nil
	}
	if _, e := frame.NewViewport(size, size); e != nil {
		return nil, e
	}
	return s.attachViewport(allowInput, size, false), nil
}

// AttachScaledViewport starts at the original size and implements
// desktop.OutputSizer and desktop.ColorDepthSetter for live changes. A controlled view also accepts
// resize requests in real source pixels.
func (s *Session) AttachScaledViewport(allowInput bool) desktop.Desktop {
	return s.attachViewport(allowInput, image.Point{}, true)
}

func (s *Session) attachViewport(allowInput bool, size image.Point, scalable bool) desktop.Desktop {
	base := s.Attach(allowInput)
	v := &viewportView{size: size, scalable: scalable, percent: 100, adaptiveScale: 100, colorDepth: frame.ColorDepthOriginal}
	if c, ok := base.(*controlledView); ok {
		v.base = c.view
		control := &viewportController{viewportView: v, control: c}
		if scalable {
			return &scaledViewportController{control}
		}
		return control
	}
	v.base = base.(*view)
	if scalable {
		return &scaledViewportView{v}
	}
	return v
}

type scaledViewportView struct{ *viewportView }
type scaledViewportController struct{ *viewportController }

func (v *scaledViewportView) SetOutputSize(ctx context.Context, percent int, maxSize image.Point) error {
	return v.setOutputSize(ctx, percent, maxSize)
}
func (v *scaledViewportController) SetOutputSize(ctx context.Context, percent int, maxSize image.Point) error {
	return v.setOutputSize(ctx, percent, maxSize)
}
func (v *scaledViewportView) SetAdaptiveOutputScale(ctx context.Context, percent int) error {
	return v.setAdaptiveOutputScale(ctx, percent)
}

func (v *scaledViewportController) SetAdaptiveOutputScale(ctx context.Context, percent int) error {
	return v.setAdaptiveOutputScale(ctx, percent)
}

func (v *scaledViewportController) Resize(ctx context.Context, size image.Point) error {
	return v.control.Resize(ctx, size)
}

// viewportSignal combines a view change with a source's next update. It keeps
// at most one waiter, released by a newer source or by closing the view.
type viewportSignal struct {
	source  <-chan struct{}
	changed chan struct{}
}

func (s *viewportSignal) reset() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// join is called with the viewport mutex held.
func (s *viewportSignal) join(mu *sync.Mutex, source <-chan struct{}) <-chan struct{} {
	if s.changed != nil && source == s.source {
		return s.changed
	}
	s.reset()
	s.source, s.changed = source, make(chan struct{})
	ch := s.changed
	if source != nil {
		go func() {
			select {
			case <-ch:
			case <-source:
				mu.Lock()
				if s.changed == ch {
					s.reset()
				}
				mu.Unlock()
			}
		}()
	}
	return ch
}

type viewportView struct {
	base                                  *view
	size                                  image.Point
	scalable                              bool
	percent, adaptiveScale                int
	maxSize                               image.Point
	colorDepth                            frame.ColorDepth
	revision, renderedRevision            uint64
	inputGeneration                       uint64
	pixelsChanged, cursorChanged          viewportSignal
	mu                                    sync.Mutex
	snapshotMu                            sync.Mutex
	closed                                bool
	geometry                              *frame.Viewport
	rawSequence, rawGeneration            uint64
	last                                  frame.PixelFrame
	shapeID, shapeGeometry, shapeSequence uint64
	shape                                 *image.NRGBA
	hotspot                               image.Point
}

func (v *viewportView) setOutputSize(ctx context.Context, percent int, maxSize image.Point) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if percent < 1 || percent > 100 || maxSize.X < 0 || maxSize.Y < 0 || maxSize.X > 65535 || maxSize.Y > 65535 {
		return fmt.Errorf("engine: invalid output size %d%% within %v", percent, maxSize)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return ErrClosed
	}
	if v.percent != percent || v.maxSize != maxSize {
		v.percent, v.maxSize = percent, maxSize
		v.revision++
		v.pixelsChanged.reset()
	}
	return nil
}

func (v *viewportView) setAdaptiveOutputScale(ctx context.Context, percent int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if percent < 1 || percent > 100 {
		return fmt.Errorf("engine: invalid adaptive output scale %d%%", percent)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return ErrClosed
	}
	if v.adaptiveScale != percent {
		v.adaptiveScale = percent
		v.revision++
		v.pixelsChanged.reset()
	}
	return nil
}

// SetColorDepth changes the attached picture's colors without modifying the capture.
func (v *scaledViewportView) SetColorDepth(ctx context.Context, depth frame.ColorDepth) error {
	return v.setColorDepth(ctx, depth)
}

func (v *scaledViewportController) SetColorDepth(ctx context.Context, depth frame.ColorDepth) error {
	return v.setColorDepth(ctx, depth)
}

func (v *viewportView) setColorDepth(ctx context.Context, depth frame.ColorDepth) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !depth.Valid() {
		return fmt.Errorf("engine: invalid color depth %d", depth)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return ErrClosed
	}
	if v.colorDepth != depth {
		v.colorDepth = depth
		v.revision++
		v.pixelsChanged.reset()
	}
	return nil
}

func (v *viewportView) closeState() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
	v.pixelsChanged.reset()
	v.cursorChanged.reset()
	v.geometry = nil
	v.last = frame.PixelFrame{}
	v.shape = nil
}
func (v *viewportView) Close() error { v.closeState(); return v.base.Close() }
func (v *viewportView) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, e := v.PixelSnapshot(ctx)
	if e != nil {
		return frame.Frame{}, ch, e
	}
	return f.Materialize(), ch, nil
}
func (v *viewportView) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	// Only pixel snapshots serialize against one another. A slow conversion
	// never holds the coordinate/cursor mutex or the shared source lock.
	v.snapshotMu.Lock()
	defer v.snapshotMu.Unlock()
	f, ch, err := v.base.PixelSnapshot(ctx)
	if err != nil {
		return frame.PixelFrame{}, ch, err
	}
	p, ch, _, err := v.renderSnapshot(ctx, f, ch)
	return p, ch, err
}

// Scaled views can lend the source's paired native surface only if the
// actual presentation is identity (full size and original color). Scaling
// or reducing colors does not silently expose a mismatched GPU image.
func (v *scaledViewportView) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	return v.visualSnapshot(ctx)
}
func (v *scaledViewportController) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	return v.visualSnapshot(ctx)
}
func (v *viewportView) visualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	v.snapshotMu.Lock()
	defer v.snapshotMu.Unlock()
	v.mu.Lock()
	eligible := !v.closed && v.percent == 100 && v.adaptiveScale == 100 && v.colorDepth == frame.ColorDepthOriginal &&
		(v.maxSize == (image.Point{}) || v.geometry != nil && v.renderedRevision == v.revision && v.geometry.Output == v.geometry.Source)
	v.mu.Unlock()
	var f frame.PixelFrame
	var lease frame.SurfaceFrame
	var ch <-chan struct{}
	var err error
	if eligible {
		f, lease, ch, err = v.base.VisualSnapshot(ctx)
	} else {
		f, ch, err = v.base.PixelSnapshot(ctx)
	}
	if err != nil {
		lease.Close()
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, err
	}
	result, ch, identity, err := v.renderSnapshot(ctx, f, ch)
	if err != nil || !identity || lease.Surface == nil || result.Time.IsZero() || !result.Time.Equal(lease.Time) || f.Sequence != lease.Sequence {
		lease.Close()
		return result, frame.SurfaceFrame{}, ch, err
	}
	// Native pixels identify the same acquisition; remap to the view's
	// sequence and exact damage history, never the underlying host's IDs.
	lease.Sequence = result.Sequence
	lease.DamageBase, lease.Damage, lease.DamageTrail, lease.Motion = result.DamageBase, result.Damage, result.DamageTrail, result.Motion
	return result, lease, ch, nil
}

// renderSnapshot is called with snapshotMu held. The identity bit is taken
// at the same revision as the published output, not a later configuration.
func (v *viewportView) renderSnapshot(ctx context.Context, f frame.PixelFrame, ch <-chan struct{}) (frame.PixelFrame, <-chan struct{}, bool, error) {
	var e error
	for {
		v.mu.Lock()
		if v.closed {
			v.mu.Unlock()
			return frame.PixelFrame{}, ch, false, ErrClosed
		}
		previous, geometry, raw, gen := v.last, v.geometry, v.rawSequence, v.rawGeneration
		percent, scale, maxSize, revision, depth := v.percent, v.adaptiveScale, v.maxSize, v.revision, v.colorDepth
		reconfigured := revision != v.renderedRevision
		if !reconfigured && f.Sequence == raw && previous.Buffer != nil {
			if v.scalable {
				ch = v.pixelsChanged.join(&v.mu, ch)
			}
			v.mu.Unlock()
			return previous, ch, geometry != nil && geometry.Source == geometry.Output && depth == frame.ColorDepthOriginal, nil
		}
		v.mu.Unlock()
		changedSource := geometry == nil || f.Generation != gen || f.Buffer.Bounds().Size() != geometry.Source
		changedGeometry := reconfigured || changedSource
		if changedGeometry {
			if v.scalable {
				geometry, e = frame.NewScaledViewport(f.Buffer.Bounds().Size(), percent, maxSize)
				if e == nil && scale < 100 {
					// Apply the network factor to the result of the user's
					// explicit fit, rather than applying it before the max
					// dimensions (which would ignore tight manual ceilings).
					limit := image.Pt(max(2, geometry.Output.X*scale/100), max(2, geometry.Output.Y*scale/100))
					geometry, e = frame.NewScaledViewport(geometry.Source, 100, limit)
				}
			} else {
				geometry, e = frame.NewViewport(f.Buffer.Bounds().Size(), v.size)
			}
			if e != nil {
				return frame.PixelFrame{}, ch, false, e
			}
		}
		next := previous
		hints, known := f.DamageSince(raw)
		if changedGeometry || !known || len(hints) != 0 {
			b, e := v.base.s.viewportCache.render(ctx, geometry, f)
			if e != nil {
				return frame.PixelFrame{}, ch, false, e
			}
			if depth != frame.ColorDepthOriginal {
				b, e = depth.ReduceColors(b)
				if e != nil {
					return frame.PixelFrame{}, ch, false, e
				}
			}
			next = frame.PixelFrame{Buffer: b, Time: f.Time, Sequence: previous.Sequence + 1, Generation: previous.Generation}
			if changedGeometry {
				next.Generation++
			} else {
				if geometry.Source != geometry.Output {
					r, comparable := frame.ChangedBounds(previous.Buffer, b)
					known, hints = comparable, nil
					if !r.Empty() {
						hints = []image.Rectangle{r}
					}
				}
				if known && len(hints) == 0 {
					next = previous
				} else if known {
					next.DamageBase, next.Damage = previous.Sequence, hints
					next.DamageTrail = frame.ExtendDamageTrail(previous.DamageTrail, next.DamageBase, next.Sequence, next.Damage)
				}
			}
		}
		if !changedGeometry && next.Sequence > previous.Sequence {
			next.Motion = geometry.ProjectMotion(frame.NewMotionHints(raw, f.Motion.Since(raw)), previous.Sequence)
		}
		v.mu.Lock()
		if revision != v.revision {
			v.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return frame.PixelFrame{}, ch, false, err
			}
			continue
		}
		if v.closed {
			v.mu.Unlock()
			return frame.PixelFrame{}, ch, false, ErrClosed
		}
		v.geometry, v.rawSequence, v.rawGeneration, v.last = geometry, f.Sequence, f.Generation, next
		v.renderedRevision = revision
		if v.scalable {
			if changedSource {
				v.inputGeneration++
			}
			next.InputGeneration = v.inputGeneration
			v.last.InputGeneration = v.inputGeneration
			ch = v.pixelsChanged.join(&v.mu, ch)
		}
		if changedGeometry {
			v.cursorChanged.reset()
		}
		v.mu.Unlock()
		return next, ch, geometry.Source == geometry.Output && depth == frame.ColorDepthOriginal, nil
	}
}
func (v *viewportView) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return v.base.ClipboardSnapshot(ctx)
}

// Cursor positions and straight-alpha shapes are transformed independently.
func (v *viewportView) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	c, ch, e := v.base.CursorSnapshot(ctx)
	if e != nil {
		return c, ch, e
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return desktop.Cursor{}, nil, ErrClosed
	}
	g := v.geometry
	if v.scalable || g == nil {
		ch = v.cursorChanged.join(&v.mu, ch)
	}
	if g == nil {
		return desktop.Cursor{}, ch, desktop.ErrCursorUnavailable
	}
	pos, visible := g.ToOutput(c.Position)
	c.Position, c.Visible = pos, c.Visible && visible
	if c.Shape == nil {
		return c, ch, nil
	}
	if v.shape == nil || v.shapeID != c.ShapeID || v.shapeGeometry != v.last.Generation {
		b := c.Shape.Bounds()
		w := max(1, min(desktop.MaxCursorDimension, int(int64(b.Dx())*int64(g.Content.Dx())/int64(g.Source.X))))
		h := max(1, min(desktop.MaxCursorDimension, int(int64(b.Dy())*int64(g.Content.Dy())/int64(g.Source.Y))))
		out := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				out.SetNRGBA(x, y, c.Shape.NRGBAAt(x*b.Dx()/w, y*b.Dy()/h))
			}
		}
		v.shape = out
		v.hotspot = image.Pt(c.Hotspot.X*w/b.Dx(), c.Hotspot.Y*h/b.Dy())
		v.shapeID, v.shapeGeometry = c.ShapeID, v.last.Generation
		v.shapeSequence++
	}
	c.Shape, c.Hotspot, c.ShapeID = v.shape, v.hotspot, v.shapeSequence
	return c, ch, nil
}

type viewportController struct {
	*viewportView
	control *controlledView
	touches map[uint32]viewportContact // guarded by the control's input lock
	pen     viewportContact
}

type viewportContact struct {
	position                                    image.Point
	sourceGeneration, inputGeneration, revision uint64
	id                                          uint32
}

func (v *viewportController) recordedContact(id uint32, position image.Point, in desktop.InputGeometry) viewportContact {
	return viewportContact{position: position, sourceGeneration: v.control.s.generation, inputGeneration: in.Generation, revision: in.Revision, id: id}
}

func (c viewportContact) matches(sourceGeneration uint64, in desktop.InputGeometry) bool {
	return c.sourceGeneration == sourceGeneration && c.inputGeneration == in.Generation && c.revision == in.Revision
}

func (v *viewportController) Close() error                         { v.closeState(); return v.control.Close() }
func (v *viewportController) ResetInput(ctx context.Context) error { return v.control.ResetInput(ctx) }
func (v *viewportController) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	return v.control.KeyPhysical(ctx, u, down)
}
func (v *viewportController) TypeText(ctx context.Context, s string) error {
	return v.control.TypeText(ctx, s)
}
func (v *viewportController) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	return v.control.SetClipboard(ctx, c)
}

// Must be called under engine's read lock. A stale presentation is not
// permitted to inject against new source geometry.
func (v *viewportController) currentGeometry() (*frame.Viewport, desktop.InputGeometry, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	s := v.control.s
	if v.geometry == nil || v.rawGeneration != s.generation || s.lastGeneration != s.generation || s.last.Buffer == nil || v.geometry.Source != s.last.Buffer.Bounds().Size() {
		return nil, desktop.InputGeometry{}, desktop.ErrStaleInputGeometry
	}
	g := desktop.InputGeometry{Size: v.geometry.Output, Generation: v.last.Generation}
	if v.scalable {
		g.Generation, g.Size = v.inputGeneration, v.geometry.Source
	}
	return v.geometry, g, nil
}

func (v *scaledViewportController) Input(ctx context.Context, e desktop.Event) error {
	return v.control.inputMapped(ctx, e, func(e desktop.Event) (desktop.Event, error) {
		if e.Kind != desktop.Pointer && e.Kind != desktop.Scroll {
			return e, nil
		}
		s := v.control.s
		sourceSize := image.Point{}
		if s.lastGeneration == s.generation && s.last.Buffer != nil {
			sourceSize = s.last.Buffer.Bounds().Size()
		}
		output := e.FrameSize
		if output == (image.Point{}) {
			v.mu.Lock()
			if v.geometry != nil {
				output = v.geometry.Output
			}
			v.mu.Unlock()
		}
		content := image.Rectangle{Max: output}
		if sourceSize.X > 0 && sourceSize.Y > 0 && output.X > 0 && output.Y > 0 && output.X <= 65535 && output.Y <= 65535 && e.Position.In(content) {
			mapping := frame.Viewport{Source: sourceSize, Content: content}
			e.Position, _ = mapping.ToSource(e.Position)
			e.FrameSize = image.Point{}
			return e, nil
		}
		if held := v.control.buttons; e.Kind == desktop.Pointer && held&^e.Buttons != 0 {
			e.Buttons &= held // release only; invalid geometry may not press another button
			e.Position = v.control.pos
			if sourceSize != (image.Point{}) {
				e.Position = clampPoint(e.Position, image.Rectangle{Max: sourceSize})
			}
			e.FrameSize = image.Point{}
			return e, nil
		}
		return e, desktop.ErrUnsupportedInput
	})
}

func (v *viewportController) Input(ctx context.Context, e desktop.Event) error {
	return v.control.inputMapped(ctx, e, func(e desktop.Event) (desktop.Event, error) {
		if e.Kind != desktop.Pointer && e.Kind != desktop.Scroll {
			return e, nil
		}
		g, _, err := v.currentGeometry()
		if err != nil {
			return e, errors.Join(desktop.ErrUnsupportedInput, err)
		}
		p, ok := g.ToSource(e.Position)
		if !ok {
			// A drag can leave the content, but a new click in a letterbox
			// must never be mapped to an unrelated edge of the source.
			if e.Kind == desktop.Scroll || v.control.buttons == 0 {
				return e, desktop.ErrUnsupportedInput
			}
			p, _ = g.ToSource(clampPoint(e.Position, g.Content))
		}
		e.Position = p
		if e.Kind == desktop.Scroll {
			e.FrameSize = image.Point{}
		}
		return e, nil
	})
}
func clampPoint(p image.Point, r image.Rectangle) image.Point {
	return image.Pt(max(r.Min.X, min(r.Max.X-1, p.X)), max(r.Min.Y, min(r.Max.Y-1, p.Y)))
}
func (v *viewportController) PointerCapabilities() desktop.PointerCapabilities {
	return v.control.PointerCapabilities()
}
func (v *viewportController) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	s := v.control.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.source.(desktop.PointerDevice)
	if !ok || s.closed || s.transition != nil {
		return desktop.InputGeometry{}, desktop.ErrUnsupportedInput
	}
	g, token, e := v.currentGeometry()
	if e != nil {
		return desktop.InputGeometry{}, e
	}
	actual, e := d.InputGeometry(ctx)
	if e != nil || actual.Size != g.Source {
		return desktop.InputGeometry{}, desktop.ErrStaleInputGeometry
	}
	token.Revision = actual.Generation
	return token, nil
}
func (v *viewportController) digitizerGeometry(ctx context.Context, d desktop.PointerDevice, in desktop.InputGeometry) (*frame.Viewport, desktop.InputGeometry, error) {
	actual, e := d.InputGeometry(ctx)
	if e != nil {
		return nil, desktop.InputGeometry{}, desktop.ErrStaleInputGeometry
	}
	g, token, e := v.currentGeometry()
	if e != nil || actual.Size != g.Source || in.Generation != token.Generation || in.Revision != actual.Generation || in.Size != token.Size {
		return nil, actual, desktop.ErrStaleInputGeometry
	}
	if v.scalable {
		g = &frame.Viewport{Source: actual.Size, Content: image.Rectangle{Max: actual.Size}}
	}
	return g, actual, nil
}
func (v *viewportController) Touch(ctx context.Context, f desktop.TouchFrame) error {
	if err := f.Validate(); err != nil {
		return err
	}
	return v.control.control(ctx, func(d desktop.Desktop) error {
		sink, ok := d.(desktop.TouchSink)
		if !ok || sink.PointerCapabilities().MaxTouches == 0 {
			return desktop.ErrUnsupportedInput
		}
		g, actual, e := v.digitizerGeometry(ctx, sink, f.Geometry)
		if e != nil {
			if !v.scalable || actual.Size == (image.Point{}) {
				return e
			}
			// Retire contacts from their last injected positions, but never
			// move or start a contact with a stale native token.
			var ended []desktop.TouchContact
			var hasStaleMove bool
			for _, c := range f.Contacts {
				if c.Phase != desktop.ContactUp && c.Phase != desktop.ContactCancel {
					hasStaleMove = true
					continue
				}
				if prior := v.touches[c.ID]; prior.matches(v.control.s.generation, f.Geometry) {
					c.Position = clampPoint(prior.position, image.Rectangle{Max: actual.Size})
					ended = append(ended, c)
				}
			}
			if len(ended) > 0 {
				if err := sink.Touch(ctx, desktop.TouchFrame{Geometry: actual, Contacts: ended}); err != nil {
					return err
				}
				for _, c := range ended {
					delete(v.touches, c.ID)
				}
			}
			if hasStaleMove {
				return e
			}
			return nil
		}
		contacts := append([]desktop.TouchContact(nil), f.Contacts...)
		for i, c := range contacts {
			p, ok := g.ToSource(c.Position)
			if !ok {
				if c.Phase == desktop.ContactDown {
					return desktop.ErrUnsupportedInput
				}
				p, _ = g.ToSource(clampPoint(c.Position, g.Content))
			}
			contacts[i].Position = p
		}
		if err := sink.Touch(ctx, desktop.TouchFrame{Geometry: actual, Contacts: contacts}); err != nil {
			return err
		}
		if v.scalable {
			for _, c := range contacts {
				if c.Phase == desktop.ContactUp || c.Phase == desktop.ContactCancel {
					delete(v.touches, c.ID)
					continue
				}
				if v.touches == nil {
					v.touches = make(map[uint32]viewportContact)
				}
				v.touches[c.ID] = v.recordedContact(c.ID, c.Position, f.Geometry)
			}
		}
		return nil
	})
}
func (v *viewportController) Pen(ctx context.Context, p desktop.PenEvent) error {
	if e := p.Validate(); e != nil {
		return e
	}
	return v.control.control(ctx, func(d desktop.Desktop) error {
		sink, ok := d.(desktop.PenSink)
		if !ok || !sink.PointerCapabilities().Pen {
			return desktop.ErrUnsupportedInput
		}
		g, actual, e := v.digitizerGeometry(ctx, sink, p.Geometry)
		if e != nil {
			if !v.scalable || actual.Size == (image.Point{}) || p.Phase != desktop.ContactUp && p.Phase != desktop.ContactCancel && p.Phase != desktop.ContactLeave {
				return e
			}
			if v.pen.id != p.ID || !v.pen.matches(v.control.s.generation, p.Geometry) {
				return nil
			}
			p.Position, p.Geometry = clampPoint(v.pen.position, image.Rectangle{Max: actual.Size}), actual
			if err := sink.Pen(ctx, p); err != nil {
				return err
			}
			v.pen = viewportContact{}
			return nil
		}
		pos, ok := g.ToSource(p.Position)
		if !ok {
			if p.Phase == desktop.ContactDown {
				return desktop.ErrUnsupportedInput
			}
			pos, _ = g.ToSource(clampPoint(p.Position, g.Content))
		}
		in := p.Geometry
		p.Position, p.Geometry = pos, actual
		if err := sink.Pen(ctx, p); err != nil {
			return err
		}
		if v.scalable {
			if p.Phase == desktop.ContactCancel || p.Phase == desktop.ContactLeave {
				v.pen = viewportContact{}
			} else {
				v.pen = v.recordedContact(p.ID, pos, in)
			}
		}
		return nil
	})
}

func (v *viewportController) ScrollCapabilities() desktop.ScrollUnit {
	return v.control.ScrollCapabilities()
}
