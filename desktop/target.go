package desktop

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"sort"
)

var (
	ErrUnsupportedTarget       = errors.New("desktop: window target unsupported")
	ErrTargetUnavailable       = errors.New("desktop: target unavailable or stale")
	ErrTargetDenied            = errors.New("desktop: target access denied")
	ErrTargetSelectionRequired = errors.New("desktop: select an authorized child target")
)

// TargetKind identifies the capture/authorization domain.
type TargetKind uint8

const (
	TargetDisplay TargetKind = iota + 1
	TargetWindow
	TargetApp // logical group of exact child windows, not a pixel source
)

// TargetRef identifies one native target incarnation. It is opaque and
// provider-scoped, not an OS handle or authorization token. Generation must
// be nonzero; never substitute a different window for an expired reference.
type TargetRef struct {
	Kind       TargetKind
	ID         string
	Generation uint64 `json:",string"`
}

func (r TargetRef) Valid() bool {
	return r.Kind >= TargetDisplay && r.Kind <= TargetApp && r.ID != "" && r.Generation != 0
}
func (r TargetRef) Empty() bool { return r == (TargetRef{}) }

// TargetInputScope declares where actual input may be delivered. Window
// means exact window-directed input, Application means process/application
// routing that may interact with another granted sibling, and Desktop means
// the host's global keyboard/pointer. None is capture-only.
type TargetInputScope uint8

const (
	InputScopeNone TargetInputScope = iota
	InputScopeWindow
	InputScopeApplication
	InputScopeDesktop
)

// TargetInputCapabilities advertises available window-directed routes, not
// proof that an arbitrary toolkit accepts every event. A targeted route may
// return ErrUnsupportedInput rather than move the system cursor or focus.
type TargetInputCapabilities struct {
	Pointer, Keys, PhysicalKeys, Text bool
}

// Target is one native window, with presentation coordinates relative to its
// local image. Bounds describes global platform coordinates; PixelSize
// describes the actual capture resolution. Parent is nonzero only when the
// backend has a native ownership relationship (sheet, dialog, child window).
// AppID groups windows of the same running app instance (not a bundle ID).
// Grouping is metadata, not a promise of independent OS user sessions.
type Target struct {
	Ref                   TargetRef
	AppID, AppName, Title string
	Parent                TargetRef
	Bounds                image.Rectangle
	PixelSize             image.Point
	GeometryRevision      uint64 `json:",string"` // zero when backend cannot version geometry; increment on published change
	Input                 TargetInputCapabilities
	InputScope            TargetInputScope
}

// Application is an inventory grouping, not a composited source. Each member
// window can open an independent source. The caller chooses which members to
// expose; an empty group must never fall back to a desktop.
type Application struct {
	Ref      TargetRef
	ID, Name string
	Windows  []Target
}

func GroupApplications(targets []Target) []Application {
	index := make(map[string]int)
	var apps []Application
	for _, t := range targets {
		if t.AppID == "" || !t.Ref.Valid() || t.Ref.Kind != TargetWindow {
			continue
		}
		i, ok := index[t.AppID]
		if !ok {
			i = len(apps)
			index[t.AppID] = i
			apps = append(apps, Application{ID: t.AppID, Name: t.AppName})
		}
		apps[i].Windows = append(apps[i].Windows, t)
	}
	for i := range apps {
		a := &apps[i]
		sort.Slice(a.Windows, func(i, j int) bool {
			if a.Windows[i].Ref.ID != a.Windows[j].Ref.ID {
				return a.Windows[i].Ref.ID < a.Windows[j].Ref.ID
			}
			return a.Windows[i].Ref.Generation < a.Windows[j].Ref.Generation
		})
		h := sha256.New()
		for _, w := range a.Windows {
			var b [16]byte
			binary.BigEndian.PutUint64(b[:8], uint64(len(w.Ref.ID)))
			binary.BigEndian.PutUint64(b[8:], w.Ref.Generation)
			h.Write(b[:])
			h.Write([]byte(w.Ref.ID))
		}
		sum := h.Sum(nil)
		gen := binary.BigEndian.Uint64(sum[:8])
		if gen == 0 {
			gen = 1
		}
		a.Ref = TargetRef{Kind: TargetApp, ID: "app:" + hex.EncodeToString(sum[8:]), Generation: gen}
	}
	sort.Slice(apps, func(i, j int) bool { return apps[i].ID < apps[j].ID })
	return apps
}

// TargetProvider is optional. A Window target returns real native window
// content, not a crop of a display. Display targets select an existing display. Opening a reference from another provider, a closed
// window or a bad incarnation must fail without capturing another surface.
type TargetProvider interface {
	ListTargets(context.Context) ([]Target, error)
	OpenTarget(context.Context, TargetRef) (Desktop, error)
}

// ApplicationTargetProvider is optional. A host may explicitly grant the
// whole application (exact current group Ref) and select a member window for
// capture, using the application's native input route. This is not independent
// input between the same process's windows. A single-window grant must never
// call this method. Implementations must revalidate group and child lifetime
// before opening and before dispatching any application-directed event.
type ApplicationTargetProvider interface {
	OpenApplicationTarget(context.Context, TargetRef, TargetRef) (Desktop, error)
}

// TargetSource reports the metadata of the actual selected source, including
// the latest published geometry. A source must preserve its Ref for its
// lifetime; target loss is terminal and not an implicit display switch.
type TargetSource interface {
	CurrentTarget(context.Context) (Target, error)
}

// OpenSelection is the only dispatch for a possibly target-bound Spec. By
// branching before Provider.Open, a display-only backend cannot accidentally
// open the real desktop in response to a window request.
func OpenSelection(ctx context.Context, p Provider, spec Spec) (Desktop, error) {
	if p == nil {
		return nil, ErrUnsupportedTarget
	}
	if spec.Target.Empty() {
		return p.Open(ctx, spec)
	}
	if !spec.Target.Valid() || spec.Target.Kind == TargetApp || spec.DisplayID != "" || spec.Virtual || spec.Size != (image.Point{}) {
		return nil, ErrTargetUnavailable
	}
	t, ok := p.(TargetProvider)
	if !ok {
		return nil, ErrUnsupportedTarget
	}
	d, e := t.OpenTarget(ctx, spec.Target)
	if e != nil {
		return nil, e
	}
	if d == nil {
		return nil, ErrTargetUnavailable
	}
	source, ok := d.(TargetSource)
	if !ok {
		_ = d.Close()
		return nil, ErrTargetUnavailable
	}
	got, e := source.CurrentTarget(ctx)
	if e != nil || got.Ref != spec.Target ||
		(spec.Target.Kind == TargetWindow && (got.InputScope == InputScopeApplication || got.InputScope == InputScopeDesktop)) {
		_ = d.Close()
		return nil, errors.Join(ErrTargetUnavailable, e)
	}
	return d, nil
}

// TargetInventoryCloser releases any opt-in target lifetime watchers and
// invalidates outstanding discovery references. Open sources own their own
// lifetime. Providers that allocate no resources may omit this interface.
type TargetInventoryCloser interface{ CloseTargets() error }

// AuthenticatedTarget is a restricted, caller-owned connection binding.
// A connector must validate the identity via its host policy, not accept an
// unverified network claim. It has no authority to pick unrelated sources.
type AuthenticatedTarget interface {
	Desktop
	TargetSource
	AllowInput() bool
}

// TargetConnector decouples transport adapters from engine/session ownership.
// The transport invokes BindAuthenticated only after genuine authentication.
type TargetConnector interface {
	BindAuthenticated(context.Context, string, TargetRef) (AuthenticatedTarget, error)
}
