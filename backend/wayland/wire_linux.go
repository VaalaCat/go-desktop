//go:build linux && !android

package wayland

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Minimal Wayland wire client. Only a single goroutine dispatches events and
// allocates object IDs; writes may concurrently originate from input callers.
// All protocols below are big-endian-safe: the Wayland wire uses native order.
var order = binary.NativeEndian

type message []byte

func words(values ...uint32) message {
	b := make(message, 4*len(values))
	for i, v := range values {
		order.PutUint32(b[4*i:], v)
	}
	return b
}
func (m message) u(i int) (uint32, error) {
	if i < 0 || i > len(m)/4-1 {
		return 0, io.ErrUnexpectedEOF
	}
	return order.Uint32(m[i*4:]), nil
}
func (m message) require(n int) error {
	if len(m) != n*4 {
		return fmt.Errorf("wayland: invalid message size: %d expected %d", len(m), n*4)
	}
	return nil
}
func stringArg(s string) message {
	n := len(s) + 1
	b := make(message, 4+((n+3)&^3))
	order.PutUint32(b, uint32(n))
	copy(b[4:], s)
	return b
}
func (m message) str(start int) (string, int, error) {
	n, err := m.u(start)
	if err != nil {
		return "", 0, err
	}
	if n == 0 {
		return "", start + 1, nil
	}
	end := uint64(start+1)*4 + uint64(n)
	pad := (end + 3) &^ 3
	if pad > uint64(len(m)) || m[end-1] != 0 {
		return "", 0, io.ErrUnexpectedEOF
	}
	return string(m[(start+1)*4 : end-1]), int(pad) / 4, nil
}

type event struct {
	id   uint32
	op   uint16
	body message
}
type wire struct {
	conn    *net.UnixConn
	mu      sync.Mutex
	next    uint32
	free    []uint32
	retired map[uint32]bool
}

func dial(ctx context.Context, display string) (*wire, error) {
	if display == "" {
		display = os.Getenv("WAYLAND_DISPLAY")
	}
	if display == "" {
		return nil, fmt.Errorf("wayland: WAYLAND_DISPLAY not configured; refusing implicit X11 fallback")
	}
	if !filepath.IsAbs(display) {
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" {
			return nil, fmt.Errorf("wayland: XDG_RUNTIME_DIR not configured")
		}
		if filepath.Base(display) != display {
			return nil, fmt.Errorf("wayland: invalid display name")
		}
		display = filepath.Join(dir, display)
	}
	conn, e := (&net.Dialer{}).DialContext(ctx, "unix", display)
	if e != nil {
		return nil, fmt.Errorf("wayland: connect to compositor: %w", e)
	}
	return newWire(conn.(*net.UnixConn)), nil
}
func newWire(conn *net.UnixConn) *wire {
	return &wire{conn: conn, next: 2, retired: make(map[uint32]bool)}
}

func (w *wire) alloc() uint32 {
	if i := len(w.free) - 1; i >= 0 {
		id := w.free[i]
		w.free = w.free[:i]
		return id
	}
	id := w.next
	w.next++
	return id
}
func (w *wire) retire(id uint32) { w.retired[id] = true }
func (w *wire) write(id uint32, op uint16, b message, fd int) error {
	if id == 0 || len(b)%4 != 0 || len(b) > 65527 {
		return fmt.Errorf("wayland: invalid request")
	}
	out := make([]byte, 8+len(b))
	order.PutUint32(out, id)
	order.PutUint32(out[4:], uint32(len(out))<<16|uint32(op))
	copy(out[8:], b)
	w.mu.Lock()
	defer w.mu.Unlock()
	if e := w.conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); e != nil {
		return e
	}
	var n int
	var e error
	if fd >= 0 {
		oob := unix.UnixRights(fd)
		var oobn int
		n, oobn, e = w.conn.WriteMsgUnix(out, oob, nil)
		if e == nil && oobn != len(oob) {
			e = io.ErrShortWrite
		}
	} else {
		n, e = w.conn.Write(out)
	}
	if e != nil {
		return e
	}
	for n < len(out) {
		m, e := w.conn.Write(out[n:])
		if e != nil {
			return e
		}
		if m == 0 {
			return io.ErrShortWrite
		}
		n += m
	}
	return nil
}
func (w *wire) send(id uint32, op uint16, b message) error { return w.write(id, op, b, -1) }
func (w *wire) destroy(id uint32, op uint16) error {
	if id == 0 {
		return nil
	}
	e := w.send(id, op, nil)
	if e == nil {
		w.retire(id)
	}
	return e
}
func (w *wire) close() error { return w.conn.Close() }
func (w *wire) read() (event, error) {
	for {
		var header [8]byte
		if _, e := io.ReadFull(w.conn, header[:]); e != nil {
			return event{}, e
		}
		id := order.Uint32(header[:4])
		packed := order.Uint32(header[4:])
		size := int(packed >> 16)
		if size < 8 || size%4 != 0 {
			return event{}, fmt.Errorf("wayland: invalid event size %d", size)
		}
		body := make(message, size-8)
		if _, e := io.ReadFull(w.conn, body); e != nil {
			return event{}, e
		}
		op := uint16(packed)
		if id == 1 {
			switch op {
			case 0:
				obj, e := body.u(0)
				if e != nil {
					return event{}, e
				}
				code, e := body.u(1)
				if e != nil {
					return event{}, e
				}
				msg, _, e := body.str(2)
				if e != nil {
					return event{}, e
				}
				return event{}, fmt.Errorf("wayland: compositor protocol error object=%d code=%d: %s", obj, code, msg)
			case 1:
				if e := body.require(1); e != nil {
					return event{}, e
				}
				dead, _ := body.u(0)
				if w.retired[dead] {
					delete(w.retired, dead)
					w.free = append(w.free, dead)
				}
				continue
			}
		}
		return event{id: id, op: op, body: body}, nil
	}
}
func (w *wire) roundtrip(dispatch func(event) error) error {
	callback := w.alloc()
	if e := w.send(1, 0, words(callback)); e != nil {
		return e
	}
	// wl_callback is destroyed by the server after done.
	w.retire(callback)
	for {
		ev, e := w.read()
		if e != nil {
			return e
		}
		if ev.id == callback && ev.op == 0 {
			return ev.body.require(1)
		}
		if e = dispatch(ev); e != nil {
			return e
		}
	}
}
