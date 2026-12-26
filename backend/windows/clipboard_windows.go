//go:build windows

package windows

import (
	"context"
	"encoding/binary"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/VaalaCat/go-desktop/backend/internal/clipboard"
	"github.com/VaalaCat/go-desktop/desktop"
)

var (
	clipUser32          = syscall.NewLazyDLL("user32.dll")
	clipKernel32        = syscall.NewLazyDLL("kernel32.dll")
	clipCreateWindow    = clipUser32.NewProc("CreateWindowExW")
	clipDestroyWindow   = clipUser32.NewProc("DestroyWindow")
	clipAddListener     = clipUser32.NewProc("AddClipboardFormatListener")
	clipRemoveListener  = clipUser32.NewProc("RemoveClipboardFormatListener")
	clipRegisterFormat  = clipUser32.NewProc("RegisterClipboardFormatW")
	clipGetMessage      = clipUser32.NewProc("GetMessageW")
	clipPostMessage     = clipUser32.NewProc("PostMessageW")
	clipDispatchMessage = clipUser32.NewProc("DispatchMessageW")
	clipOpen            = clipUser32.NewProc("OpenClipboard")
	clipClose           = clipUser32.NewProc("CloseClipboard")
	clipEmpty           = clipUser32.NewProc("EmptyClipboard")
	clipGetData         = clipUser32.NewProc("GetClipboardData")
	clipSetData         = clipUser32.NewProc("SetClipboardData")
	clipHasFormat       = clipUser32.NewProc("IsClipboardFormatAvailable")
	clipSetTimer        = clipUser32.NewProc("SetTimer")
	clipKillTimer       = clipUser32.NewProc("KillTimer")
	clipSequence        = clipUser32.NewProc("GetClipboardSequenceNumber")
	clipGlobalAlloc     = clipKernel32.NewProc("GlobalAlloc")
	clipGlobalFree      = clipKernel32.NewProc("GlobalFree")
	clipGlobalLock      = clipKernel32.NewProc("GlobalLock")
	clipGlobalUnlock    = clipKernel32.NewProc("GlobalUnlock")
	clipGlobalSize      = clipKernel32.NewProc("GlobalSize")
	clipMoveMemory      = clipKernel32.NewProc("RtlMoveMemory")
)

const (
	winClipboardText       = 13     // CF_UNICODETEXT
	winClipboardUpdate     = 0x031d // WM_CLIPBOARDUPDATE
	winClipboardCommandMsg = 0x8001
	winClipboardStop       = 0x8002
	winClipboardGMEM       = 0x0042 // GMEM_MOVEABLE | GMEM_ZEROINIT
)

type clipboardMsg struct {
	HWND           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}
type winClipboard struct {
	store     *clipboard.Store
	window    uintptr // written before ready channel, then immutable
	pngFormat uintptr
	commands  chan winClipboardCommand
	done      chan struct{}
	once      sync.Once
}
type winClipboardCommand struct {
	ctx     context.Context
	content desktop.ClipboardContent
	done    chan error
}

