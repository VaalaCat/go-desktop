package godesktop

import (
	"context"
	"fmt"
	"image"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
)

type Button uint8

const (
	Left   Button = 1
	Middle Button = 2
	Right  Button = 4
)

// Key represents a physical USB HID keyboard usage, not a character.
// Use TypeText for text in the active app rather than guessing a layout.
type Key = desktop.KeyUsage

const (
	Ctrl      Key = desktop.KeyUsageLeftControl
	Shift     Key = desktop.KeyUsageLeftShift
	Alt       Key = desktop.KeyUsageLeftAlt
	Meta      Key = desktop.KeyUsageLeftGUI
	Enter     Key = desktop.KeyUsageEnter
	Escape    Key = desktop.KeyUsageEscape
	Space     Key = desktop.KeyUsageSpace
	Tab       Key = desktop.KeyUsageTab
	Backspace Key = desktop.KeyUsageBackspace
)

func ParseKey(name string) (Key, error) {
	k := strings.ToLower(strings.TrimSpace(name))
	if len(k) == 1 {
		v := k[0]
		if v >= 'a' && v <= 'z' {
			return Key(4 + v - 'a'), nil
		}
		if v >= '1' && v <= '9' {
			return Key(0x1e + v - '1'), nil
		}
		if v == '0' {
			return 0x27, nil
		}
	}
	if strings.HasPrefix(k, "f") {
		if n, e := strconv.Atoi(k[1:]); e == nil && n >= 1 && n <= 12 {
			return Key(0x39 + n), nil
		}
	}
	switch k {
	case "control", "ctrl":
		return Ctrl, nil
	case "shift":
		return Shift, nil
	case "alt", "option":
		return Alt, nil
	case "meta", "super", "cmd", "win", "command":
		return Meta, nil
	case "return", "enter":
		return Enter, nil
	case "esc", "escape":
		return Escape, nil
	case "space":
		return Space, nil
	case "tab":
		return Tab, nil
	case "backspace":
		return Backspace, nil
	case "right":
		return 0x4f, nil
	case "left":
		return 0x50, nil
	case "down":
		return 0x51, nil
	case "up":
		return 0x52, nil
	case "delete":
		return 0x4c, nil
	case "home":
		return 0x4a, nil
	case "end":
		return 0x4d, nil
	case "pageup":
		return 0x4b, nil
	case "pagedown":
		return 0x4e, nil
	}
	return 0, fmt.Errorf("%w: unknown physical key %q", ErrInvalidInput, name)
}

// Validate geometry without allocating a screenshot or mapping the GPU.
func (s *Session) validatePoints(ctx context.Context, points ...image.Point) error {
	size, err := s.Size(ctx)
	if err != nil {
		return err
	}
	bounds := image.Rectangle{Max: size}
	for _, p := range points {
		if !p.In(bounds) {
			return fmt.Errorf("%w: coordinate outside selected screen", ErrInvalidInput)
		}
	}
	return nil
}
func (s *Session) pointer(ctx context.Context, x, y int, b Button) error {
	v, ok := s.view.(desktop.InputSink)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return v.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(x, y), Buttons: uint8(b)})
}
func (s *Session) Move(ctx context.Context, x, y int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		if e := s.validatePoints(ctx, image.Pt(x, y)); e != nil {
			return e
		}
		return s.pointer(ctx, x, y, 0)
	})
}
func validButton(b Button) bool { return b == Left || b == Middle || b == Right }
func (s *Session) Click(ctx context.Context, x, y int, buttons ...Button) error {
	b := Left
	if len(buttons) > 1 {
		return ErrInvalidInput
	}
	if len(buttons) == 1 {
		b = buttons[0]
	}
	if !validButton(b) {
		return ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		if e := s.validatePoints(ctx, image.Pt(x, y)); e != nil {
			return e
		}
		if e := s.pointer(ctx, x, y, b); e != nil {
			return e
		}
		return s.pointer(ctx, x, y, 0)
	})
}

