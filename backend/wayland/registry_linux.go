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

type global struct{ name, version uint32 }
type output struct {
	global, id        uint32
	version           uint32
	pos               image.Point
	size              image.Point
	scale, transform  int
	name, description string
}

func (o *output) display() desktop.Display {
	sz := o.size
	if o.transform&1 != 0 {
		sz.X, sz.Y = sz.Y, sz.X
	}
	scale := max(1, o.scale)
	name := o.name
	if name == "" {
		name = o.description
	}
	if name == "" {
		name = fmt.Sprintf("Wayland output %d", o.global)
	}
	logical := image.Pt(sz.X/scale, sz.Y/scale)
	return desktop.Display{ID: strconv.FormatUint(uint64(o.global), 10), Name: name, Bounds: image.Rectangle{Min: o.pos, Max: o.pos.Add(logical)}, PixelSize: sz}
}

type registry struct {
	wire        *wire
	id          uint32
	globals     map[string][]global
	outputs     map[uint32]*output
	globalCount int
}

func discover(ctx context.Context, opt Options) (*registry, error) {
	w, e := dial(ctx, opt.Display)
	if e != nil {
		return nil, e
	}
	return discoverWire(ctx, opt, w)
}

func discoverWire(ctx context.Context, opt Options, w *wire) (*registry, error) {
	var e error
	stop := context.AfterFunc(ctx, func() { _ = w.close() })
	defer stop()
	ok := false
	defer func() {
		if !ok {
			w.close()
		}
	}()
	deadline := time.Now().Add(opt.OpenTimeout)
	if dl, has := ctx.Deadline(); has && dl.Before(deadline) {
		deadline = dl
	}
	if e = w.conn.SetReadDeadline(deadline); e != nil {
		return nil, e
	}
	r := &registry{wire: w, id: w.alloc(), globals: make(map[string][]global), outputs: make(map[uint32]*output)}
	if e = w.send(1, 1, words(r.id)); e != nil {
		return nil, e
	}
	if e = w.roundtrip(r.dispatch); e != nil {
		return nil, e
	}
	if len(r.globals["wl_output"]) > 128 {
		return nil, fmt.Errorf("wayland: excessive output count")
	}
	for _, g := range r.globals["wl_output"] {
		o := &output{global: g.name, version: min(g.version, 4), scale: 1}
		o.id, e = r.bind(g, "wl_output", o.version)
		if e != nil {
			return nil, e
		}
		r.outputs[o.id] = o
	}
	if e = w.roundtrip(r.dispatch); e != nil {
		return nil, e
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	if e = w.conn.SetReadDeadline(time.Time{}); e != nil {
		return nil, e
	}
	ok = true
	return r, nil
}
func (r *registry) bind(g global, iface string, version uint32) (uint32, error) {
	if version == 0 || version > g.version {
		return 0, fmt.Errorf("wayland: unsupported %s version", iface)
	}
	id := r.wire.alloc()
	b := words(g.name)
	b = append(b, stringArg(iface)...)
	b = append(b, words(version, id)...)
	return id, r.wire.send(r.id, 0, b)
}
func (r *registry) one(iface string, minVersion, maxVersion uint32) (uint32, error) {
	for _, g := range r.globals[iface] {
		if g.version >= minVersion {
			return r.bind(g, iface, min(g.version, maxVersion))
		}
	}
	return 0, fmt.Errorf("wayland: compositor does not advertise %s >= %d", iface, minVersion)
}
func (r *registry) has(iface string, v uint32) bool {
	for _, g := range r.globals[iface] {
		if g.version >= v {
			return true
		}
	}
	return false
}
func (r *registry) list() []*output {
	out := make([]*output, 0, len(r.outputs))
	for _, o := range r.outputs {
		if o.size.X > 0 && o.size.Y > 0 {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].global < out[j].global })
	return out
}
func (r *registry) dispatch(ev event) error {
	if ev.id == r.id {
		switch ev.op {
		case 0:
			name, e := ev.body.u(0)
			if e != nil {
				return e
			}
			iface, next, e := ev.body.str(1)
			if e != nil {
				return e
			}
			version, e := ev.body.u(next)
			if e != nil {
				return e
			}
			if name == 0 || version == 0 || iface == "" {
				return fmt.Errorf("wayland: malformed registry global")
			}
			if r.globalCount >= 4096 {
				return fmt.Errorf("wayland: excessive globals")
			}
			r.globalCount++
			r.globals[iface] = append(r.globals[iface], global{name, version})
		case 1:
			if e := ev.body.require(1); e != nil {
				return e
			}
			name, _ := ev.body.u(0)
			for iface, gs := range r.globals {
				for i, g := range gs {
					if g.name == name {
						r.globals[iface] = append(gs[:i], gs[i+1:]...)
						r.globalCount--
						break
					}
				}
			}
			for id, o := range r.outputs {
				if o.global == name {
					delete(r.outputs, id)
				}
			}
		}
		return nil
	}
	if o := r.outputs[ev.id]; o != nil {
		switch ev.op {
		case 0: // geometry
			if len(ev.body) < 20 {
				return fmt.Errorf("wayland: malformed output geometry")
			}
			x, _ := ev.body.u(0)
			y, _ := ev.body.u(1)
			_, next, e := ev.body.str(5)
			if e != nil {
				return e
			}
			_, next, e = ev.body.str(next)
			if e != nil {
				return e
			}
			tr, e := ev.body.u(next)
			if e != nil {
				return e
			}
			if tr > 7 {
				return fmt.Errorf("wayland: invalid output transform")
			}
			o.pos = image.Pt(int(int32(x)), int(int32(y)))
			o.transform = int(tr)
		case 1: // mode
			if e := ev.body.require(4); e != nil {
				return e
			}
			flags, _ := ev.body.u(0)
			w, _ := ev.body.u(1)
			h, _ := ev.body.u(2)
			if flags&1 != 0 {
				if w == 0 || h == 0 || w > 65535 || h > 65535 {
					return fmt.Errorf("wayland: invalid output mode")
				}
				o.size = image.Pt(int(w), int(h))
			}
		case 3:
			if e := ev.body.require(1); e != nil {
				return e
			}
			scale, _ := ev.body.u(0)
			if scale == 0 || scale > 64 {
				return fmt.Errorf("wayland: invalid output scale")
			}
			o.scale = int(scale)
		case 4:
			name, _, e := ev.body.str(0)
			if e != nil {
				return e
			}
			o.name = name
		case 5:
			desc, _, e := ev.body.str(0)
			if e != nil {
				return e
			}
			o.description = desc
		}
	}
	return nil
}