func clipboardAvailable() bool {
	return clipAddListener.Find() == nil && clipRemoveListener.Find() == nil
}
func newWinClipboard() (*winClipboard, error) {
	if !clipboardAvailable() {
		return nil, desktop.ErrUnsupportedClipboard
	}
	b := &winClipboard{store: clipboard.NewStore(), commands: make(chan winClipboardCommand, 8), done: make(chan struct{})}
	ready := make(chan error, 1)
	go b.run(ready)
	if e := <-ready; e != nil {
		<-b.done
		return nil, e
	}
	return b, nil
}
func (b *winClipboard) run(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(b.done)
	defer b.store.Fail(nil)
	class, _ := syscall.UTF16PtrFromString("STATIC")
	n, _ := syscall.UTF16PtrFromString("GoDesktopClipboard")
	w, _, e := clipCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(n)), 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0)
	if w == 0 {
		ready <- fmt.Errorf("windows: clipboard window: %w", e)
		return
	}
	defer clipDestroyWindow.Call(w)
	b.window = w
	pngName, _ := syscall.UTF16PtrFromString("PNG")
	format, _, e := clipRegisterFormat.Call(uintptr(unsafe.Pointer(pngName)))
	if format == 0 {
		ready <- fmt.Errorf("windows: register PNG clipboard format: %w", e)
		return
	}
	b.pngFormat = format
	if ok, _, e := clipAddListener.Call(w); ok == 0 {
		ready <- fmt.Errorf("windows: clipboard listener: %w", e)
		return
	}
	defer clipRemoveListener.Call(w)
	if err := b.refresh(); err != nil {
		clipSetTimer.Call(w, 1, 250, 0)
	}
	ready <- nil
	for {
		var msg clipboardMsg
		r, _, _ := clipGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		switch msg.Message {
		case winClipboardStop:
			return
		case winClipboardUpdate, 0x0113: // WM_TIMER: retry one missed busy notification
			if err := b.refresh(); err != nil {
				clipSetTimer.Call(w, 1, 250, 0)
			} else {
				clipKillTimer.Call(w, 1)
			}
		case winClipboardCommandMsg:
			draining := true
			for draining {
				select {
				case cmd := <-b.commands:
					if e := cmd.ctx.Err(); e != nil {
						cmd.done <- e
						break
					}
					err := b.write(cmd.ctx, cmd.content)
					if refreshErr := b.refresh(); refreshErr != nil {
						clipSetTimer.Call(w, 1, 250, 0)
					}
					cmd.done <- err
				default:
					draining = false
				}
			}
		default:
			clipDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}
func (b *winClipboard) open(ctx context.Context) error {
	for i := 0; i < 8; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ok, _, _ := clipOpen.Call(b.window); ok != 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return fmt.Errorf("windows: clipboard busy")
}
func readGlobal(format uintptr, maxBytes int) ([]byte, error) {
	if has, _, _ := clipHasFormat.Call(format); has == 0 {
		return nil, nil
	}
	h, _, e := clipGetData.Call(format)
	if h == 0 {
		return nil, fmt.Errorf("windows: clipboard get data: %w", e)
	}
	n, _, _ := clipGlobalSize.Call(h)
	if n > uintptr(maxBytes) || n == 0 {
		return nil, desktop.ErrInvalidClipboard
	}
	p, _, e := clipGlobalLock.Call(h)
	if p == 0 {
		return nil, fmt.Errorf("windows: clipboard lock: %w", e)
	}
	defer clipGlobalUnlock.Call(h)
	buf := make([]byte, int(n))
	clipMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), p, n)
	runtime.KeepAlive(buf)
	return buf, nil
}
func (b *winClipboard) refresh() error {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if e := b.open(ctx); e != nil {
		return e
	}
	defer clipClose.Call()
	raw, e := readGlobal(winClipboardText, (desktop.MaxClipboardBytes+1)*2)
	text := ""
	if e == nil && len(raw)%2 == 0 {
		u := make([]uint16, 0, len(raw)/2)
		for i := 0; i < len(raw); i += 2 {
			v := binary.LittleEndian.Uint16(raw[i:])
			if v == 0 {
				break
			}
			u = append(u, v)
		}
		text = string(utf16.Decode(u))
		if len(text) > desktop.MaxClipboardBytes {
			text = ""
		}
	}
	data, e := readGlobal(b.pngFormat, desktop.MaxClipboardBytes-len(text))
	if e == nil && len(data) > 0 {
		data, e = trimPNG(data)
	}
	if e != nil || (desktop.ClipboardContent{PNG: data}).Validate() != nil {
		data = nil
	}
	if len(data) == 0 {
		for _, format := range []uintptr{17, 8} {
			dib, err := readGlobal(format, desktop.MaxClipboardImagePixels*4+1024)
			if err != nil || len(dib) == 0 {
				continue
			}
			data, err = clipboard.DIBToPNG(dib, desktop.MaxClipboardBytes-len(text))
			if err == nil && (desktop.ClipboardContent{Text: text, PNG: data}).Validate() == nil {
				break
			}
			data = nil
		}
	}

	return b.store.Publish(desktop.ClipboardContent{Text: text, PNG: data})
}

