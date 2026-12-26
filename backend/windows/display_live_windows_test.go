//go:build windows

package windows_test

import (
	"context"
	"os"
	"testing"

	"github.com/VaalaCat/go-desktop/backend/windows"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
)

// Existing signed IDD only, no driver install or display mode change.
func TestExternalVirtualNative(t *testing.T) {
	id := os.Getenv("GO_DESKTOP_TEST_WINDOWS_VIRTUAL_ID")
	if id == "" {
		t.Skip("requires explicitly selected existing Windows virtual monitor ID")
	}
	ctx := context.Background()
	p := windows.NewProvider(windows.Options{})
	ds, e := p.ListDisplays(ctx)
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, d := range ds {
		if d.ID == id && d.Virtual {
			found = true
		}
	}
	if !found {
		t.Fatal("selected monitor is not positively identified as an indirect virtual target")
	}
	s, e := engine.Open(ctx, p, desktop.Spec{DisplayID: id})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if _, _, e := s.Snapshot(ctx); e != nil {
		t.Fatal(e)
	}
}
