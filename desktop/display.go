package desktop

import (
	"context"
	"errors"
	"image"
	"slices"
	"sort"
	"time"
)

// ErrDisplaySelectionRequired means the provider selects a source only in a
// native consent UI during Open, not through pre-consent display enumeration.
var ErrDisplaySelectionRequired = errors.New("desktop: display selection required through native consent UI")

var ErrUnsupportedDisplayMode = errors.New("desktop: native display mode unsupported or disabled")
var ErrDisplayModeUnavailable = errors.New("desktop: display mode no longer available")

// DisplayMode is an exact, platform-enumerated mode, not a requested arbitrary
// size. ID is opaque and valid only for the current display configuration.
// RefreshMilliHz is zero when the platform does not report a refresh rate.
// LogicalSize is populated when the OS distinguishes points from pixels.
type DisplayMode struct {
	ID                     string
	PixelSize, LogicalSize image.Point
	RefreshMilliHz         int
	Current, Preferred     bool
}

// DisplayModeManager is an optional provider capability. SetDisplayMode changes
// the actual interactive OS display, not merely the encoded image size. It must
// be explicitly enabled by the provider's owner, and accepts only a mode
// previously enumerated for the selected display. Capture may need reopening:
// only a Desktop implementing Resizer guarantees live adaptation.
type DisplayModeManager interface {
	DisplayModes(context.Context, string) ([]DisplayMode, error)
	SetDisplayMode(context.Context, string, string) error
}

// DisplayUpdate contains a fresh immutable inventory. An error terminates the
// watch; callers may retry explicitly after a compositor/display disconnect.
type DisplayUpdate struct {
	Displays []Display
	Err      error
}

// WatchDisplays emits an initial inventory and subsequent topology changes.
// This portable, opt-in helper polls Provider.ListDisplays, not the capture
// frame. Providers remain responsible for fresh native enumeration. It does
// not silently switch, create or destroy displays, and stops on cancellation.
// The interval is clamped to at least 250ms; zero uses one second. Slow
// consumers get the latest topology rather than an unbounded event queue.
func WatchDisplays(ctx context.Context, p Provider, interval time.Duration) <-chan DisplayUpdate {
	ch := make(chan DisplayUpdate, 1)
	if interval <= 0 {
		interval = time.Second
	}
	interval = max(interval, 250*time.Millisecond)
	go func() {
		defer close(ch)
		if p == nil {
			ch <- DisplayUpdate{Err: errors.New("desktop: nil display provider")}
			return
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		var previous []Display
		first := true
		for {
			if ctx.Err() != nil {
				return
			}
			displays, err := p.ListDisplays(ctx)
			if ctx.Err() != nil {
				return
			}
			// Stable ID order makes enumeration order irrelevant. Copy before
			// sorting so we never mutate a provider-owned list.
			displays = slices.Clone(displays)
			sort.Slice(displays, func(i, j int) bool { return displays[i].ID < displays[j].ID })
			if err != nil || first || !slices.Equal(displays, previous) {
				update := DisplayUpdate{Displays: slices.Clone(displays), Err: err}
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- update:
				case <-ctx.Done():
					return
				}
				if err != nil {
					return
				}
				previous = displays
				first = false
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return ch
}

// DisplayModeReopener is an optional native provider contract for capture
// backends invalidated by a mode change. The identity is opaque and local to
// the current OS topology. ResolveDisplay must never substitute another
// display when identity is nonempty, even if its original ID disappeared.
// A provider Open must validate the first capture of the selected display.
type DisplayModeReopener interface {
	DisplayModeManager
	// ModeChangesEnabled reports explicit owner authorization, independent of inventory.
	ModeChangesEnabled() bool
	ResolveDisplay(ctx context.Context, displayID, identity string) (id, stableIdentity string, err error)
}