func allocateGlobal(data []byte) (uintptr, error) {
	h, _, e := clipGlobalAlloc.Call(winClipboardGMEM, uintptr(len(data)))
	if h == 0 {
		return 0, fmt.Errorf("windows: clipboard alloc: %w", e)
	}
	p, _, e := clipGlobalLock.Call(h)
	if p == 0 {
		clipGlobalFree.Call(h)
		return 0, fmt.Errorf("windows: clipboard lock: %w", e)
	}
	clipMoveMemory.Call(p, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	runtime.KeepAlive(data)
	clipGlobalUnlock.Call(h)
	return h, nil
}
func (b *winClipboard) write(ctx context.Context, c desktop.ClipboardContent) error {
	u, e := syscall.UTF16FromString(c.Text)
	if e != nil {
		return desktop.ErrInvalidClipboard
	}
	raw := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(raw[i*2:], v)
	}
	h, e := allocateGlobal(raw)
	if e != nil {
		return e
	}
	defer func() {
		if h != 0 {
			clipGlobalFree.Call(h)
		}
	}()
	var image, dibHandle uintptr
	if len(c.PNG) > 0 {
		dib, e := clipboard.PNGToDIBV5(c.PNG)
		if e != nil {
			return e
		}
		dibHandle, e = allocateGlobal(dib)
		if e != nil {
			return e
		}
		defer func() {
			if dibHandle != 0 {
				clipGlobalFree.Call(dibHandle)
			}
		}()
		image, e = allocateGlobal(c.PNG)
		if e != nil {
			return e
		}
		defer func() {
			if image != 0 {
				clipGlobalFree.Call(image)
			}
		}()
	}
	if e = b.open(ctx); e != nil {
		return e
	}
	defer clipClose.Call()
	if err := ctx.Err(); err != nil {
		return err
	}
	if ok, _, e := clipEmpty.Call(); ok == 0 {
		return fmt.Errorf("windows: clipboard clear: %w", e)
	}
	if ok, _, e := clipSetData.Call(winClipboardText, h); ok == 0 {
		return fmt.Errorf("windows: clipboard text write: %w", e)
	}
	h = 0 // Clipboard owner now owns global memory.
	if image != 0 {
		if ok, _, e := clipSetData.Call(b.pngFormat, image); ok == 0 {
			return fmt.Errorf("windows: clipboard PNG write: %w", e)
		}
		image = 0
	}
	if dibHandle != 0 {
		if ok, _, e := clipSetData.Call(17, dibHandle); ok == 0 {
			return fmt.Errorf("windows: clipboard DIBV5 write: %w", e)
		}
		dibHandle = 0
	}
	// WM_CLIPBOARDUPDATE will publish the observed native state.
	return nil
}
func (b *winClipboard) set(ctx context.Context, c desktop.ClipboardContent) error {
	if b == nil {
		return desktop.ErrUnsupportedClipboard
	}
	if e := c.Validate(); e != nil {
		return e
	}
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := winClipboardCommand{inner, c.Clone(), make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return desktop.ErrUnsupportedClipboard
	case b.commands <- cmd:
	}
	if ok, _, e := clipPostMessage.Call(b.window, winClipboardCommandMsg, 0, 0); ok == 0 {
		return fmt.Errorf("windows: clipboard command: %w", e)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return desktop.ErrUnsupportedClipboard
	case e := <-cmd.done:
		return e
	}
}
func (b *winClipboard) close() {
	if b == nil {
		return
	}
	b.once.Do(func() { clipPostMessage.Call(b.window, winClipboardStop, 0, 0); <-b.done })
}
func (d *captured) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if d.clipboard == nil {
		return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
	}
	return d.clipboard.store.Snapshot(ctx)
}
func (d *captured) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	return d.clipboard.set(ctx, c)
}
