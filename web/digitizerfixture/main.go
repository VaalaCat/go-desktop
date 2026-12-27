// Disposable, loopback-only browser digitizer acceptance peer. It exercises
// Native Session framing and actual WASM client input against an observable
// owned pixel/input fixture. It does not inject OS input or access a desktop.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/websocket"
)

var size = image.Pt(320, 200)

type observed struct {
	Kind         string
	ID           uint32
	Phase        desktop.ContactPhase
	Position     image.Point
	Pressure     uint16
	HasPressure  bool
	TiltX, TiltY int16
	HasTilt      bool
}
type digitizerState struct {
	Events  []observed
	Touches map[uint32]image.Point
	Pen     *desktop.PenEvent
	Resets  int
}
type fixture struct {
	*memory.Desktop
	mu    sync.Mutex
	state digitizerState
}

func (d *fixture) PointerCapabilities() desktop.PointerCapabilities {
	return desktop.PointerCapabilities{MaxTouches: 2, TouchPressure: true, Pen: true, PenPressure: true, PenTilt: true, PenHover: true}
}
func (d *fixture) InputGeometry(context.Context) (desktop.InputGeometry, error) {
	return desktop.InputGeometry{Generation: 1, Size: size}, nil
}
func paint(b *frame.Buffer, r image.Rectangle, v [4]byte) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			copy(b.Row(y, x, 1), v[:])
		}
	}
}
func (d *fixture) render() error {
	b, e := frame.New(size.X, size.Y, 0)
	if e != nil {
		return e
	}
	paint(b, b.Bounds(), [4]byte{37, 32, 24, 255})
	paint(b, image.Rect(8, 8, 312, 28), [4]byte{87, 77, 57, 255})
	paint(b, image.Rect(8, 35, 312, 192), [4]byte{53, 47, 36, 255})
	for id, p := range d.state.Touches {
		c := [4]byte{100, 210, 70, 255}
		if id%2 == 0 {
			c = [4]byte{210, 170, 80, 255}
		}
		paint(b, image.Rect(p.X-10, p.Y-10, p.X+11, p.Y+11).Intersect(b.Bounds()), c)
	}
	if p := d.state.Pen; p != nil {
		paint(b, image.Rect(p.Position.X-6, p.Position.Y-6, p.Position.X+7, p.Position.Y+7).Intersect(b.Bounds()), [4]byte{95, 95, 240, 255})
	}
	return d.Desktop.PublishOwned(b)
}
func (d *fixture) Touch(ctx context.Context, f desktop.TouchFrame) error {
	g, _ := d.InputGeometry(ctx)
	if f.Geometry != g {
		return desktop.ErrStaleInputGeometry
	}
	if e := f.Validate(); e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range f.Contacts {
		_, ok := d.state.Touches[c.ID]
		switch c.Phase {
		case desktop.ContactDown:
			if ok || len(d.state.Touches) >= 2 {
				return desktop.ErrInvalidContact
			}
			d.state.Touches[c.ID] = c.Position
		case desktop.ContactMove:
			if !ok {
				return desktop.ErrInvalidContact
			}
			d.state.Touches[c.ID] = c.Position
		case desktop.ContactUp, desktop.ContactCancel:
			if !ok {
				return desktop.ErrInvalidContact
			}
			delete(d.state.Touches, c.ID)
		}
		d.state.Events = append(d.state.Events, observed{Kind: "touch", ID: c.ID, Phase: c.Phase, Position: c.Position, Pressure: c.Pressure, HasPressure: c.HasPressure})
	}
	return d.render()
}
func (d *fixture) Pen(ctx context.Context, p desktop.PenEvent) error {
	g, _ := d.InputGeometry(ctx)
	if p.Geometry != g {
		return desktop.ErrStaleInputGeometry
	}
	if e := p.Validate(); e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.Phase == desktop.ContactCancel || p.Phase == desktop.ContactLeave {
		d.state.Pen = nil
	} else {
		v := p
		d.state.Pen = &v
	}
	d.state.Events = append(d.state.Events, observed{Kind: "pen", ID: p.ID, Phase: p.Phase, Position: p.Position, Pressure: p.Pressure, HasPressure: p.HasPressure, TiltX: p.TiltX, TiltY: p.TiltY, HasTilt: p.HasTilt})
	return d.render()
}
func (d *fixture) ResetInput(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.state.Touches)
	d.state.Pen = nil
	d.state.Resets++
	return d.render()
}
func (d *fixture) stateHTTP(w http.ResponseWriter, _ *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(d.state)
}
func main() {
	web := flag.String("web", "", "directory of built browser assets")
	flag.Parse()
	if *web == "" {
		log.Fatal("-web required")
	}
	b, e := frame.New(size.X, size.Y, 0)
	if e != nil {
		log.Fatal(e)
	}
	md, e := memory.NewOwned(b)
	if e != nil {
		log.Fatal(e)
	}
	defer md.Close()
	d := &fixture{Desktop: md, state: digitizerState{Touches: make(map[uint32]image.Point)}}
	if e = d.render(); e != nil {
		log.Fatal(e)
	}
	mux := http.NewServeMux()
	// Fixed public test assets only; no file traversal or real desktop data.
	for _, name := range []string{"desktop-viewer.js", "desktop-worker.js", "input.js", "wasm_exec.js", "go-desktop-browser.wasm"} {
		name := name
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
			if name == "go-desktop-browser.wasm" {
				w.Header().Set("Content-Type", "application/wasm")
			} else {
				w.Header().Set("Content-Type", "text/javascript")
			}
			http.ServeFile(w, r, filepath.Join(*web, name))
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>go-desktop digitizer fixture</title><body style="background:#151520"><canvas id="screen" style="display:block;width:640px;height:400px"></canvas></body>`)
	})
	mux.HandleFunc("/state", d.stateHTTP)
	server := session.NewServer(d, session.ServerConfig{TrustedStream: true, AllowInput: true})
	mux.HandleFunc("/session", func(w http.ResponseWriter, r *http.Request) {
		c, e := websocket.Accept(r.Context(), w, r, nil)
		if e != nil {
			return
		}
		_ = server.ServeConn(r.Context(), c)
	})
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		log.Fatal(e)
	}
	fmt.Println("http://" + listener.Addr().String())
	log.Fatal(http.Serve(listener, mux))
}
