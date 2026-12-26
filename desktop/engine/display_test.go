package engine

import (
	"context"
	"errors"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
)

type modeProvider struct {
	*provider
	mode string
}

func (p *modeProvider) DisplayModes(context.Context, string) ([]desktop.DisplayMode, error) {
	return []desktop.DisplayMode{{ID: "fixture-mode", PixelSize: image.Pt(4, 4)}}, nil
}
func (p *modeProvider) SetDisplayMode(_ context.Context, displayID, modeID string) error {
	if displayID != "fixture" || modeID != "fixture-mode" {
		return desktop.ErrDisplayModeUnavailable
	}
	p.mode = modeID
	return nil
}
func TestEngineDisplayModeForwarding(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &modeProvider{provider: &provider{}}
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	ds, e := s.DisplayModes(ctx, "fixture")
	if e != nil || len(ds) != 1 {
		t.Fatal(ds, e)
	}
	if e = s.SetDisplayMode(ctx, "fixture", ds[0].ID); e != nil || p.mode != "fixture-mode" {
		t.Fatal(e)
	}
	if p.opens != 1 {
		t.Fatal("implicit capture restart")
	}
	w := s.WatchDisplays(ctx, 0)
	if v := <-w; v.Err != nil || len(v.Displays) != 1 {
		t.Fatal(v)
	}
	s.Close()
	if e = s.SetDisplayMode(ctx, "fixture", ds[0].ID); !errors.Is(e, ErrClosed) {
		t.Fatal(e)
	}
	if e = (<-s.WatchDisplays(ctx, 0)).Err; !errors.Is(e, ErrClosed) {
		t.Fatal(e)
	}
}
func TestEngineDisplayModeUnsupported(t *testing.T) {
	ctx := context.Background()
	s, e := Open(ctx, &provider{}, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if _, e = s.DisplayModes(ctx, "fixture"); !errors.Is(e, desktop.ErrUnsupportedDisplayMode) {
		t.Fatal(e)
	}
}
