// Package accessibility exposes explicitly scoped, native UI inspection and
// semantic element actions. It is optional and does not depend on capture,
// transport, or any agent runtime.
package accessibility

import (
	"context"
	"errors"
	"time"
)

var (
	ErrPermission   = errors.New("accessibility: permission not enabled")
	ErrUnsupported  = errors.New("accessibility: unavailable or unsupported")
	ErrStaleElement = errors.New("accessibility: stale element reference")
	ErrLimit        = errors.New("accessibility: invalid or exceeded limit")
	ErrRejected     = errors.New("accessibility: native provider rejected action")
)

// ElementRef is an opaque, short-lived reference scoped to one session and
// one successful snapshot. Callers must not construct their own references.
type ElementRef string

type ActionKind string

const (
	Invoke  ActionKind = "invoke"
	Focus   ActionKind = "focus"
	SetText ActionKind = "set-text"
)

// ActionDescriptor describes a supported semantic action. Name is the
// backend action name for Invoke and is empty for Focus and SetText.
type ActionDescriptor struct {
	Kind ActionKind
	Name string
}

// Action requests an explicitly advertised action. Text is only used for
// SetText; it is never sent via a clipboard or synthetic keyboard fallback.
type Action struct {
	Kind ActionKind
	Name string
	Text string
}

// Bounds is screen-relative when the native API provides valid geometry.
// Position semantics depend on the compositor and toolkit.
type Bounds struct{ X, Y, Width, Height int32 }

type State struct {
	Visible, Showing, Enabled, Focusable, Focused, Editable, Protected bool
}

type Element struct {
	Ref        ElementRef
	Parent     ElementRef // empty for scoped root
	Role       string     // native machine-readable semantic role
	Name       string
	State      State
	Bounds     *Bounds
	Actions    []ActionDescriptor
	ChildCount int
}

// Tree is a bounded, breadth-first snapshot. It is not a transactional view
// of the application's dynamic accessibility objects.
type Tree struct {
	// Native accessibility traversal is non-atomic. Bounds were observed
	// within this time window and are expressed in the declared coordinate
	// space, never implicitly in a capture's native pixel coordinates.
	ObservedFrom, ObservedUntil time.Time
	Coordinates                 CoordinateSpace
	Root                        ElementRef
	Elements                    []Element
	Truncated                   bool
	ExpiresAt                   time.Time
}

type Capabilities struct {
	Inspect bool
	Actions bool // explicit write authorization; actual support is per element
}

type Session interface {
	Capabilities() Capabilities
	Snapshot(context.Context) (Tree, error)
	Perform(context.Context, ElementRef, Action) error
	Close() error
}

// Limits have conservative defaults and hard ceilings. Zero selects the default.
type Limits struct {
	MaxNodes     int
	MaxDepth     int
	Timeout      time.Duration
	ReferenceTTL time.Duration
}

func (l Limits) normalize() (Limits, error) {
	if l.MaxNodes == 0 {
		l.MaxNodes = 256
	}
	if l.MaxDepth == 0 {
		l.MaxDepth = 12
	}
	if l.Timeout == 0 {
		l.Timeout = 5 * time.Second
	}
	if l.ReferenceTTL == 0 {
		l.ReferenceTTL = 10 * time.Second
	}
	if l.MaxNodes < 1 || l.MaxNodes > 2048 || l.MaxDepth < 1 || l.MaxDepth > 64 || l.Timeout < time.Millisecond || l.Timeout > 30*time.Second || l.ReferenceTTL < time.Millisecond || l.ReferenceTTL > time.Minute {
		return Limits{}, ErrLimit
	}
	return l, nil
}
