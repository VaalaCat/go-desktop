package engine

import (
	"context"

	"github.com/VaalaCat/go-desktop/desktop"
)

// PointerCapabilities is dynamic because Switch may replace the backend.
// The view's writable status is encoded by this method being absent on a
// read-only view.
func (v *controlledView) PointerCapabilities() desktop.PointerCapabilities {
	v.s.mu.RLock()
	defer v.s.mu.RUnlock()
	if d, ok := v.s.source.(desktop.PointerDevice); ok && !v.s.closed && v.s.transition == nil {
		return d.PointerCapabilities()
	}
	return desktop.PointerCapabilities{}
}
func (v *controlledView) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	v.s.mu.RLock()
	defer v.s.mu.RUnlock()
	d, ok := v.s.source.(desktop.PointerDevice)
	if !ok || v.s.closed || v.s.transition != nil {
		return desktop.InputGeometry{}, desktop.ErrUnsupportedInput
	}
	g, err := d.InputGeometry(ctx)
	if err != nil {
		return desktop.InputGeometry{}, err
	}
	g.Revision = g.Generation
	g.Generation = v.s.generation
	return g, g.Validate()
}

func (v *controlledView) nativeGeometry(ctx context.Context, d desktop.PointerDevice, g desktop.InputGeometry) (desktop.InputGeometry, error) {
	if !v.inputObserved() || g.Generation != v.s.generation {
		return desktop.InputGeometry{}, desktop.ErrStaleInputGeometry
	}
	actual, err := d.InputGeometry(ctx)
	if err != nil {
		return desktop.InputGeometry{}, err
	}
	if actual.Size != g.Size || actual.Generation != g.Revision {
		return desktop.InputGeometry{}, desktop.ErrStaleInputGeometry
	}
	return actual, nil
}
func (v *controlledView) Touch(ctx context.Context, f desktop.TouchFrame) error {
	if err := f.Validate(); err != nil {
		return err
	}
	return v.control(ctx, func(d desktop.Desktop) error {
		sink, ok := d.(desktop.TouchSink)
		if !ok || sink.PointerCapabilities().MaxTouches == 0 {
			return desktop.ErrUnsupportedInput
		}
		g, err := v.nativeGeometry(ctx, sink, f.Geometry)
		if err != nil {
			return err
		}
		f.Geometry = g
		return sink.Touch(ctx, f)
	})
}
func (v *controlledView) Pen(ctx context.Context, p desktop.PenEvent) error {
	if err := p.Validate(); err != nil {
		return err
	}
	return v.control(ctx, func(d desktop.Desktop) error {
		sink, ok := d.(desktop.PenSink)
		if !ok || !sink.PointerCapabilities().Pen {
			return desktop.ErrUnsupportedInput
		}
		g, err := v.nativeGeometry(ctx, sink, p.Geometry)
		if err != nil {
			return err
		}
		p.Geometry = g
		return sink.Pen(ctx, p)
	})
}
