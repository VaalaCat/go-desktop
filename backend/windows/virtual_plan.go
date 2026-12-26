package windows

import (
	"fmt"
	"slices"
)

const (
	pathActive       = 1
	pathVirtualAware = 8
	invalidMode      = ^uint32(0)
	invalidShort     = uint32(0xffff)
)

type configLUID struct {
	low  uint32
	high int32
}
type configPathSource struct {
	adapter               configLUID
	id, modeIndex, status uint32
}
type configPathTarget struct {
	adapter                                                           configLUID
	id, modeIndex, technology, rotation, scaling                      uint32
	refreshNumerator, refreshDenominator, scanline, available, status uint32
}
type configPath struct {
	source configPathSource
	target configPathTarget
	flags  uint32
}
type configMode [8]uint64

type pathID struct {
	adapter configLUID
	id      uint32
}

func (p configPath) targetID() pathID { return pathID{p.target.adapter, p.target.id} }
func (p configPath) sourceID() pathID { return pathID{p.source.adapter, p.source.id} }
func (p configPath) sourceIndex() uint32 {
	if p.flags&pathVirtualAware != 0 {
		return p.source.modeIndex >> 16
	}
	return p.source.modeIndex
}
func (p configPath) isActive() bool { return p.flags&pathActive != 0 }
func (p configPath) isVirtual() bool {
	return p.target.technology == indirectVirtual && p.target.available != 0
}

type configSnapshot struct {
	paths []configPath
	modes []configMode
}

// modeByIndex resolves only the source/target/desktop mode indices reported
// by the same CCD query. A missing or malformed index fails closed.
func (s configSnapshot) sourceMode(p configPath) (configMode, bool) {
	index := p.sourceIndex()
	if index >= uint32(len(s.modes)) {
		return configMode{}, false
	}
	m := s.modes[index]
	// DISPLAYCONFIG_MODE_INFO header: type=SOURCE (1), OS source ID, LUID.
	if uint32(m[0]) != 1 || uint32(m[0]>>32) != p.source.id || uint32(m[1]) != p.source.adapter.low || int32(m[1]>>32) != p.source.adapter.high {
		return configMode{}, false
	}
	return m, true
}
func (m configMode) primarySource() bool {
	// Source mode union: width,height,pixelFormat, POINTL position.
	return uint32(m[3]>>32) == 0 && uint32(m[4]) == 0
}
func (s configSnapshot) active() []configPath {
	var out []configPath
	for _, p := range s.paths {
		if p.isActive() {
			out = append(out, p)
		}
	}
	return out
}

