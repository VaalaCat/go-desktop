//go:build windows

package windows_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/windows"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
)

// Run only on a disposable interactive Windows session and an explicitly
// selected, initially disabled driver-provisioned virtual target. This test
// does not open or alter any user's desktop automatically.
func TestVirtualOutputEnableCaptureDisable(t *testing.T) {
	id := os.Getenv("GO_DESKTOP_TEST_WINDOWS_INACTIVE_VIRTUAL_TARGET")
	if id == "" {
		t.Skip("requires an explicitly selected initially inactive virtual target device path")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p := windows.NewProvider(windows.Options{AllowVirtualOutputManagement: true})
	lookup := func(ctx context.Context) (desktop.VirtualOutput, error) {
		ds, e := p.VirtualOutputs(ctx)
		if e != nil {
			return desktop.VirtualOutput{}, e
		}
		for _, d := range ds {
			if d.ID == id {
				return d, nil
			}
		}
		return desktop.VirtualOutput{}, desktop.ErrDisplayModeUnavailable
	}
	d, e := lookup(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if d.Enabled {
		t.Fatal("fixture target must be inactive")
	}
	if e = p.SetVirtualOutputEnabled(ctx, id, true); e != nil {
		t.Fatal(e)
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if e := p.SetVirtualOutputEnabled(clean, id, false); e != nil {
			t.Errorf("restore fixture output: %v", e)
		}
	}()
	d, e = lookup(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !d.Enabled || d.CaptureDisplayID == "" {
		t.Fatalf("enabled target not capturable: %+v", d)
	}
	cap, e := engine.Open(ctx, p, desktop.Spec{DisplayID: d.CaptureDisplayID})
	if e != nil {
		t.Fatal(e)
	}
	defer cap.Close()
	if f, _, e := cap.Snapshot(ctx); e != nil || f.Buffer == nil {
		t.Fatalf("capture failed: %v", e)
	}
}
