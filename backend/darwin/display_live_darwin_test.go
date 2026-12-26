//go:build darwin && !ios

package darwin_test

import (
	"context"
	"image"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/darwin"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
)

// Explicit real-device test only. It creates and closes two dedicated virtual
// monitor identities, never changes a physical screen or existing mode.
func TestVirtualReplacementNative(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_PRIVATE_VIRTUAL_REPLACE") != "1" {
		t.Skip("requires explicit disposable macOS desktop")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	p := darwin.NewProvider(darwin.Options{AllowPrivateVirtual: true, AllowResize: true, VirtualName: "go-desktop replace test"})
	s, e := engine.Open(ctx, p, desktop.Spec{Virtual: true, Size: image.Pt(640, 480)})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := s.Close(); e != nil {
			t.Error(e)
		}
	})
	verify := func(want image.Point) string {
		t.Helper()
		f, _, e := s.Snapshot(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if f.Buffer.Bounds().Size() != want {
			t.Fatalf("wrong snapshot size: %v", f.Buffer.Bounds().Size())
		}
		ds, e := s.ListDisplays(ctx)
		if e != nil {
			t.Fatal(e)
		}
		var owned string
		for _, d := range ds {
			if d.Virtual {
				if owned != "" {
					t.Fatal("old virtual display still present")
				}
				owned = d.ID
			}
		}
		if owned == "" {
			t.Fatal("no owned display in inventory")
		}
		return owned
	}
	old := verify(image.Pt(640, 480))
	if e := s.Switch(ctx, desktop.Spec{Virtual: true, Size: image.Pt(800, 600)}); e != nil {
		t.Fatal(e)
	}
	if got := verify(image.Pt(800, 600)); got == old {
		t.Fatal("expected new native display identity")
	}
}
