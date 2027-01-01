//go:build windows

package windows

import (
	sc "github.com/go-mswin/screencapture"
	"testing"
)

func TestIndependentCursorPrefersDuplication(t *testing.T) {
	d := sc.Display{AdapterIndex: 0, OutputIndex: 0, Rotation: sc.RotationIdentity}
	for _, tc := range []struct {
		opt  Options
		want bool
	}{
		{Options{IndependentCursor: true}, true},
		{Options{IndependentCursor: true, RequireDXGI: true}, true},
		{Options{NativeSurfaces: true, IndependentCursor: true}, false},
		{Options{ShowsCursor: true}, false},
		{Options{TrustNativeDXGIDamage: true}, true},
		{Options{}, false},
	} {
		if got := preferDirectCPU(tc.opt, d); got != tc.want {
			t.Fatal(tc.opt, got, tc.want)
		}
	}
	d.AdapterIndex = -1
	if preferDirectCPU(Options{IndependentCursor: true}, d) {
		t.Fatal("unavailable duplication chosen")
	}
}
