//go:build linux && !android

package portal

import (
	"context"
	"errors"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

const portalMaxTouches = 10

// Portal D-Bus is an event API, not an atomic touch-frame API. Serialize each
// group while preserving real independent contacts. It has no pressure/pen
// fields and only TouchUp to end a contact (including cancellation).
func (d *controlled) PointerCapabilities() desktop.PointerCapabilities {
	if d.session != nil && d.session.touchGranted {
		return desktop.PointerCapabilities{MaxTouches: portalMaxTouches}
	}
	return desktop.PointerCapabilities{}
}
func (d *controlled) touchGeometryLocked(ctx context.Context) (desktop.InputGeometry, image.Point, error) {
	if e := ctx.Err(); e != nil {
		return desktop.InputGeometry{}, image.Point{}, e
	}
	if d.closed || d.PointerCapabilities().MaxTouches == 0 {
		return desktop.InputGeometry{}, image.Point{}, desktop.ErrUnsupportedInput
	}
	d.mu.Lock()
	size, logical, generation, failure := d.size, d.logical, d.geometryRevision, d.failure
	d.mu.Unlock()
	if failure != nil {
		return desktop.InputGeometry{}, image.Point{}, failure
	}
	g := desktop.InputGeometry{Generation: generation, Size: size}
	if e := g.Validate(); e != nil {
		return desktop.InputGeometry{}, image.Point{}, e
	}
	if logical.X <= 0 || logical.Y <= 0 {
		return desktop.InputGeometry{}, image.Point{}, desktop.ErrUnsupportedInput
	}
	if d.touchGeneration != generation {
		if e := d.resetTouchesLocked(ctx); e != nil {
			d.fail(e)
			return desktop.InputGeometry{}, image.Point{}, e
		}
		d.touchGeneration = generation
	}
	return g, logical, nil
}
func (d *controlled) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	d.inputMu.Lock()
	defer d.inputMu.Unlock()
	g, _, e := d.touchGeometryLocked(ctx)
	return g, e
}
func (d *controlled) Touch(ctx context.Context, f desktop.TouchFrame) error {
	if e := f.Validate(); e != nil {
		return e
	}
	d.inputMu.Lock()
	defer d.inputMu.Unlock()
	g, logical, e := d.touchGeometryLocked(ctx)
	if e != nil {
		return e
	}
	if g != f.Geometry {
		return desktop.ErrStaleInputGeometry
	}

	// Validate entire frame and assign stable D-Bus slots before issuing any
	// input. Never turn unsupported pressure into a promise of pressure.
	next := make(map[uint32]uint32, len(d.touches))
	var used [portalMaxTouches]bool
	for id, slot := range d.touches {
		next[id] = slot
		used[slot] = true
	}
	type planned struct {
		c    desktop.TouchContact
		slot uint32
	}
	plan := make([]planned, 0, len(f.Contacts))
	for _, c := range f.Contacts {
		if c.HasPressure {
			return desktop.ErrUnsupportedInput
		}
		slot, active := next[c.ID]
		switch c.Phase {
		case desktop.ContactDown:
			if active {
				return desktop.ErrInvalidContact
			}
			found := false
			for i, occupied := range used {
				if !occupied {
					slot = uint32(i)
					used[i], found = true, true
					break
				}
			}
			if !found {
				return desktop.ErrInvalidContact
			}
			next[c.ID] = slot
		case desktop.ContactMove:
			if !active {
				return desktop.ErrInvalidContact
			}
		case desktop.ContactUp, desktop.ContactCancel:
			if !active {
				return desktop.ErrInvalidContact
			}
			delete(next, c.ID)
		}
		plan = append(plan, planned{c, slot})
	}
	if d.touches == nil {
		d.touches = make(map[uint32]uint32)
	}
	for _, p := range plan {
		// Refuse updates to a resized stream. The D-Bus APIs are separate
		// calls, so recover any accepted earlier contacts on failure.
		d.mu.Lock()
		current := d.geometryRevision
		d.mu.Unlock()
		if current != g.Generation {
			e = desktop.ErrStaleInputGeometry
			break
		}
		c := p.c
		x := float64(c.Position.X) * float64(logical.X) / float64(g.Size.X)
		y := float64(c.Position.Y) * float64(logical.Y) / float64(g.Size.Y)
		switch c.Phase {
		case desktop.ContactDown:
			d.touches[c.ID] = p.slot // conservative: call may succeed before cancellation
			e = d.notify(ctx, "NotifyTouchDown", d.node, p.slot, x, y)
		case desktop.ContactMove:
			e = d.notify(ctx, "NotifyTouchMotion", d.node, p.slot, x, y)
		case desktop.ContactUp, desktop.ContactCancel:
			e = d.notify(ctx, "NotifyTouchUp", p.slot)
			if e == nil {
				delete(d.touches, c.ID)
			}
		}
		if e != nil {
			break
		}
	}
	if e != nil {
		reset, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		r := d.resetTouchesLocked(reset)
		if r != nil {
			d.fail(r)
		}
		return errors.Join(e, r)
	}
	return nil
}
func (d *controlled) resetTouchesLocked(ctx context.Context) error {
	var e error
	for id, slot := range d.touches {
		if er := d.notify(ctx, "NotifyTouchUp", slot); er != nil {
			e = errors.Join(e, er)
		} else {
			delete(d.touches, id)
		}
	}
	return e
}

var _ desktop.TouchSink = (*controlled)(nil)
