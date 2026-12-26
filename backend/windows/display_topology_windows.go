//go:build windows

package windows

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/go-mswin/win32"
)

// WINGDI.H CCD ABI. We do not interpret the mode-info union, but the OS
// requires an aligned 64-byte record buffer even for a path-only inquiry.
type sourceDeviceName struct {
	kind, size uint32
	adapter    configLUID
	id         uint32
	name       [32]uint16
}

var _ [72 - unsafe.Sizeof(configPath{})]byte
var _ [unsafe.Sizeof(configPath{}) - 72]byte
var _ [84 - unsafe.Sizeof(sourceDeviceName{})]byte
var _ [unsafe.Sizeof(sourceDeviceName{}) - 84]byte

var displayConfigSizes = win32.User32.NewProc("GetDisplayConfigBufferSizes")
var queryDisplayConfig = win32.User32.NewProc("QueryDisplayConfig")
var displayConfigDeviceInfo = win32.User32.NewProc("DisplayConfigGetDeviceInfo")

type configIdentity struct {
	sourceAdapter        configLUID
	sourceID             uint32
	targetAdapter        configLUID
	targetID, technology uint32
	targetAvailable      bool
}
type configDisplaySource struct {
	name     string
	identity configIdentity
}

func queryDisplaySources(ctx context.Context) ([]configDisplaySource, error) {
	if displayConfigSizes.Find() != nil || queryDisplayConfig.Find() != nil || displayConfigDeviceInfo.Find() != nil {
		return nil, fmt.Errorf("windows: display topology API unavailable")
	}
	const flags = 2 | 16 // QDC_ONLY_ACTIVE_PATHS | QDC_VIRTUAL_MODE_AWARE
	const insufficient = 122
	for attempt := 0; attempt < 4; attempt++ {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		var np, nm uint32
		r, _, _ := displayConfigSizes.Call(flags, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&nm)))
		if r != 0 {
			return nil, fmt.Errorf("windows: GetDisplayConfigBufferSizes returned %d", r)
		}
		if np > 4096 || nm > 8192 {
			return nil, fmt.Errorf("windows: display topology exceeds limit")
		}
		if np == 0 {
			return nil, nil
		}
		paths := make([]configPath, np)
		modes := make([]configMode, max(nm, 1))
		r, _, _ = queryDisplayConfig.Call(flags, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&paths[0])), uintptr(unsafe.Pointer(&nm)), uintptr(unsafe.Pointer(&modes[0])), 0)
		runtime.KeepAlive(modes)
		if r == insufficient {
			continue
		}
		if r != 0 {
			return nil, fmt.Errorf("windows: QueryDisplayConfig returned %d", r)
		}
		if np > uint32(len(paths)) || nm > uint32(len(modes)) {
			return nil, fmt.Errorf("windows: invalid display topology length")
		}
		targets := make([]configDisplaySource, 0, np)
		for _, p := range paths[:np] {
			if e := ctx.Err(); e != nil {
				return nil, e
			}
			if p.flags&1 == 0 {
				continue
			}
			info := sourceDeviceName{kind: 1, size: uint32(unsafe.Sizeof(sourceDeviceName{})), adapter: p.source.adapter, id: p.source.id}
			r, _, _ = displayConfigDeviceInfo.Call(uintptr(unsafe.Pointer(&info)))
			if r != 0 {
				return nil, fmt.Errorf("windows: DisplayConfigGetDeviceInfo returned %d", r)
			}
			name := syscall.UTF16ToString(info.name[:])
			if name == "" {
				return nil, fmt.Errorf("windows: empty display source name")
			}
			targets = append(targets, configDisplaySource{name, configIdentity{p.source.adapter, p.source.id, p.target.adapter, p.target.id, p.target.technology, p.target.available != 0}})
		}
		return targets, nil
	}
	return nil, fmt.Errorf("windows: display topology changed during enumeration")
}

func queryVirtualTargets(ctx context.Context) (map[string]bool, error) {
	sources, e := queryDisplaySources(ctx)
	if e != nil {
		return nil, e
	}
	targets := make([]activeTarget, 0, len(sources))
	for _, s := range sources {
		targets = append(targets, activeTarget{s.name, s.identity.technology, s.identity.targetAvailable})
	}
	return virtualTargets(targets), nil
}
func queryModeTarget(ctx context.Context, name string) (configIdentity, error) {
	sources, e := queryDisplaySources(ctx)
	if e != nil {
		return configIdentity{}, e
	}
	var result configIdentity
	found := false
	for _, s := range sources {
		if !strings.EqualFold(s.name, name) {
			continue
		}
		if found || !s.identity.targetAvailable {
			return configIdentity{}, desktop.ErrUnsupportedDisplayMode
		}
		result = s.identity
		found = true
	}
	if !found {
		return configIdentity{}, desktop.ErrDisplayModeUnavailable
	}
	return result, nil
}
