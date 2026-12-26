//go:build wasip1 && wasm

// go-desktop WASI reactor: caller owns all network I/O and linear memory
// buffers. Handles are scoped to one instance; at most 8 sessions and 80MiB
// of explicit host-allocated buffers. No arbitrary pointer dereference.
package main

import (
	"encoding/binary"
	"errors"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
	"runtime"
	"unsafe"
)

// RFB and direct Session share the stable existing host ABI. Each adapter
// owns its own protocol and transport state.
type hostSession interface {
	Close()
	Feed([]byte) (int, error)
	Drain([]byte) int
	EndInput()
	State() (host.Status, queue.State, error)
	FrameInfo() host.FrameInfo
	CopyFrame([]byte) (host.FrameInfo, error)
	PublishFrame([]byte, int, int) error
	SendInput(desktop.Event) error
	NextInput() (desktop.Event, bool)
	Cursor() (desktop.Cursor, bool)
	Clipboard() (desktop.ClipboardSnapshot, bool)
	PublishCursor([]byte, int, int, int, int, int, int, bool) error
	PublishClipboard(string) error
}

var sessions = map[uint32]hostSession{}
var inputText = map[uint32]string{}

type allocation struct {
	bytes []byte
	pin   runtime.Pinner
}

var buffers = map[uint32]*allocation{}
var next uint32 = 1
var allocated int

const maxAlloc = 80 << 20

func main() {}

//go:wasmexport gd_abi_version
func abi() uint32 { return 1 }

//go:wasmexport gd_alloc
func alloc(n uint32) uint32 {
	if n == 0 || n > maxAlloc || allocated+int(n) > maxAlloc {
		return 0
	}
	b := make([]byte, n)
	p := uint32(uintptr(unsafe.Pointer(&b[0])))
	a := &allocation{bytes: b}
	a.pin.Pin(&b[0])
	buffers[p] = a
	allocated += int(n)
	return p
}

//go:wasmexport gd_free
func free(p uint32) {
	if b, ok := buffers[p]; ok {
		allocated -= len(b.bytes)
		b.pin.Unpin()
		delete(buffers, p)
	}
}
func buf(p, n uint32) []byte {
	a := buffers[p]
	if a == nil {
		return nil
	}
	b := a.bytes
	if uint32(len(b)) < n {
		return nil
	}
	return b[:n]
}
func register(s hostSession, e error) uint32 {
	if e != nil || s == nil {
		return 0
	}
	if len(sessions) >= 8 || next == 0 {
		s.Close()
		return 0
	}
	id := next
	next++
	sessions[id] = s
	runtime.Gosched()
	return id
}

//go:wasmexport gd_client_create
func newClient(capacity, max, allowNone uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || allowNone > 1 || len(sessions) >= 8 {
		return 0
	}
	return register(host.NewClient(int(capacity), int(max), allowNone == 1))
}

//go:wasmexport gd_server_create
func newServer(capacity, max, w, h, allowNone uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || w > 65535 || h > 65535 || allowNone > 1 || len(sessions) >= 8 {
		return 0
	}
	return register(host.NewServer(int(capacity), int(max), int(w), int(h), allowNone == 1))
}

//go:wasmexport gd_close
func closeSession(id uint32) {
	if s := sessions[id]; s != nil {
		s.Close()
		delete(sessions, id)
		delete(inputText, id)
	}
	runtime.Gosched()
}

//go:wasmexport gd_step
func step() { runtime.Gosched() }

//go:wasmexport gd_feed
func feed(id, p, n uint32) int32 {
	s, b := sessions[id], buf(p, n)
	if s == nil || b == nil {
		return -1
	}
	got, e := s.Feed(b)
	runtime.Gosched()
	if e != nil && !errors.Is(e, queue.ErrFull) {
		return -1
	}
	return int32(got)
}

//go:wasmexport gd_drain
func drain(id, p, n uint32) int32 {
	s, b := sessions[id], buf(p, n)
	if s == nil || b == nil {
		return -1
	}
	got := s.Drain(b)
	runtime.Gosched()
	return int32(got)
}

//go:wasmexport gd_status
func status(id uint32) int32 {
	s := sessions[id]
	if s == nil {
		return -1
	}
	st, _, _ := s.State()
	return int32(st)
}

func writeFrameInfo(b []byte, f host.FrameInfo) {
	clear(b)
	binary.LittleEndian.PutUint32(b, uint32(f.Width))
	binary.LittleEndian.PutUint32(b[4:], uint32(f.Height))
	binary.LittleEndian.PutUint32(b[8:], uint32(f.Stride))
	binary.LittleEndian.PutUint64(b[16:], f.Sequence)
}

