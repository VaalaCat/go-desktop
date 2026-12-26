package engine

import (
	"context"
	"errors"
	"fmt"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// Resolve the actual source before opening, so a default-display selection
// cannot silently change to another screen after an OS mode change. Capture
// remains possible on a platform that cannot resolve a stable identity;
// reopening mode mutations then fail closed.
func resolveCaptureSpec(ctx context.Context, p desktop.Provider, spec desktop.Spec) (desktop.Spec, string) {
	r, ok := p.(desktop.DisplayModeReopener)
	if !ok || spec.Virtual || !spec.Target.Empty() {
		return spec, ""
	}
	id, key, e := r.ResolveDisplay(ctx, spec.DisplayID, "")
	if e != nil || id == "" || key == "" {
		return spec, ""
	}
	spec.DisplayID = id
	return spec, key
}
func (s *Session) awaitSource(ctx context.Context) (desktop.Desktop, uint64, error) {
	for {
		s.mu.RLock()
		d, g, closed, ch, err := s.source, s.generation, s.closed, s.transition, s.sourceErr
		s.mu.RUnlock()
		if closed {
			return nil, 0, ErrClosed
		}
		if ch != nil {
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case <-ch:
				continue
			}
		}
		if d == nil {
			if err == nil {
				err = ErrClosed
			}
			return nil, 0, err
		}
		return d, g, nil
	}
}
func activeMode(modes []desktop.DisplayMode) (desktop.DisplayMode, error) {
	var result desktop.DisplayMode
	for _, m := range modes {
		if m.Current {
			if result.ID != "" {
				return desktop.DisplayMode{}, desktop.ErrDisplayModeUnavailable
			}
			result = m
		}
	}
	if result.ID == "" {
		return result, desktop.ErrDisplayModeUnavailable
	}
	return result, nil
}
func findMode(modes []desktop.DisplayMode, id string) (desktop.DisplayMode, error) {
	for _, m := range modes {
		if id != "" && m.ID == id {
			return m, nil
		}
	}
	return desktop.DisplayMode{}, desktop.ErrDisplayModeUnavailable
}

// A size-only request may select the current mode, then exact size and
// refresh matching the current mode, or one unambiguous available/preferred
// mode. It never synthesizes a mode or arbitrarily chooses refresh.
func chooseSizeMode(modes []desktop.DisplayMode, size image.Point) (desktop.DisplayMode, error) {
	current, e := activeMode(modes)
	if e != nil {
		return desktop.DisplayMode{}, e
	}
	if current.PixelSize == size {
		return current, nil
	}
	var matches, sameRefresh, preferred []desktop.DisplayMode
	for _, m := range modes {
		if m.PixelSize == size && m.ID != "" {
			matches = append(matches, m)
			if m.RefreshMilliHz == current.RefreshMilliHz {
				sameRefresh = append(sameRefresh, m)
			}
			if m.Preferred {
				preferred = append(preferred, m)
			}
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(sameRefresh) == 1 {
		return sameRefresh[0], nil
	}
	if len(preferred) == 1 {
		return preferred[0], nil
	}
	return desktop.DisplayMode{}, desktop.ErrDisplayModeUnavailable
}
func resolveStable(ctx context.Context, p desktop.DisplayModeReopener, key string) (string, error) {
	// Windows may rebuild HMONITOR during a mode change. Retry bounded native
	// identity lookups only, never resolve current primary as a fallback.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		id, got, e := p.ResolveDisplay(ctx, "", key)
		if e == nil && id != "" && got == key {
			return id, nil
		}
		t := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", errors.Join(desktop.ErrDisplayModeUnavailable, ctx.Err())
		case <-t.C:
		}
	}
}
func openModeCapture(ctx context.Context, p desktop.Provider, spec desktop.Spec, want image.Point) (desktop.Desktop, error) {
	d, e := p.Open(ctx, spec)
	if e != nil {
		return nil, e
	}
	if d == nil {
		return nil, errors.New("desktop engine: nil replacement source")
	}
	// A GPU capture is validated without forcing CPU readback. CPU-only
	// backends may expose a stub SurfaceSource, so fall back only on explicit
	// surface-unavailable, not actual GPU errors.
	var got image.Point
	if src, ok := d.(frame.SurfaceSource); ok {
		f, _, e := src.SnapshotSurface(ctx)
		if e == nil {
			if f.Surface == nil {
				e = frame.ErrSurfaceUnavailable
			} else {
				desc, err := f.Surface.Desc()
				e = err
				got = desc.Size
			}
		}
		f.Close()
		if e != nil && !errors.Is(e, frame.ErrSurfaceUnavailable) {
			return nil, errors.Join(e, d.Close())
		}
	}
	if got == (image.Point{}) {
		f, _, e := desktop.ReadPixels(ctx, d)
		if e != nil {
			return nil, errors.Join(e, d.Close())
		}
		if f.Buffer == nil {
			return nil, errors.Join(errors.New("desktop engine: empty replacement pixels"), d.Close())
		}
		got = f.Buffer.Bounds().Size()
	}
	if got != want {
		return nil, errors.Join(fmt.Errorf("desktop engine: reopened display size %v, expected %v", got, want), d.Close())
	}
	return d, nil
}

