//go:build linux && !android

package x11

import (
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"testing"
)

func TestXKBPhysicalNameReply(t *testing.T) {
	b := make([]byte, 32+4*4)
	xgb.Put32(b[4:], 4)
	xgb.Put32(b[8:], xkbKeyNames)
	b[12], b[13], b[18], b[19] = 8, 255, 38, 4
	copy(b[32:], "AC01AD01AC01FK01")
	got, e := parseXKBNames(b)
	if e != nil {
		t.Fatal(e)
	}
	if _, dup := got[desktop.KeyUsageA]; dup {
		t.Fatal("ambiguous physical name accepted")
	}
	if got[desktop.KeyUsage(0x14)] != 39 || got[desktop.KeyUsageF1] != 41 {
		t.Fatal(got)
	}
	b[19] = 5
	if _, e = parseXKBNames(b); e == nil {
		t.Fatal("truncated XKB names accepted")
	}
	if xkbPhysicalNames["AE10"] != desktop.KeyUsage0 || xkbPhysicalNames["AB01"] != desktop.KeyUsageZ {
		t.Fatal("physical name mapping incorrect")
	}
}