//go:wasmexport gd_frame_info
func info(id, p uint32) int32 {
	s, b := sessions[id], buf(p, 24)
	if s == nil || b == nil {
		return -1
	}
	writeFrameInfo(b, s.FrameInfo())
	return 0
}

//go:wasmexport gd_frame_copy_snapshot
func copyFrameSnapshot(id, p, n, infoPtr uint32) int32 {
	s, b, m := sessions[id], buf(p, n), buf(infoPtr, 24)
	if s == nil || b == nil || m == nil || p == infoPtr {
		return -1
	}
	f, e := s.CopyFrame(b)
	writeFrameInfo(m, f)
	if e != nil {
		return -2
	}
	return int32(f.Stride * f.Height)
}

//go:wasmexport gd_frame_copy
func copyFrame(id, p, n uint32) int32 {
	s, b := sessions[id], buf(p, n)
	if s == nil || b == nil {
		return -1
	}
	f, e := s.CopyFrame(b)
	if e != nil {
		return -2
	}
	return int32(f.Stride * f.Height)
}

//go:wasmexport gd_publish_frame
func publishFrame(id, p, n, w, h uint32) int32 {
	s, b := sessions[id], buf(p, n)
	if s == nil || b == nil || w > 65535 || h > 65535 {
		return -1
	}
	if e := s.PublishFrame(b, int(w), int(h)); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_send_key
func sendKey(id, sym, down uint32) int32 {
	s := sessions[id]
	if s == nil || down > 1 {
		return -1
	}
	if e := s.SendInput(host.Key(sym, down == 1)); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_send_pointer
func sendPointer(id, x, y, buttons uint32) int32 {
	s := sessions[id]
	if s == nil || x > 65535 || y > 65535 || buttons > 255 {
		return -1
	}
	if e := s.SendInput(host.Pointer(int(x), int(y), uint8(buttons))); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_next_input
func nextInput(id, p uint32) int32 {
	s, b := sessions[id], buf(p, 24)
	if s == nil || b == nil {
		return -1
	}
	e, ok := s.NextInput()
	if !ok {
		return 0
	}
	clear(b)
	binary.LittleEndian.PutUint32(b, uint32(e.Kind))
	binary.LittleEndian.PutUint32(b[4:], e.Keysym)
	if e.Down {
		b[8] = 1
	}
	b[9] = e.Buttons
	binary.LittleEndian.PutUint32(b[12:], uint32(e.Position.X))
	binary.LittleEndian.PutUint32(b[16:], uint32(e.Position.Y))
	inputText[id] = e.Text
	binary.LittleEndian.PutUint32(b[20:], uint32(len(e.Text)))
	return 1
}

//go:wasmexport gd_end_input
func endInput(id uint32) int32 {
	s := sessions[id]
	if s == nil {
		return -1
	}
	s.EndInput()
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_queue_info
func queueInfo(id, p uint32) int32 {
	s, b := sessions[id], buf(p, 16)
	if s == nil || b == nil {
		return -1
	}
	st, q, _ := s.State()
	clear(b)
	binary.LittleEndian.PutUint32(b, uint32(st))
	binary.LittleEndian.PutUint32(b[4:], uint32(q.InputFree))
	binary.LittleEndian.PutUint32(b[8:], uint32(q.OutputReady))
	if q.InputEnded {
		b[12] = 1
	}
	if q.Closed {
		b[13] = 1
	}
	return 0
}

//go:wasmexport gd_last_error
func lastError(id, p, n uint32) int32 {
	s, b := sessions[id], buf(p, n)
	if s == nil || b == nil {
		return -1
	}
	_, _, e := s.State()
	if e == nil {
		return 0
	}
	v := e.Error()
	if len(v) > len(b) {
		return -2
	}
	return int32(copy(b, v))
}

//go:wasmexport gd_send_clipboard
func sendClipboard(id, p, n uint32) int32 {
	s, b := sessions[id], buf(p, n)
	if s == nil || b == nil || n > 1<<20 {
		return -1
	}
	if e := s.SendInput(desktop.Event{Kind: desktop.Clipboard, Text: string(b)}); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_input_text_copy
func inputTextCopy(id, p, n uint32) int32 {
	b := buf(p, n)
	if sessions[id] == nil || b == nil {
		return -1
	}
	v := inputText[id]
	if len(v) > len(b) {
		return -2
	}
	return int32(copy(b, v))
}
