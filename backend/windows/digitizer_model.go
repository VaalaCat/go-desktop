package windows

import (
	"image"
	"sort"

	"github.com/VaalaCat/go-desktop/desktop"
)

const (
	maxSyntheticTouches = 10
	pointerTouch        = 2
	pointerPen          = 3
	pointerRange        = 0x2
	pointerContact      = 0x4
	pointerCanceled     = 0x8000
	pointerDown         = 0x10000
	pointerUpdate       = 0x20000
	pointerUp           = 0x40000
)

// digitizerContact holds both the caller ID (map key) and a bounded native
// slot. Positions are native virtual-screen pixels and survive end events.
type digitizerContact struct {
	slot        uint32
	point       image.Point
	flags       uint32
	pressure    uint16
	hasPressure bool
}
type digitizerTouchState map[uint32]digitizerContact

// Plan complete native frame without mutating the prior active set. Windows
// consumes all contacts (including unchanged ones) in one injection call.
func (s digitizerTouchState) plan(changes []desktop.TouchContact, origin image.Point) (digitizerTouchState, []digitizerContact, error) {
	next := make(digitizerTouchState, len(s))
	used := [maxSyntheticTouches + 1]bool{}
	for id, c := range s {
		c.flags = pointerRange | pointerContact | pointerUpdate
		next[id] = c
		used[c.slot] = true
	}
	ended := make([]digitizerContact, 0, len(changes))
	for _, c := range changes {
		n, active := next[c.ID]
		switch c.Phase {
		case desktop.ContactDown:
			if active {
				return nil, nil, desktop.ErrInvalidContact
			}
			for i := 1; i < len(used); i++ {
				if !used[i] {
					n.slot = uint32(i)
					used[i] = true
					break
				}
			}
			if n.slot == 0 {
				return nil, nil, desktop.ErrInvalidContact
			}
			n.flags = pointerRange | pointerContact | pointerDown
		case desktop.ContactMove:
			if !active {
				return nil, nil, desktop.ErrInvalidContact
			}
			n.flags = pointerRange | pointerContact | pointerUpdate
		case desktop.ContactUp, desktop.ContactCancel:
			if !active {
				return nil, nil, desktop.ErrInvalidContact
			}
			n.flags = pointerUp
			if c.Phase == desktop.ContactCancel {
				n.flags |= pointerCanceled
			}
			ended = append(ended, n)
			delete(next, c.ID)
			continue
		default:
			return nil, nil, desktop.ErrInvalidContact
		}
		n.point = c.Position.Add(origin)
		n.pressure, n.hasPressure = c.Pressure, c.HasPressure
		next[c.ID] = n
	}
	out := append([]digitizerContact(nil), ended...)
	for _, c := range next {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].slot < out[j].slot })
	return next, out, nil
}

type digitizerPenState struct {
	id           uint32
	active, down bool
	event        desktop.PenEvent
	point        image.Point
}

func (s digitizerPenState) plan(p desktop.PenEvent, origin image.Point) (digitizerPenState, uint32, image.Point, error) {
	next := s
	if s.active && s.id != p.ID {
		return s, 0, image.Point{}, desktop.ErrInvalidContact
	}
	flags := uint32(0)
	point := p.Position.Add(origin)
	switch p.Phase {
	case desktop.ContactHover:
		if s.down {
			return s, 0, image.Point{}, desktop.ErrInvalidContact
		}
		flags = pointerRange | pointerUpdate
		next.active = true
	case desktop.ContactDown:
		if s.down {
			return s, 0, image.Point{}, desktop.ErrInvalidContact
		}
		flags = pointerRange | pointerContact | pointerDown
		next.active, next.down = true, true
	case desktop.ContactMove:
		if !s.down {
			return s, 0, image.Point{}, desktop.ErrInvalidContact
		}
		flags = pointerRange | pointerContact | pointerUpdate
	case desktop.ContactUp:
		if !s.down {
			return s, 0, image.Point{}, desktop.ErrInvalidContact
		}
		flags = pointerRange | pointerUp
		next.down = false
		point = s.point
	case desktop.ContactLeave:
		if !s.active || s.down {
			return s, 0, image.Point{}, desktop.ErrInvalidContact
		}
		flags = pointerUpdate
		next.active = false
		point = s.point
	case desktop.ContactCancel:
		if !s.active {
			return s, 0, image.Point{}, desktop.ErrInvalidContact
		}
		flags = pointerUpdate | pointerCanceled
		if s.down {
			flags = pointerUp | pointerCanceled
		}
		next.active, next.down = false, false
		point = s.point
	default:
		return s, 0, image.Point{}, desktop.ErrInvalidContact
	}
	next.id, next.event, next.point = p.ID, p, point
	return next, flags, point, nil
}
