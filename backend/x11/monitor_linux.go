//go:build linux && !android

package x11

import (
	"fmt"
	"image"
	"strconv"
	"strings"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
)

// IDs for selectably native RandR monitors are distinct from historical X
// screen root IDs. Monitor atoms are ephemeral server identifiers.
func monitorID(root xproto.Window, atom xproto.Atom) string {
	return fmt.Sprintf("randr:%d:%d", root, atom)
}
func parseMonitorID(id string) (root, atom uint32, selected bool, err error) {
	if !strings.HasPrefix(id, "randr:") {
		return 0, 0, false, nil
	}
	s := strings.Split(id, ":")
	if len(s) != 3 {
		return 0, 0, true, desktop.ErrDisplayModeUnavailable
	}
	r, e := strconv.ParseUint(s[1], 10, 32)
	if e != nil || r == 0 {
		return 0, 0, true, desktop.ErrDisplayModeUnavailable
	}
	a, e := strconv.ParseUint(s[2], 10, 32)
	if e != nil || a == 0 {
		return 0, 0, true, desktop.ErrDisplayModeUnavailable
	}
	return uint32(r), uint32(a), true, nil
}
func monitorRect(m randr.MonitorInfo) image.Rectangle {
	return image.Rect(int(m.X), int(m.Y), int(m.X)+int(m.Width), int(m.Y)+int(m.Height))
}
func usableMonitor(r, root image.Rectangle) bool {
	return !r.Empty() && r.In(root) && r.Min.X >= 0 && r.Min.Y >= 0 && r.Min.X <= 32767 && r.Min.Y <= 32767
}
func monitorList(c *xgb.Conn, root xproto.Window) ([]randr.MonitorInfo, error) {
	r, e := randr.GetMonitors(c, root, true).Reply()
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, desktop.ErrDisplayModeUnavailable
	}
	return r.Monitors, nil
}

// Preserve the historical aggregate root. When more than one real RandR
// monitor exists (or a monitor is a smaller native rectangle), expose
// additional explicit selectable monitor IDs. A sole full-root monitor is
// intentionally not duplicated.
func monitorDisplays(c *xgb.Conn, root xproto.Window, bounds image.Rectangle) ([]desktop.Display, error) {
	list, e := monitorList(c, root)
	if e != nil {
		return nil, e
	}
	if len(list) == 1 && monitorRect(list[0]) == bounds {
		return nil, nil
	}
	out := make([]desktop.Display, 0, len(list))
	for _, m := range list {
		r := monitorRect(m)
		if m.Name == 0 || !usableMonitor(r, bounds) {
			continue
		}
		name := fmt.Sprintf("RandR monitor %d", m.Name)
		if n, e := xproto.GetAtomName(c, m.Name).Reply(); e == nil && n != nil && n.Name != "" {
			name = n.Name
		}
		out = append(out, desktop.Display{ID: monitorID(root, m.Name), Name: name, Bounds: r, PixelSize: r.Size()})
	}
	return out, nil
}

type selectedMonitor struct {
	atom  xproto.Atom
	mu    sync.RWMutex
	rect  image.Rectangle // latest successfully published coordinate mapping
	epoch uint64          // increments as soon as a native configuration event invalidates the mapping
}

func (m *selectedMonitor) geometry(c *xgb.Conn, root xproto.Window, rootBounds image.Rectangle) (image.Rectangle, error) {
	list, e := monitorList(c, root)
	if e != nil {
		return image.Rectangle{}, e
	}
	for _, monitor := range list {
		if monitor.Name == m.atom {
			r := monitorRect(monitor)
			if usableMonitor(r, rootBounds) {
				return r, nil
			}
			return image.Rectangle{}, fmt.Errorf("%w: RandR monitor moved outside root", desktop.ErrDisplayModeUnavailable)
		}
	}
	return image.Rectangle{}, fmt.Errorf("%w: selected RandR monitor removed; reopen or switch", desktop.ErrDisplayModeUnavailable)
}
func (m *selectedMonitor) set(r image.Rectangle) {
	if m != nil {
		m.mu.Lock()
		m.rect = r
		m.mu.Unlock()
	}
}
func (m *selectedMonitor) invalidate() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.rect = image.Rectangle{}
	m.epoch++
	m.mu.Unlock()
}
func (m *selectedMonitor) state() (image.Rectangle, uint64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rect, m.epoch
}
func (m *selectedMonitor) bounds() image.Rectangle { m.mu.RLock(); defer m.mu.RUnlock(); return m.rect }
func (m *selectedMonitor) toRoot(p image.Point) (image.Point, bool) {
	r := m.bounds()
	if r.Empty() || !p.In(image.Rectangle{Max: r.Size()}) {
		return image.Point{}, false
	}
	return p.Add(r.Min), true
}
