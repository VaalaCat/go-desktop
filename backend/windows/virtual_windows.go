//go:build windows

package windows

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/go-mswin/win32"
)

type targetDeviceName struct {
	kind, size            uint32
	adapter               configLUID
	id, flags, technology uint32
	manufacturer, product uint16
	connector             uint32
	friendly              [64]uint16
	path                  [128]uint16
}

var _ [420 - unsafe.Sizeof(targetDeviceName{})]byte
var _ [unsafe.Sizeof(targetDeviceName{}) - 420]byte
var setDisplayConfig = win32.User32.NewProc("SetDisplayConfig")
var virtualTopologyMu sync.Mutex

func queryFullConfig(ctx context.Context) (configSnapshot, error) {
	if displayConfigSizes.Find() != nil || queryDisplayConfig.Find() != nil {
		return configSnapshot{}, fmt.Errorf("windows: CCD unavailable")
	}
	const flags = 1 | 16 // ALL_PATHS | VIRTUAL_MODE_AWARE
	for i := 0; i < 4; i++ {
		if e := ctx.Err(); e != nil {
			return configSnapshot{}, e
		}
		var np, nm uint32
		r, _, _ := displayConfigSizes.Call(flags, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&nm)))
		if r != 0 {
			return configSnapshot{}, fmt.Errorf("windows: GetDisplayConfigBufferSizes returned %d", r)
		}
		if np > 4096 || nm > 8192 {
			return configSnapshot{}, fmt.Errorf("windows: CCD topology too large")
		}
		if np == 0 {
			return configSnapshot{}, nil
		}
		paths := make([]configPath, np)
		modes := make([]configMode, max(1, nm))
		r, _, _ = queryDisplayConfig.Call(flags, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&paths[0])), uintptr(unsafe.Pointer(&nm)), uintptr(unsafe.Pointer(&modes[0])), 0)
		runtime.KeepAlive(paths)
		runtime.KeepAlive(modes)
		if r == 122 {
			continue
		}
		if r != 0 {
			return configSnapshot{}, fmt.Errorf("windows: QueryDisplayConfig returned %d", r)
		}
		if np > uint32(len(paths)) || nm > uint32(len(modes)) {
			return configSnapshot{}, fmt.Errorf("windows: invalid CCD lengths")
		}
		return configSnapshot{paths[:np], modes[:nm]}, nil
	}
	return configSnapshot{}, desktop.ErrDisplayModeUnavailable
}
func targetName(path configPath) (desktop.VirtualOutput, error) {
	if displayConfigDeviceInfo.Find() != nil {
		return desktop.VirtualOutput{}, desktop.ErrUnsupportedDisplayMode
	}
	info := targetDeviceName{kind: 2, size: uint32(unsafe.Sizeof(targetDeviceName{})), adapter: path.target.adapter, id: path.target.id}
	r, _, _ := displayConfigDeviceInfo.Call(uintptr(unsafe.Pointer(&info)))
	if r != 0 {
		return desktop.VirtualOutput{}, fmt.Errorf("windows: target device name returned %d", r)
	}
	id := syscall.UTF16ToString(info.path[:])
	if id == "" || info.technology != indirectVirtual {
		return desktop.VirtualOutput{}, desktop.ErrDisplayModeUnavailable
	}
	return desktop.VirtualOutput{ID: id, Name: syscall.UTF16ToString(info.friendly[:]), Enabled: path.isActive()}, nil
}

type namedTarget struct {
	desktop.VirtualOutput
	key pathID
}

