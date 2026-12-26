//go:build darwin && !ios

package nativecapture

import (
	"testing"
	"unsafe"

	"github.com/go-macos/objc"
)

func TestOutputClassRegistration(t *testing.T) {
	// No capture permission, display, or stream is opened. This specifically
	// exercises real Objective-C method registration, which cross-build
	// alone cannot validate.
	if _, e := api(); e != nil {
		t.Skipf("ScreenCaptureKit unavailable: %v", e)
	}
	cls, e := outputClass()
	if e != nil || cls == 0 {
		t.Fatalf("native class registration: %v", e)
	}
	sel := objc.Sel("conformsToProtocol:")
	expected, e := inheritedMethodEncoding(objc.GetClass("NSObject"), sel)
	if e != nil {
		t.Fatal(e)
	}
	got, e := inheritedMethodEncoding(cls, sel)
	if e != nil || got != expected {
		t.Fatalf("conformance ABI encoding %q, want %q: %v", got, expected, e)
	}
	onThread(func() {
		o := objc.ID(cls).Send(objc.Sel("alloc")).Send(objc.Sel("init"))
		defer o.Send(objc.Sel("release"))
		if NSObject := objc.GetProtocol("NSObject"); NSObject != nil {
			if !objc.Send[bool](o, objc.Sel("conformsToProtocol:"), uintptr(unsafe.Pointer(NSObject))) {
				t.Fatal("NSObject protocol refused")
			}
		}
		if copying := objc.GetProtocol("NSCopying"); copying != nil {
			if objc.Send[bool](o, objc.Sel("conformsToProtocol:"), uintptr(unsafe.Pointer(copying))) {
				t.Fatal("unrelated protocol accepted")
			}
		}
	})
}

func TestMissingProtocolMetadata(t *testing.T) {
	if !acceptsCaptureProtocol(0, true) || acceptsCaptureProtocol(0, false) {
		t.Fatal("missing metadata fallback changed")
	}
}

func TestCaptureConfigurationFrameIntervalABI(t *testing.T) {
	if _, e := api(); e != nil {
		t.Skipf("ScreenCaptureKit unavailable: %v", e)
	}
	if unsafe.Sizeof(capTime{}) != 24 {
		t.Fatal("CMTime ABI must be 24 bytes")
	}
	want := capTime{Value: 33333, Timescale: 1000000, Flags: 1}
	var got capTime
	onThread(func() {
		cfg := objc.ClassID("SCStreamConfiguration").Send(objc.Sel("alloc")).Send(objc.Sel("init"))
		defer cfg.Send(objc.Sel("release"))
		cfg.Send(objc.Sel("setMinimumFrameInterval:"), want)
		got = objc.Send[capTime](cfg, objc.Sel("minimumFrameInterval"))
	})
	if got != want {
		t.Fatalf("minimumFrameInterval ABI: got=%+v want=%+v", got, want)
	}
}
