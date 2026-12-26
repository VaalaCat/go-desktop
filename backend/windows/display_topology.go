package windows

import "strings"

// A GDI source may clone to several targets. It is safe to classify it as
// virtual only when every active target for that source is available and
// explicitly reports INDIRECT_VIRTUAL. Indirect wired (16) is not virtual.
const indirectVirtual uint32 = 17

type activeTarget struct {
	name       string
	technology uint32
	available  bool
}

func virtualTargets(paths []activeTarget) map[string]bool {
	result := make(map[string]bool)
	for _, p := range paths {
		name := strings.ToUpper(p.name)
		if name == "" {
			continue
		}
		valid := p.technology == indirectVirtual && p.available
		if old, seen := result[name]; seen {
			valid = valid && old
		}
		result[name] = valid
	}
	return result
}
func isVirtualTarget(result map[string]bool, name string) bool {
	return result[strings.ToUpper(name)]
}
