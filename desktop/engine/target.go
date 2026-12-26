package engine

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

func (s *Session) ListTargets(ctx context.Context) ([]desktop.Target, error) {
	p, ok := s.provider.(desktop.TargetProvider)
	if !ok {
		return nil, desktop.ErrUnsupportedTarget
	}
	return p.ListTargets(ctx)
}

func (s *Session) CurrentTarget(ctx context.Context) (desktop.Target, error) {
	d, generation, err := s.awaitSource(ctx)
	if err != nil {
		return desktop.Target{}, err
	}
	p, ok := d.(desktop.TargetSource)
	if !ok {
		return desktop.Target{}, desktop.ErrUnsupportedTarget
	}
	t, err := p.CurrentTarget(ctx)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.generation != generation || s.spec.Target != t.Ref {
		return desktop.Target{}, desktop.ErrTargetUnavailable
	}
	return t, err
}
