package engine

import (
	"context"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

// Resize forwards a live Resizer or an explicitly supported exact native
// mode/reopen transaction. Only the controlled view may request it.
func (v *controlledView) Resize(ctx context.Context, size image.Point) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	v.inputMu.Lock()
	defer v.inputMu.Unlock()
	v.view.mu.Lock()
	closed := v.view.closed
	v.view.mu.Unlock()
	if closed {
		return ErrClosed
	}
	v.s.switchMu.Lock()
	defer v.s.switchMu.Unlock()
	v.s.mu.RLock()
	closed = v.s.closed
	v.s.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	acquired := false
	if !v.owner {
		if !v.s.control.TryLock() {
			return ErrControlBusy
		}
		acquired = true
		v.owner = true
	}
	e := v.s.resizeLocked(ctx, size)
	if e != nil && acquired {
		v.owner = false
		v.s.control.Unlock()
	}
	return e
}

// Resize changes the current source as a local SDK owner. Providers without
// a live Resizer may explicitly opt into exact-mode reopening.
func (s *Session) Resize(ctx context.Context, size image.Point) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	if !s.control.TryLock() {
		return ErrControlBusy
	}
	defer s.control.Unlock()
	return s.resizeLocked(ctx, size)
}
func (s *Session) resizeLocked(ctx context.Context, size image.Point) error {
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 {
		return desktop.ErrDisplayModeUnavailable
	}
	s.mu.RLock()
	d, closed, key, selected := s.source, s.closed, s.displayIdentity, s.spec.Target
	s.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	if selected.Valid() {
		return desktop.ErrUnsupportedDisplayMode
	}
	if r, ok := d.(desktop.Resizer); ok {
		return r.Resize(ctx, size)
	}
	p, ok := s.provider.(desktop.DisplayModeReopener)
	if !ok || !p.ModeChangesEnabled() || key == "" || d == nil {
		return desktop.ErrUnsupportedDisplayMode
	}
	id, e := resolveStable(ctx, p, key)
	if e != nil {
		return e
	}
	modes, e := p.DisplayModes(ctx, id)
	if e != nil {
		return e
	}
	mode, e := chooseSizeMode(modes, size)
	if e != nil {
		return e
	}
	return s.setModeLocked(ctx, p, id, key, mode.ID)
}

// DisplayModes forwards native mode enumeration without exposing backend types.
// It never modifies the display or interrupts a viewer.
func (s *Session) DisplayModes(ctx context.Context, displayID string) ([]desktop.DisplayMode, error) {
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return nil, ErrClosed
	}
	if s.CurrentSpec().Target.Valid() {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	p, ok := s.provider.(desktop.DisplayModeManager)
	if !ok {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	return p.DisplayModes(ctx, displayID)
}

// SetDisplayMode applies a provider-enumerated mode. For a backend
// invalidated by mode changes, the selected capture is automatically reopened
// under a new generation, preserving attached views and outstanding leases.
func (s *Session) SetDisplayMode(ctx context.Context, displayID, modeID string) error {
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	s.mu.RLock()
	closed, key, spec, source := s.closed, s.displayIdentity, s.spec, s.source
	s.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	if spec.Target.Valid() {
		return desktop.ErrUnsupportedDisplayMode
	}
	p, ok := s.provider.(desktop.DisplayModeManager)
	if !ok {
		return desktop.ErrUnsupportedDisplayMode
	}
	r, reopen := p.(desktop.DisplayModeReopener)
	if !reopen {
		return p.SetDisplayMode(ctx, displayID, modeID)
	}
	if !r.ModeChangesEnabled() {
		return desktop.ErrUnsupportedDisplayMode
	}
	id, target, e := r.ResolveDisplay(ctx, displayID, "")
	if e != nil {
		return e
	}
	if target == "" || id == "" {
		return desktop.ErrDisplayModeUnavailable
	}
	if spec.Virtual {
		return p.SetDisplayMode(ctx, id, modeID)
	}
	if key == "" || source == nil {
		return desktop.ErrUnsupportedDisplayMode
	}
	if key != target {
		return p.SetDisplayMode(ctx, id, modeID)
	}
	return s.setModeLocked(ctx, r, id, key, modeID)
}

// WatchDisplays observes current provider inventory. The caller owns the
// watch's context and should cancel it when closing the session.
func (s *Session) WatchDisplays(ctx context.Context, interval time.Duration) <-chan desktop.DisplayUpdate {
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		ch := make(chan desktop.DisplayUpdate, 1)
		ch <- desktop.DisplayUpdate{Err: ErrClosed}
		close(ch)
		return ch
	}
	return desktop.WatchDisplays(ctx, s.provider, interval)
}

// CurrentSpec returns the current source's resolved capture selection. For
// native mode-reopening providers, DisplayID is refreshed after an OS mode
// change. An empty ID means the provider could not resolve its implicit
// selection; callers must not treat that as an unrelated display.
func (s *Session) CurrentSpec() desktop.Spec {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.spec
}