// Drag moves from one pixel coordinate to another with the chosen button
// held, then releases it. A failed/cancelled drag resets synthesized input.
func (s *Session) Drag(ctx context.Context, from, to image.Point, button Button) error {
	if !validButton(button) {
		return ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		// Validate both endpoints before pressing.
		if err := s.validatePoints(ctx, from, to); err != nil {
			return err
		}
		var err error
		if err = s.pointer(ctx, from.X, from.Y, button); err != nil {
			return err
		}
		if err = s.pointer(ctx, to.X, to.Y, button); err != nil {
			return err
		}
		return s.pointer(ctx, to.X, to.Y, 0)
	})
}

// ScrollCapabilities reports the target's native precision units.
func (s *Session) ScrollCapabilities() desktop.ScrollUnit {
	return desktop.ScrollCapabilities(s.view)
}

// ScrollPrecise sends explicit signed native scroll deltas (right/down).
// Unsupported units are rejected instead of approximating them as wheel steps.
func (s *Session) ScrollPrecise(ctx context.Context, x, y int, unit desktop.ScrollUnit, dx, dy int32, end bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		e := desktop.ScrollEvent(image.Pt(x, y), unit, dx, dy)
		e.ScrollEnd = end
		if err := e.ValidateScroll(); err != nil {
			return err
		}
		if !desktop.ScrollCapabilities(s.view).Has(unit) {
			return desktop.ErrUnsupportedInput
		}
		if err := s.validatePoints(ctx, e.Position); err != nil {
			return err
		}
		sink, ok := s.view.(desktop.InputSink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		return sink.Input(ctx, e)
	})
}

// Scroll uses bounded signed step counts: positive vertical is up, positive
// horizontal right. Each pulse is followed by release (no hidden repeat).
func (s *Session) Scroll(ctx context.Context, x, y, vertical, horizontal int) error {
	if vertical < -1000 || vertical > 1000 || horizontal < -1000 || horizontal > 1000 {
		return ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		if e := s.validatePoints(ctx, image.Pt(x, y)); e != nil {
			return e
		}
		if (vertical != 0 || horizontal != 0) && vertical >= -273 && vertical <= 273 && horizontal >= -273 && horizontal <= 273 && desktop.ScrollCapabilities(s.view).Has(desktop.ScrollWheel120) {
			if sink, ok := s.view.(desktop.InputSink); ok {
				return sink.Input(ctx, desktop.ScrollEvent(image.Pt(x, y), desktop.ScrollWheel120, int32(horizontal*120), int32(-vertical*120)))
			}
		}
		for _, axis := range []struct {
			n        int
			pos, neg Button
		}{{vertical, 8, 16}, {horizontal, 64, 32}} {
			n, b := axis.n, axis.pos
			if n < 0 {
				n, b = -n, axis.neg
			}
			for i := 0; i < n; i++ {
				if e := s.pointer(ctx, x, y, b); e != nil {
					return e
				}
				if e := s.pointer(ctx, x, y, 0); e != nil {
					return e
				}
			}
		}
		return nil
	})
}

// Chord presses physical keys in order then releases them in reverse.
// Use Tap for human-readable physical key names.
func (s *Session) Chord(ctx context.Context, keys ...Key) error {
	if len(keys) == 0 || len(keys) > 16 {
		return ErrInvalidInput
	}
	seen := map[Key]bool{}
	for _, k := range keys {
		if k == 0 || seen[k] {
			return ErrInvalidInput
		}
		seen[k] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		v, ok := s.view.(desktop.PhysicalKeySink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		for _, k := range keys {
			if err := v.KeyPhysical(ctx, k, true); err != nil {
				return err
			}
		}
		for i := len(keys) - 1; i >= 0; i-- {
			if err := v.KeyPhysical(ctx, keys[i], false); err != nil {
				return err
			}
		}
		return nil
	})
}
func (s *Session) Tap(ctx context.Context, names ...string) error {
	keys := make([]Key, len(names))
	for i, n := range names {
		k, e := ParseKey(n)
		if e != nil {
			return e
		}
		keys[i] = k
	}
	return s.Chord(ctx, keys...)
}
func (s *Session) TypeText(ctx context.Context, text string) error {
	if !utf8.ValidString(text) || len(text) > 64<<10 {
		return ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		v, ok := s.view.(desktop.TextSink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		return v.TypeText(ctx, text)
	})
}
