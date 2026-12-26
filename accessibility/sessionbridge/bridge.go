// Package sessionbridge adapts a caller-owned scoped native accessibility
// session to the optional go-desktop Session semantics endpoint. Core never
// imports this module, and standalone local accessibility never imports core.
package sessionbridge

import (
	"context"
	"errors"

	"github.com/VaalaCat/go-desktop/accessibility"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

// NewEndpoint does not open, discover or close an OS accessibility provider.
// The caller must supply an explicitly authorized, application-scoped
// accessibility.Session and owns its lifetime (close after peer termination).
// Native and transport permissions are cumulative, never silently upgraded.
func NewEndpoint(native accessibility.Session, options session.SemanticOptions) (*session.SemanticEndpoint, error) {
	if native == nil {
		return nil, session.ErrSemanticUnavailable
	}
	caps := native.Capabilities()
	if !caps.Inspect || (len(options.AllowActions) > 0 && !caps.Actions) {
		return nil, session.ErrSemanticDenied
	}
	return session.NewSemanticEndpoint(&source{native: native, names: options.AllowNames}, options)
}

type source struct {
	native accessibility.Session
	names  bool
}

func (s *source) Snapshot(ctx context.Context) (session.SemanticTree, error) {
	t, e := s.native.Snapshot(ctx)
	if e != nil {
		return session.SemanticTree{}, nativeError(e)
	}
	out := session.SemanticTree{ObservedFrom: t.ObservedFrom, ObservedUntil: t.ObservedUntil, ExpiresAt: t.ExpiresAt, Coordinates: session.SemanticCoordinates(t.Coordinates), Root: session.SemanticRef(t.Root), Truncated: t.Truncated, Nodes: make([]session.SemanticNode, 0, min(len(t.Elements), 2048))}
	for _, n := range t.Elements[:min(len(t.Elements), 2048)] {
		v := session.SemanticNode{Ref: session.SemanticRef(n.Ref), Parent: session.SemanticRef(n.Parent), Role: n.Role, State: session.SemanticState{Visible: n.State.Visible, Showing: n.State.Showing, Enabled: n.State.Enabled, Focusable: n.State.Focusable, Focused: n.State.Focused, Editable: n.State.Editable, Protected: n.State.Protected}, ChildCount: n.ChildCount}
		if s.names && !n.State.Protected {
			v.Name = n.Name
		}
		if n.Bounds != nil {
			v.Bounds = &session.SemanticBounds{X: n.Bounds.X, Y: n.Bounds.Y, Width: n.Bounds.Width, Height: n.Bounds.Height}
		}
		if !n.State.Protected {
			for _, a := range n.Actions[:min(len(n.Actions), 32)] {
				v.Actions = append(v.Actions, session.SemanticActionDescriptor{Kind: session.SemanticActionKind(a.Kind), Name: a.Name})
			}
		}
		out.Nodes = append(out.Nodes, v)
	}
	if len(t.Elements) > 2048 {
		out.Truncated = true
	}
	return out, nil
}
func (s *source) Perform(ctx context.Context, ref session.SemanticRef, a session.SemanticAction) error {
	return nativeError(s.native.Perform(ctx, accessibility.ElementRef(ref), accessibility.Action{Kind: accessibility.ActionKind(a.Kind), Name: a.Name, Text: a.Text}))
}
func nativeError(e error) error {
	switch {
	case e == nil:
		return nil
	case errors.Is(e, context.Canceled):
		return context.Canceled
	case errors.Is(e, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(e, accessibility.ErrStaleElement):
		return session.ErrSemanticStale
	case errors.Is(e, accessibility.ErrPermission), errors.Is(e, accessibility.ErrRejected), errors.Is(e, accessibility.ErrUnsupported):
		return session.ErrSemanticDenied
	default:
		return session.ErrSemanticUnavailable
	}
}
