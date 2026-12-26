package godesktop

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

// InputGeometry is the coordinate mapping for Touch and Pen. Fetch it anew
// after changing source. For snapshot-aware hosts, compare Generation and
// Size with the displayed Snapshot before starting a gesture.
func (s *Session) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.opt.input {
		return desktop.InputGeometry{}, ErrPermission
	}
	v, ok := s.view.(desktop.PointerDevice)
	if !ok {
		return desktop.InputGeometry{}, desktop.ErrUnsupportedInput
	}
	c := v.PointerCapabilities()
	if c.MaxTouches == 0 && !c.Pen {
		return desktop.InputGeometry{}, desktop.ErrUnsupportedInput
	}
	return v.InputGeometry(ctx)
}
func (s *Session) Touch(ctx context.Context, f desktop.TouchFrame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		v, ok := s.view.(desktop.TouchSink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		return v.Touch(ctx, f)
	})
}
func (s *Session) Pen(ctx context.Context, p desktop.PenEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputLocked(ctx, func() error {
		v, ok := s.view.(desktop.PenSink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		return v.Pen(ctx, p)
	})
}