func namedVirtualTargets(ctx context.Context, s configSnapshot) ([]namedTarget, error) {
	byKey := map[pathID]namedTarget{}
	for _, p := range s.paths {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if !p.isVirtual() {
			continue
		}
		key := p.targetID()
		if got, ok := byKey[key]; ok {
			if p.isActive() {
				got.Enabled = true
				byKey[key] = got
			}
			continue
		}
		v, e := targetName(p)
		if e != nil {
			return nil, e
		}
		byKey[key] = namedTarget{v, key}
	}
	var out []namedTarget
	for _, v := range byKey {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b namedTarget) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
func findVirtualTarget(ctx context.Context, s configSnapshot, id string) (namedTarget, error) {
	values, e := namedVirtualTargets(ctx, s)
	if e != nil {
		return namedTarget{}, e
	}
	var found namedTarget
	for _, v := range values {
		if strings.EqualFold(v.ID, id) {
			if found.ID != "" {
				return namedTarget{}, desktop.ErrDisplayModeUnavailable
			}
			found = v
		}
	}
	if found.ID == "" {
		return namedTarget{}, desktop.ErrDisplayModeUnavailable
	}
	return found, nil
}

// VirtualOutputs enumerates existing connected INDIRECT_VIRTUAL targets. It
// does not install drivers, create outputs, or enable any target.
func (p *Provider) VirtualOutputs(ctx context.Context) ([]desktop.VirtualOutput, error) {
	s, e := queryFullConfig(ctx)
	if e != nil {
		return nil, e
	}
	values, e := namedVirtualTargets(ctx, s)
	if e != nil {
		return nil, e
	}
	var active []configDisplaySource
	var ds []desktop.Display
	if slices.ContainsFunc(values, func(v namedTarget) bool { return v.Enabled }) {
		// Capture enumeration is a secondary view. A connected CCD target
		// may be valid even if the current process cannot capture it.
		active, _ = queryDisplaySources(ctx)
		ds, _ = p.ListDisplays(ctx)
		if e := ctx.Err(); e != nil {
			return nil, e
		}
	}
	var out []desktop.VirtualOutput
	for _, v := range values {
		if v.Enabled && s.isExtendedVirtual(v.key) {
			for _, a := range active {
				if a.identity.targetAdapter == v.key.adapter && a.identity.targetID == v.key.id {
					if slices.ContainsFunc(active, func(other configDisplaySource) bool {
						return strings.EqualFold(other.name, a.name) && other.identity != a.identity
					}) {
						continue
					}
					for _, d := range ds {
						if d.Virtual && strings.EqualFold(d.Name, a.name) {
							v.CaptureDisplayID = d.ID
							break
						}
					}
				}
			}
		}
		out = append(out, v.VirtualOutput)
	}
	return out, nil
}
func writeConfig(paths []configPath, modes []configMode, validate bool) error {
	if len(paths) == 0 {
		return desktop.ErrUnsupportedDisplayMode
	}
	var mptr unsafe.Pointer
	if len(modes) > 0 {
		mptr = unsafe.Pointer(&modes[0])
	}
	// SDC_USE_SUPPLIED_DISPLAY_CONFIG|SDC_VIRTUAL_MODE_AWARE. Neither SAVE_TO_DATABASE
	// nor ALLOW_CHANGES: preserve explicitly supplied modes and temporary state.
	flags := uintptr(0x20 | 0x8000)
	if validate {
		flags |= 0x40
	} else {
		flags |= 0x80
	}
	r, _, _ := setDisplayConfig.Call(uintptr(len(paths)), uintptr(unsafe.Pointer(&paths[0])), uintptr(len(modes)), uintptr(mptr), flags)
	runtime.KeepAlive(paths)
	runtime.KeepAlive(modes)
	if r != 0 {
		return fmt.Errorf("windows: SetDisplayConfig returned %d", r)
	}
	return nil
}

// SetVirtualOutputEnabled temporarily extends or detaches a driver-created
// existing target. The caller must explicitly authorize topology management;
// an absent driver-created target cannot be created by the Windows CCD API.
func (p *Provider) SetVirtualOutputEnabled(ctx context.Context, id string, enabled bool) error {
	if !p.opt.AllowVirtualOutputManagement || setDisplayConfig.Find() != nil {
		return desktop.ErrUnsupportedDisplayMode
	}
	virtualTopologyMu.Lock()
	defer virtualTopologyMu.Unlock()
	p.displayModeMu.Lock()
	defer p.displayModeMu.Unlock()
	before, e := queryFullConfig(ctx)
	if e != nil {
		return e
	}
	target, e := findVirtualTarget(ctx, before, id)
	if e != nil {
		return e
	}
	if target.Enabled == enabled {
		return nil
	}
	paths, e := before.modify(target.key, enabled)
	if e != nil {
		return e
	}
	paths, modes, e := before.compact(paths)
	if e != nil {
		return e
	}
	validated := configSnapshot{paths, modes}
	if e = writeConfig(paths, modes, true); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	fresh, e := queryFullConfig(ctx)
	if e != nil {
		return e
	}
	freshTarget, e := findVirtualTarget(ctx, fresh, id)
	if e != nil {
		return e
	}
	if freshTarget.key != target.key || freshTarget.Enabled != target.Enabled || !sameOtherPaths(before, fresh, target.key) {
		return desktop.ErrDisplayModeUnavailable
	}
	// Mode index arrays are query-specific; rebuild from the newest snapshot.
	paths, e = fresh.modify(target.key, enabled)
	if e != nil {
		return e
	}
	paths, modes, e = fresh.compact(paths)
	if e != nil {
		return e
	}
	if !samePaths(validated, configSnapshot{paths, modes}, nil) {
		return desktop.ErrDisplayModeUnavailable
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if e = writeConfig(paths, modes, false); e != nil {
		return e
	}
	confirm, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		after, e := queryFullConfig(confirm)
		if e == nil {
			got, e := findVirtualTarget(confirm, after, id)
			if e == nil && got.key == target.key && got.Enabled == enabled {
				if enabled && !after.isExtendedVirtual(target.key) {
					return fmt.Errorf("windows: target enabled but not an independent extended output; re-enumerate")
				}
				if !sameOtherPaths(before, after, target.key) {
					return fmt.Errorf("windows: topology changed outside requested virtual target; re-enumerate")
				}
				return nil
			}
		}
		select {
		case <-confirm.Done():
			return fmt.Errorf("windows: virtual topology change not confirmed; re-enumerate: %w", confirm.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

var _ desktop.VirtualOutputManager = (*Provider)(nil)