// setModeLocked is called under switchMu. It pauses snapshot readers before
// touching the OS and publishes one new source generation on completion.
func (s *Session) setModeLocked(ctx context.Context, p desktop.DisplayModeReopener, id, key, modeID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !p.ModeChangesEnabled() {
		return desktop.ErrUnsupportedDisplayMode
	}
	modes, e := p.DisplayModes(ctx, id)
	if e != nil {
		return e
	}
	before, e := activeMode(modes)
	if e != nil {
		return e
	}
	want, e := findMode(modes, modeID)
	if e != nil {
		return e
	}
	if want.ID == before.ID {
		return p.SetDisplayMode(ctx, id, want.ID)
	}
	s.mu.Lock()
	old, spec := s.source, s.spec
	ch := make(chan struct{})
	s.transition = ch
	s.mu.Unlock()
	finish := func(next desktop.Desktop, nextSpec desktop.Spec, err error) {
		s.mu.Lock()
		s.source = next
		s.spec = nextSpec
		s.sourceErr = err
		s.generation++
		s.modeReopenGeneration = s.generation
		s.transition = nil
		close(ch)
		s.mu.Unlock()
	}
	abort := func() {
		s.mu.Lock()
		s.transition = nil
		close(ch)
		s.mu.Unlock()
	}
	// No input operation can start while transition is published. Release
	// only SDK-owned held state before a native display change.
	if reset, ok := old.(desktop.InputResetter); ok {
		rctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		e = reset.ResetInput(rctx)
		cancel()
		if e != nil {
			abort()
			return e
		}
	}
	e = p.SetDisplayMode(ctx, id, want.ID)
	if e == desktop.ErrUnsupportedDisplayMode || e == desktop.ErrDisplayModeUnavailable {
		abort()
		return e // explicit preflight rejection, no mutation
	}
	// DXGI/SCK may invalidate the prior stream after mode change even when a
	// platform rollback restored it. Release its native handle before reopen.
	closeErr := old.Close()
	if e == nil && closeErr == nil {
		newID, re := resolveStable(ctx, p, key)
		if re == nil {
			spec.DisplayID = newID
			next, oe := openModeCapture(ctx, s.provider, spec, want.PixelSize)
			if oe == nil {
				finish(next, spec, nil)
				return nil
			}
			re = oe
		}
		e = re
	}
	e = errors.Join(e, closeErr)
	// Rollback is independent of the caller's expired/canceled deadline.
	rollbackCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	oldID, re := resolveStable(rollbackCtx, p, key)
	if re == nil {
		re = p.SetDisplayMode(rollbackCtx, oldID, before.ID)
	}
	if re == nil {
		oldID, re = resolveStable(rollbackCtx, p, key)
	}
	if re == nil {
		spec.DisplayID = oldID
		next, oe := openModeCapture(rollbackCtx, s.provider, spec, before.PixelSize)
		if oe == nil {
			finish(next, spec, nil)
			return errors.Join(e, errors.New("desktop engine: mode change/reopen failed; prior mode and capture restored"))
		}
		re = oe
	}
	terminal := errors.Join(e, fmt.Errorf("desktop engine: mode change failed; rollback/reopen failed: %w", re))
	finish(nil, spec, terminal)
	return terminal
}
