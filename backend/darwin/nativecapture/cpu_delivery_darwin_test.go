//go:build darwin && !ios

package nativecapture

import (
	"context"
	"image"
	"testing"
	"unsafe"

	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
)

func TestCPUCallbackCopiesNoCVBufferRetain(t *testing.T) {
	pixels := []byte{1, 2, 3, 0, 4, 5, 6, 0, 7, 8, 9, 0, 10, 11, 12, 0}
	holds := 0
	a := &nativeAPI{
		valid:       func(uintptr) bool { return true },
		imageBuffer: func(uintptr) uintptr { return 2 },
		width:       func(uintptr) uintptr { return 2 },
		height:      func(uintptr) uintptr { return 2 },
		format:      func(uintptr) uint32 { return 0x42475241 },
		lock:        func(uintptr, uint64) int32 { holds++; return 0 },
		unlock:      func(uintptr, uint64) int32 { holds--; return 0 },
		base:        func(uintptr) unsafe.Pointer { return unsafe.Pointer(&pixels[0]) },
		stride:      func(uintptr) uintptr { return 8 },
		retain:      func(uintptr) uintptr { t.Fatal("CPU mode retained native buffer"); return 0 },
		iosurface:   func(uintptr) uintptr { t.Fatal("CPU mode requested native handle"); return 0 },
	}
	c := &capture{a: a, size: image.Pt(2, 2), cpu: cpustore.NewStore(4)}
	c.deliver(1)
	if holds != 0 {
		t.Fatal("mapping persisted after callback")
	}
	first, changed, e := c.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	pixels[0] = 99
	c.deliver(1)
	if holds != 0 {
		t.Fatal("mapping persisted across callback")
	}
	select {
	case <-changed:
	default:
		t.Fatal("second frame did not become available")
	}
	second, _, e := c.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if first.Sequence+1 != second.Sequence || first.Buffer.Pix[0] != 1 || second.Buffer.Pix[0] != 99 || first.Buffer.Pix[3] != 255 {
		t.Fatalf("bad immutable snapshots: %v to %v", first, second)
	}
	s := c.CaptureCallbackStats()
	if s.CPUMaps != 2 || s.CPUUnmaps != 2 || s.CPUMapErrors != 0 || s.CPUUnmapErrors != 0 {
		t.Fatalf("unbalanced lock accounting: %+v", s)
	}
}