// Build a complete temporary topology, preserving all existing path records
// and modes. New paths cannot clone an existing source. No primary/last
// display removal is allowed. No active physical path is changed.
func (s configSnapshot) modify(target pathID, enable bool) ([]configPath, error) {
	active := s.active()
	var selected []configPath
	for _, p := range s.paths {
		if p.targetID() == target && p.isVirtual() {
			selected = append(selected, p)
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("windows: virtual target unavailable")
	}
	var current *configPath
	for i := range active {
		if active[i].targetID() == target {
			if current != nil {
				return nil, fmt.Errorf("windows: ambiguous virtual target")
			}
			current = &active[i]
		}
	}
	if current != nil && !current.isVirtual() {
		return nil, fmt.Errorf("windows: target is not an available virtual output")
	}
	if enable {
		if current != nil {
			return active, nil
		}
		for _, candidate := range selected {
			if slices.ContainsFunc(active, func(p configPath) bool { return p.sourceID() == candidate.sourceID() }) {
				continue
			}
			// All indices invalid: OS chooses a supported mode/position for this new
			// source. Existing explicit modes will not be allowed to change.
			candidate.source.modeIndex = invalidMode
			candidate.target.modeIndex = invalidMode
			candidate.target.refreshNumerator = 0
			candidate.target.refreshDenominator = 0
			candidate.target.scanline = 0
			candidate.target.rotation = 1  // identity for a newly extended output
			candidate.target.scaling = 128 // preferred scaling, OS chooses new target mode
			candidate.flags |= pathActive
			return append(active, candidate), nil
		}
		return nil, fmt.Errorf("windows: no unused source for extending virtual target")
	}
	if current == nil {
		return active, nil
	}
	if len(active) < 2 {
		return nil, fmt.Errorf("windows: refusing to disable last active display")
	}
	if slices.ContainsFunc(active, func(p configPath) bool { return p.targetID() != target && p.sourceID() == current.sourceID() }) {
		return nil, fmt.Errorf("windows: refusing to modify cloned virtual target")
	}
	mode, ok := s.sourceMode(*current)
	if !ok || mode.primarySource() {
		return nil, fmt.Errorf("windows: refusing to disable primary or unidentified display")
	}
	return slices.DeleteFunc(active, func(p configPath) bool { return p.targetID() == target }), nil
}

// Re-index only the mode records referenced by the supplied paths. Query
// returns indexes tied to its own array; never synthesize an existing mode.
func (s configSnapshot) compact(paths []configPath) ([]configPath, []configMode, error) {
	paths = slices.Clone(paths)
	var modes []configMode
	indexMap := map[uint32]uint32{}
	mapIndex := func(idx, invalid uint32) (uint32, error) {
		if idx == invalid {
			return invalid, nil
		}
		if idx >= uint32(len(s.modes)) {
			return 0, fmt.Errorf("windows: invalid CCD mode index")
		}
		if n, ok := indexMap[idx]; ok {
			return n, nil
		}
		n := uint32(len(modes))
		if n >= invalid {
			return 0, fmt.Errorf("windows: mode index limit")
		}
		indexMap[idx] = n
		modes = append(modes, s.modes[idx])
		return n, nil
	}
	for i := range paths {
		p := &paths[i]
		if p.flags&pathVirtualAware != 0 {
			src, e := mapIndex(p.source.modeIndex>>16, invalidShort)
			if e != nil {
				return nil, nil, e
			}
			tgt, e := mapIndex(p.target.modeIndex>>16, invalidShort)
			if e != nil {
				return nil, nil, e
			}
			desk, e := mapIndex(p.target.modeIndex&invalidShort, invalidShort)
			if e != nil {
				return nil, nil, e
			}
			p.source.modeIndex = src<<16 | p.source.modeIndex&invalidShort
			p.target.modeIndex = tgt<<16 | desk
		} else {
			var e error
			p.source.modeIndex, e = mapIndex(p.source.modeIndex, invalidMode)
			if e != nil {
				return nil, nil, e
			}
			p.target.modeIndex, e = mapIndex(p.target.modeIndex, invalidMode)
			if e != nil {
				return nil, nil, e
			}
		}
	}
	return paths, modes, nil
}

// Compare exact non-target path and referenced modes, independent of index
// reordering and volatile status flags.
func sameOtherPaths(before, after configSnapshot, target pathID) bool {
	return samePaths(before, after, &target)
}
func samePaths(before, after configSnapshot, target *pathID) bool {
	selectPaths := func(s configSnapshot) []configPath {
		p := s.active()
		if target == nil {
			return p
		}
		return slices.DeleteFunc(p, func(v configPath) bool { return v.targetID() == *target })
	}
	a, b := selectPaths(before), selectPaths(after)
	if len(a) != len(b) {
		return false
	}
	for _, v := range a {
		i := slices.IndexFunc(b, func(p configPath) bool { return p.targetID() == v.targetID() && p.sourceID() == v.sourceID() })
		if i < 0 {
			return false
		}
		x, am, e := before.compact([]configPath{v})
		if e != nil {
			return false
		}
		y, bm, e := after.compact([]configPath{b[i]})
		if e != nil {
			return false
		}
		x[0].source.status = 0
		y[0].source.status = 0
		x[0].target.status = 0
		y[0].target.status = 0
		if x[0] != y[0] || !slices.Equal(am, bm) {
			return false
		}
	}
	return true
}

func (s configSnapshot) isExtendedVirtual(target pathID) bool {
	var selected *configPath
	active := s.active()
	for i := range active {
		p := &active[i]
		if p.targetID() == target && p.isVirtual() {
			if selected != nil {
				return false
			}
			selected = p
		}
	}
	if selected == nil {
		return false
	}
	return !slices.ContainsFunc(active, func(p configPath) bool { return p.targetID() != target && p.sourceID() == selected.sourceID() })
}
