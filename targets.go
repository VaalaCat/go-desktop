package godesktop

import (
	"context"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
)

// NativeProvider resolves the configured native backend once. Use the same
// provider for ListTargets and subsequent Open(...WithProvider(p)) calls.
// It creates no capture source or OS permissions automatically.
func NativeProvider(ctx context.Context, opts ...Option) (desktop.Provider, error) {
	_, p, e := resolve(ctx, opts)
	return p, e
}

// WithTarget selects a previously enumerated window incarnation, never a
// display crop. Use it with the same provider that enumerated the Ref.
func WithTarget(ref desktop.TargetRef) Option {
	return func(o *options) error {
		if !ref.Valid() || o.spec.DisplayID != "" || o.spec.Virtual {
			return desktop.ErrTargetUnavailable
		}
		o.spec.Target = ref
		return nil
	}
}

// Targets lists native window targets from the same provider instance.
func Targets(ctx context.Context, provider desktop.Provider) ([]desktop.Target, error) {
	p, ok := provider.(desktop.TargetProvider)
	if !ok {
		return nil, desktop.ErrUnsupportedTarget
	}
	return p.ListTargets(ctx)
}

func (s *Session) Targets(ctx context.Context) ([]desktop.Target, error) {
	return s.e.ListTargets(ctx)
}

func (s *Session) CurrentTarget(ctx context.Context) (desktop.Target, error) {
	return s.e.CurrentTarget(ctx)
}

// SwitchTarget is explicit local SDK-owner selection, never a peer's right.
// The new source must not inherit display-wide clipboard/resize permissions.
func (s *Session) SwitchTarget(ctx context.Context, ref desktop.TargetRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	if !ref.Valid() || s.opt.clipboard || s.opt.resize || s.opt.cursor || s.opt.manageVirtual || s.opt.x11TemporaryTextKeymap {
		return desktop.ErrTargetDenied
	}
	if err := s.releaseLocked(ctx); err != nil {
		return err
	}
	return s.switchLocked(ctx, desktop.Spec{Target: ref})
}
