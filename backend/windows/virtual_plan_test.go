package windows

import (
	"slices"
	"testing"
)

func fixtureMode(src uint32, x int32) configMode {
	return configMode{uint64(src)<<32 | 1, 1, 800 | uint64(600)<<32, uint64(uint32(x))<<32 | 4}
}
func fixturePath(src, target, tech uint32, active bool, idx uint32) configPath {
	flags := uint32(0)
	if active {
		flags = 1
	}
	return configPath{source: configPathSource{adapter: configLUID{low: 1}, id: src, modeIndex: idx},
		target: configPathTarget{adapter: configLUID{low: 1}, id: target, modeIndex: invalidMode, technology: tech, available: 1}, flags: flags}
}
func TestVirtualCCDPlanEnable(t *testing.T) {
	physical := fixturePath(0, 10, 5, true, 0)
	// First candidate would clone the primary; second uses an independent source.
	v1 := fixturePath(0, 11, indirectVirtual, false, invalidMode)
	v2 := fixturePath(1, 11, indirectVirtual, false, invalidMode)
	s := configSnapshot{[]configPath{physical, v1, v2}, []configMode{fixtureMode(0, 0)}}
	paths, e := s.modify(v2.targetID(), true)
	if e != nil {
		t.Fatal(e)
	}
	if len(paths) != 2 || paths[0] != physical || paths[1].sourceID() != v2.sourceID() || !paths[1].isActive() || paths[1].source.modeIndex != invalidMode || paths[1].target.modeIndex != invalidMode {
		t.Fatalf("bad enable plan: %+v", paths)
	}
	p, m, e := s.compact(paths)
	if e != nil || !slices.Equal(p, paths) || !slices.Equal(m, s.modes) {
		t.Fatal(p, m, e)
	}
	if _, e = s.modify(physical.targetID(), false); e == nil {
		t.Fatal("physical mutation allowed")
	}
	s.paths = s.paths[:2]
	if _, e = s.modify(v1.targetID(), true); e == nil {
		t.Fatal("clone accepted")
	}
}
func TestVirtualCCDPlanDisable(t *testing.T) {
	p := fixturePath(0, 10, 5, true, 0)
	v := fixturePath(1, 11, indirectVirtual, true, 1)
	s := configSnapshot{[]configPath{p, v}, []configMode{fixtureMode(0, 0), fixtureMode(1, 800)}}
	paths, e := s.modify(v.targetID(), false)
	if e != nil || len(paths) != 1 || paths[0] != p {
		t.Fatal(paths, e)
	}
	s.modes[1] = fixtureMode(1, 0)
	if _, e = s.modify(v.targetID(), false); e == nil {
		t.Fatal("primary removal accepted")
	}
	s.modes[1] = fixtureMode(1, 800)
	s.paths = s.paths[1:]
	if _, e = s.modify(v.targetID(), false); e == nil {
		t.Fatal("last removal accepted")
	}
}
func TestVirtualCCDModeCompactionAndConfirmation(t *testing.T) {
	// virtual-aware 16-bit indices, clone group sentinel low16.
	p := fixturePath(1, 10, 5, true, 0)
	p.flags |= pathVirtualAware
	p.source.modeIndex = 2<<16 | invalidShort
	p.target.modeIndex = 3<<16 | invalidShort
	s := configSnapshot{[]configPath{p}, []configMode{{}, {}, fixtureMode(1, 0), {2}}}
	paths, modes, e := s.compact(s.paths)
	if e != nil || len(modes) != 2 || paths[0].source.modeIndex != invalidShort || paths[0].target.modeIndex != 1<<16|invalidShort {
		t.Fatal(paths, modes, e)
	}
	after := configSnapshot{paths, modes}
	if !sameOtherPaths(s, after, pathID{}) {
		t.Fatal("index change mistaken for mode change")
	}
	after.modes[0][2]++
	if sameOtherPaths(s, after, pathID{}) {
		t.Fatal("real mode change missed")
	}
}
