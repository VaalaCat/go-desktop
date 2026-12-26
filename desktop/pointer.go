package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
)

// PointerCapabilities describe native digitizer injection, not mouse emulation.
// MaxTouches is zero when touch is unavailable. Pen is independent of touch.
type PointerCapabilities struct {
	MaxTouches                          uint16
	TouchPressure                       bool
	Pen, PenPressure, PenTilt, PenHover bool
}

// InputGeometry identifies one presentation geometry. Generation is nonzero,
// changes when a source or coordinate mapping is replaced, and is scoped to
// the source/view lifetime. Coordinates refer to the top-left of Size in
// capture pixels, never the local viewer's physical display.
type InputGeometry struct {
	Generation uint64 `json:",string"`
	Revision   uint64 `json:",string"` // nested backend generation; zero for a non-wrapped source
	Size       image.Point
}

var ErrStaleInputGeometry = errors.New("desktop: stale input geometry")
var ErrInvalidContact = errors.New("desktop: invalid digitizer contact")

func (g InputGeometry) Validate() error {
	if g.Generation == 0 || g.Size.X <= 0 || g.Size.Y <= 0 || g.Size.X > 65535 || g.Size.Y > 65535 {
		return ErrStaleInputGeometry
	}
	return nil
}

type PointerDevice interface {
	PointerCapabilities() PointerCapabilities
	InputGeometry(context.Context) (InputGeometry, error)
}

// ContactPhase transitions are ordered. Down creates a touch contact;
// Move updates one; Up and Cancel end it. Hover and Leave are pen-only.
type ContactPhase uint8

const (
	ContactDown ContactPhase = iota + 1
	ContactMove
	ContactUp
	ContactCancel
	ContactHover
	ContactLeave
)

type TouchContact struct {
	ID          uint32 // stable for the duration of one gesture
	Phase       ContactPhase
	Position    image.Point
	Pressure    uint16 // 0..65535, only meaningful when HasPressure
	HasPressure bool
}

// TouchFrame groups changes that occur together. Unmentioned live contacts
// remain active. Each ID can appear at most once in a frame. End events
// release a contact at its last injected position; move first if necessary.
type TouchFrame struct {
	Geometry InputGeometry
	Contacts []TouchContact
}

const MaxTouchContacts = 256

func (f TouchFrame) Validate() error {
	if err := f.Geometry.Validate(); err != nil {
		return err
	}
	if len(f.Contacts) == 0 || len(f.Contacts) > MaxTouchContacts {
		return ErrInvalidContact
	}
	var seen [MaxTouchContacts]uint32
	for i, c := range f.Contacts {
		if c.Phase < ContactDown || c.Phase > ContactCancel || !c.Position.In(image.Rectangle{Max: f.Geometry.Size}) {
			return ErrInvalidContact
		}
		for _, id := range seen[:i] {
			if id == c.ID {
				return fmt.Errorf("%w: duplicate contact ID", ErrInvalidContact)
			}
		}
		seen[i] = c.ID
	}
	return nil
}

// PenEvent represents one pen tool, including pressure, tilt and hover when
// independently advertised. Up returns to hovering when supported; Leave
// exits range. Cancel ends the gesture and exits range.
type PenEvent struct {
	Geometry       InputGeometry
	ID             uint32
	Phase          ContactPhase
	Position       image.Point
	Pressure       uint16
	HasPressure    bool
	TiltX, TiltY   int16 // degrees in [-90,90]
	HasTilt        bool
	Eraser, Barrel bool
}

func (p PenEvent) Validate() error {
	if err := p.Geometry.Validate(); err != nil {
		return err
	}
	if p.Phase < ContactDown || p.Phase > ContactLeave || !p.Position.In(image.Rectangle{Max: p.Geometry.Size}) ||
		p.HasTilt && (p.TiltX < -90 || p.TiltX > 90 || p.TiltY < -90 || p.TiltY > 90) {
		return ErrInvalidContact
	}
	return nil
}

type TouchSink interface {
	PointerDevice
	Touch(context.Context, TouchFrame) error
}
type PenSink interface {
	PointerDevice
	Pen(context.Context, PenEvent) error
}
