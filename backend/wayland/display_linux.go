//go:build linux && !android

package wayland

import (
	"context"
	"fmt"
	"image"
	"sort"
	"strconv"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

const outputManagerIface = "zwlr_output_manager_v1"

type modeInfo struct {
	id        uint32
	size      image.Point
	refresh   int
	preferred bool
}
type headInfo struct {
	id               uint32
	name             string
	enabled          bool
	enabledKnown     bool
	current          uint32
	position         image.Point
	transform, scale uint32
	// Track presence independently of valid zero values.
	positioned, transformed, scaled bool
	adaptive                        uint32
	adaptiveKnown                   bool
	modes                           map[uint32]*modeInfo
}
type outputConfig struct {
	r                        *registry
	manager, serial, version uint32
	done                     bool
	heads                    map[uint32]*headInfo
	modes                    map[uint32]*headInfo
}

func readOutputConfig(ctx context.Context, r *registry, timeout time.Duration) (*outputConfig, error) {
	if !r.has(outputManagerIface, 1) {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	deadline := time.Now().Add(timeout)
	if v, ok := ctx.Deadline(); ok && v.Before(deadline) {
		deadline = v
	}
	if e := r.wire.conn.SetReadDeadline(deadline); e != nil {
		return nil, e
	}
	var version uint32
	for _, g := range r.globals[outputManagerIface] {
		if g.version >= 1 {
			version = min(g.version, 4)
			break
		}
	}
	id, e := r.one(outputManagerIface, 1, 4)
	if e != nil {
		return nil, e
	}
	c := &outputConfig{r: r, manager: id, version: version, heads: map[uint32]*headInfo{}, modes: map[uint32]*headInfo{}}
	// done is the atomic snapshot barrier, not a guessed number of events.
	for !c.done {
		ev, e := r.wire.read()
		if e != nil {
			return nil, e
		}
		if e = c.dispatch(ev); e != nil {
			return nil, e
		}
	}
	return c, nil
}
func (c *outputConfig) dispatch(ev event) error {
	if ev.id == c.manager {
		if ev.op == 2 {
			return desktop.ErrDisplayModeUnavailable
		}
		if e := ev.body.require(1); e != nil {
			return e
		}
		v, _ := ev.body.u(0)
		switch ev.op {
		case 0:
			if v < 0xff000000 || len(c.heads) >= 128 || c.heads[v] != nil {
				return fmt.Errorf("wayland: invalid output head")
			}
			c.heads[v] = &headInfo{id: v, modes: map[uint32]*modeInfo{}}
		case 1:
			c.serial = v
			c.done = true
		default:
			return fmt.Errorf("wayland: unexpected output manager event")
		}
		return nil
	}
	if h := c.heads[ev.id]; h != nil {
		switch ev.op {
		case 0, 1, 10, 11, 12:
			s, next, e := ev.body.str(0)
			if e != nil {
				return e
			}
			if e = ev.body.require(next); e != nil {
				return e
			}
			if ev.op == 0 {
				h.name = s
			}
		case 2:
			return ev.body.require(2)
		case 3, 4, 5, 6, 7:
			switch ev.op {
			case 3: // mode
				if e := ev.body.require(1); e != nil {
					return e
				}
				v, _ := ev.body.u(0)
				if v < 0xff000000 || len(c.modes) >= 4096 || c.modes[v] != nil || c.heads[v] != nil {
					return fmt.Errorf("wayland: invalid mode object")
				}
				h.modes[v] = &modeInfo{id: v}
				c.modes[v] = h
			case 4: // enabled
				if e := ev.body.require(1); e != nil {
					return e
				}
				v, _ := ev.body.u(0)
				h.enabled = v != 0
				h.enabledKnown = true
			case 5: // current_mode
				if e := ev.body.require(1); e != nil {
					return e
				}
				h.current, _ = ev.body.u(0)
			case 6:
				if e := ev.body.require(2); e != nil {
					return e
				}
				x, _ := ev.body.u(0)
				y, _ := ev.body.u(1)
				h.position = image.Pt(int(int32(x)), int(int32(y)))
				h.positioned = true
			case 7:
				if e := ev.body.require(1); e != nil {
					return e
				}
				h.transform, _ = ev.body.u(0)
				h.transformed = true
			}
		case 8:
			if e := ev.body.require(1); e != nil {
				return e
			}
			h.scale, _ = ev.body.u(0)
			h.scaled = true
		case 13:
			if c.version < 4 {
				return fmt.Errorf("wayland: unexpected adaptive sync event")
			}
			if e := ev.body.require(1); e != nil {
				return e
			}
			h.adaptive, _ = ev.body.u(0)
			h.adaptiveKnown = true
		case 9:
			if e := ev.body.require(0); e != nil {
				return e
			}
			for id := range h.modes {
				delete(c.modes, id)
			}
			delete(c.heads, h.id)
		default:
			return fmt.Errorf("wayland: unexpected output head event %d", ev.op)
		}
		return nil
	}
	if h := c.modes[ev.id]; h != nil {
		m := h.modes[ev.id]
		switch ev.op {
		case 0:
			if e := ev.body.require(2); e != nil {
				return e
			}
			w, _ := ev.body.u(0)
			hgt, _ := ev.body.u(1)
			if w == 0 || hgt == 0 || w > 65535 || hgt > 65535 {
				return fmt.Errorf("wayland: invalid mode size")
			}
			m.size = image.Pt(int(w), int(hgt))
		case 1:
			if e := ev.body.require(1); e != nil {
				return e
			}
			v, _ := ev.body.u(0)
			if v > 0x7fffffff {
				return fmt.Errorf("wayland: invalid refresh")
			}
			m.refresh = int(v)
		case 2:
			if e := ev.body.require(0); e != nil {
				return e
			}
			m.preferred = true
		case 3:
			if e := ev.body.require(0); e != nil {
				return e
			}
			delete(h.modes, ev.id)
			delete(c.modes, ev.id)
		default:
			return fmt.Errorf("wayland: unexpected output mode event")
		}
		return nil
	}
	return c.r.dispatch(ev)
}
func (c *outputConfig) find(displayID string) (*headInfo, error) {
	for _, o := range c.r.list() {
		if strconv.FormatUint(uint64(o.global), 10) != displayID {
			continue
		}
		if o.name == "" {
			return nil, desktop.ErrUnsupportedDisplayMode
		}
		var found *headInfo
		for _, h := range c.heads {
			if h.name == o.name && h.enabled {
				if found != nil {
					return nil, desktop.ErrDisplayModeUnavailable
				}
				found = h
			}
		}
		if found != nil {
			return found, nil
		}
	}
	return nil, desktop.ErrDisplayModeUnavailable
}
func modeID(h *headInfo, m *modeInfo) string {
	return fmt.Sprintf("%s:%dx%d@%d", h.name, m.size.X, m.size.Y, m.refresh)
}
func modeDisplay(h *headInfo, m *modeInfo) desktop.DisplayMode {
	px := m.size
	if h.transform&1 != 0 {
		px.X, px.Y = px.Y, px.X
	}
	var logical image.Point
	if h.scale > 0 {
		logical = image.Pt(int(int64(px.X)*256/int64(h.scale)), int(int64(px.Y)*256/int64(h.scale)))
	}
	return desktop.DisplayMode{ID: modeID(h, m), PixelSize: px, LogicalSize: logical, RefreshMilliHz: m.refresh, Current: h.current == m.id, Preferred: m.preferred}
}
func (c *outputConfig) list(h *headInfo) []desktop.DisplayMode {
	var result []desktop.DisplayMode
	seen := map[string]bool{}
	for _, m := range h.modes {
		if m.size.X == 0 {
			continue
		}
		id := modeID(h, m)
		if seen[id] {
			continue
		}
		seen[id] = true
		v := modeDisplay(h, m)
		for _, other := range h.modes {
			if modeID(h, other) == id {
				v.Current = v.Current || other.id == h.current
				v.Preferred = v.Preferred || other.preferred
			}
		}
		result = append(result, v)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}
func (p *Provider) withOutputConfig(ctx context.Context, f func(*outputConfig) error) error {
	r, e := discover(ctx, p.opt)
	if e != nil {
		return e
	}
	defer r.wire.close()
	stop := context.AfterFunc(ctx, func() { _ = r.wire.close() })
	defer stop()
	c, e := readOutputConfig(ctx, r, p.opt.OpenTimeout)
	if e != nil {
		return e
	}
	e = f(c)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return e
}
func (p *Provider) DisplayModes(ctx context.Context, displayID string) (modes []desktop.DisplayMode, err error) {
	err = p.withOutputConfig(ctx, func(c *outputConfig) error {
		h, e := c.find(displayID)
		if e != nil {
			return e
		}
		modes = c.list(h)
		if len(modes) == 0 {
			return desktop.ErrUnsupportedDisplayMode
		}
		return nil
	})
	return
}
func (p *Provider) SetDisplayMode(ctx context.Context, displayID, id string) error {
	if !p.opt.AllowDisplayModeChange {
		return desktop.ErrUnsupportedDisplayMode
	}
	return p.withOutputConfig(ctx, func(c *outputConfig) error {
		return c.setMode(displayID, id, p.opt.MaxPixels)
	})
}
func (c *outputConfig) setMode(displayID, id string, maxPixels int) error {
	h, e := c.find(displayID)
	if e != nil {
		return e
	}
	if current := h.modes[h.current]; current != nil && modeID(h, current) == id {
		return nil
	}
	var chosen *modeInfo
	for _, m := range h.modes {
		if modeID(h, m) == id {
			if chosen != nil {
				return desktop.ErrDisplayModeUnavailable
			}
			chosen = m
		}
	}
	if chosen == nil {
		return desktop.ErrDisplayModeUnavailable
	}
	if chosen.size.X <= 0 || chosen.size.Y <= 0 || int64(chosen.size.X)*int64(chosen.size.Y) > int64(maxPixels) {
		return fmt.Errorf("wayland: invalid or over-limit mode")
	}
	serial := c.serial
	if e = c.configure(h, chosen, 3); e != nil {
		return e
	}
	if e = c.r.wire.roundtrip(c.dispatch); e != nil {
		return e
	}
	if c.serial != serial || c.heads[h.id] != h || h.modes[chosen.id] != chosen {
		return desktop.ErrDisplayModeUnavailable
	}
	expected := c.expected(h, chosen)
	if e = c.configure(h, chosen, 2); e != nil {
		return e
	}
	if e = c.r.wire.roundtrip(c.dispatch); e != nil {
		return e
	}
	if c.heads[h.id] == h && h.enabled {
		if current := h.modes[h.current]; current != nil && modeID(h, current) == id && expectedMatches(expected, c.expected(nil, nil)) {
			return nil
		}
	}
	return fmt.Errorf("wayland: compositor accepted but did not confirm requested mode")
}

// Preserve all head properties across a full configuration, including the
// current mode of every non-selected head and disabled heads.
type expectedHead struct {
	name, mode                 string
	enabled                    bool
	pos                        image.Point
	transform, scale, adaptive uint32
}

func (c *outputConfig) expected(target *headInfo, mode *modeInfo) map[uint32]expectedHead {
	result := make(map[uint32]expectedHead, len(c.heads))
	for id, h := range c.heads {
		e := expectedHead{name: h.name, enabled: h.enabled}
		if h.enabled {
			e.pos, e.transform, e.scale, e.adaptive = h.position, h.transform, h.scale, h.adaptive
			cur := h.modes[h.current]
			if h == target {
				cur = mode
			}
			if cur != nil {
				e.mode = modeID(h, cur)
			}
		}
		result[id] = e
	}
	return result
}
func expectedMatches(a, b map[uint32]expectedHead) bool {
	if len(a) != len(b) {
		return false
	}
	for id, h := range a {
		if next, ok := b[id]; !ok || next != h {
			return false
		}
	}
	return true
}
func (c *outputConfig) configure(target *headInfo, chosen *modeInfo, op uint16) error {
	w := c.r.wire
	// Never send a partial configuration or guess state of another monitor.
	for _, h := range c.heads {
		if !h.enabledKnown || h.enabled && (!h.positioned || !h.transformed || !h.scaled || h.scale == 0 || h.scale > 16384 || h.transform > 7 || h.modes[h.current] == nil || c.version >= 4 && (!h.adaptiveKnown || h.adaptive > 1)) {
			return desktop.ErrUnsupportedDisplayMode
		}
	}
	config := w.alloc()
	if e := w.send(c.manager, 0, words(config, c.serial)); e != nil {
		return e
	}
	// Config owns head objects; do not recycle them while events may be pending.
	for _, h := range c.heads {
		if !h.enabled {
			if e := w.send(config, 1, words(h.id)); e != nil {
				return e
			}
			continue
		}
		ch := w.alloc()
		if e := w.send(config, 0, words(ch, h.id)); e != nil {
			return e
		}
		mode := h.current
		if h == target {
			mode = chosen.id
		}
		for _, req := range []struct {
			op   uint16
			body message
		}{
			{0, words(mode)}, {2, words(uint32(h.position.X), uint32(h.position.Y))}, {3, words(h.transform)}, {4, words(h.scale)},
		} {
			if e := w.send(ch, req.op, req.body); e != nil {
				return e
			}
		}
		if c.version >= 4 {
			if e := w.send(ch, 5, words(h.adaptive)); e != nil {
				return e
			}
		}
	}
	if e := w.send(config, op, nil); e != nil {
		return e
	}
	for {
		ev, e := w.read()
		if e != nil {
			return e
		}
		if ev.id != config {
			if e = c.dispatch(ev); e != nil {
				return e
			}
			continue
		}
		if e = ev.body.require(0); e != nil {
			return e
		}
		if e = w.destroy(config, 4); e != nil {
			return e
		}
		switch ev.op {
		case 0:
			return nil
		case 1:
			return fmt.Errorf("wayland: compositor rejected display configuration")
		case 2:
			return desktop.ErrDisplayModeUnavailable
		default:
			return fmt.Errorf("wayland: invalid configuration result")
		}
	}
}

var _ desktop.DisplayModeManager = (*Provider)(nil)
