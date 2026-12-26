package windows

import "testing"

func TestVirtualTargets(t *testing.T) {
	m := virtualTargets([]activeTarget{
		{"virtual", 17, true}, {"VIRTUAL", 17, true},
		{"clone", 17, true}, {"CLONE", 5, true},
		{"wired", 16, true}, {"missing", 17, false},
		{"physical", 10, true},
	})
	if !isVirtualTarget(m, "Virtual") || isVirtualTarget(m, "clone") || isVirtualTarget(m, "wired") || isVirtualTarget(m, "missing") || isVirtualTarget(m, "physical") || isVirtualTarget(m, "unknown") {
		t.Fatal(m)
	}
}
