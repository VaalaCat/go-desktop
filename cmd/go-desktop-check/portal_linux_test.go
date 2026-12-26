//go:build linux && !android

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
	"github.com/VaalaCat/go-desktop/desktop"
)

type consentFixture struct {
	caps, lists, opens int
	spec               desktop.Spec
}

func (p *consentFixture) Capabilities(context.Context) (desktop.Capabilities, error) {
	p.caps++
	return desktop.Capabilities{Capture: true, Cursor: true}, nil
}
func (p *consentFixture) ListDisplays(context.Context) ([]desktop.Display, error) {
	p.lists++
	return nil, desktop.ErrDisplaySelectionRequired
}
func (p *consentFixture) Open(_ context.Context, s desktop.Spec) (desktop.Desktop, error) {
	p.opens++
	p.spec = s
	return nil, errors.New("portal: user canceled selection")
}
func TestPortalCheckPreflightAndDenial(t *testing.T) {
	ctx := context.Background()
	p := &consentFixture{}
	before, e := readListing(ctx, p)
	if e != nil || !before.SelectionRequired || before.DisplaySelection != "compositor-consent" || len(before.Displays) != 0 || p.caps != 1 || p.lists != 1 {
		t.Fatal(before, p, e)
	}
	active, why, e := activeListingForOS(ctx, p, desktop.Spec{}, before, "linux")
	if e != nil || !active.SelectionRequired || why == "" || p.caps != 1 || p.lists != 1 {
		t.Fatalf("unexpected repeat inventory: %+v %s %+v %v", active, why, p, e)
	}
	d, retry, e := openAutoDesktop(ctx, p, desktop.Spec{}, false)
	if e == nil || d != nil || retry || p.opens != 1 || p.spec.DisplayID != "" || p.spec.Virtual {
		t.Fatalf("consent retry or wrong spec: %+v %v %v", p, retry, e)
	}
}
func TestPortalCheckAutoRouting(t *testing.T) {
	for _, name := range []string{"GNOME", "KDE"} {
		t.Setenv("XDG_SESSION_TYPE", "wayland")
		t.Setenv("XDG_CURRENT_DESKTOP", name)
		t.Setenv("WAYLAND_DISPLAY", "not-a-real-compositor")
		p, e := platform(false, true, false, false)
		if e != nil {
			t.Fatal(e)
		}
		if _, ok := p.(*portal.Provider); !ok {
			t.Fatalf("%s selected %T", name, p)
		}
		p, e = portalCheckProvider(true)
		if e != nil {
			t.Fatal(e)
		}
		if _, ok := p.(*portal.Provider); !ok {
			t.Fatalf("wrong session provider %T", p)
		}
	}
}
