//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"runtime"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
)

type winClipValue struct {
	id   uintptr
	data []byte
}
type winClipFixture struct {
	w, png       uintptr
	user, kernel *syscall.LazyDLL
}

func (c *winClipFixture) u(name string) *syscall.LazyProc { return c.user.NewProc(name) }
func (c *winClipFixture) k(name string) *syscall.LazyProc { return c.kernel.NewProc(name) }
func newWinClipFixture() (*winClipFixture, error) {
	c := &winClipFixture{user: syscall.NewLazyDLL("user32.dll"), kernel: syscall.NewLazyDLL("kernel32.dll")}
	class, _ := syscall.UTF16PtrFromString("STATIC")
	name, _ := syscall.UTF16PtrFromString("go-desktop selftest clipboard")
	c.w, _, _ = c.u("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0)
	if c.w == 0 {
		return nil, errors.New("clipboard diagnostic window unavailable")
	}
	p, _ := syscall.UTF16PtrFromString("PNG")
	c.png, _, _ = c.u("RegisterClipboardFormatW").Call(uintptr(unsafe.Pointer(p)))
	if c.png == 0 {
		c.close()
		return nil, errors.New("PNG clipboard registration unavailable")
	}
	return c, nil
}
func (c *winClipFixture) close() { c.u("DestroyWindow").Call(c.w) }
func (c *winClipFixture) open(ctx context.Context) error {
	for i := 0; i < 12; i++ {
		if e := ctx.Err(); e != nil {
			return e
		}
		if ok, _, _ := c.u("OpenClipboard").Call(c.w); ok != 0 {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return errors.New("clipboard busy")
}
func (c *winClipFixture) sequence() uintptr {
	v, _, _ := c.u("GetClipboardSequenceNumber").Call()
	return v
}
func (c *winClipFixture) readGlobal(id uintptr, limit int) ([]byte, error) {
	h, _, _ := c.u("GetClipboardData").Call(id)
	if h == 0 {
		return nil, errors.New("clipboard format unavailable")
	}
	n, _, _ := c.k("GlobalSize").Call(h)
	if n == 0 || n > uintptr(limit) {
		return nil, errors.New("clipboard format exceeds safe backup")
	}
	p, _, _ := c.k("GlobalLock").Call(h)
	if p == 0 {
		return nil, errors.New("clipboard data unavailable")
	}
	defer c.k("GlobalUnlock").Call(h)
	b := make([]byte, int(n))
	c.k("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&b[0])), p, n)
	runtime.KeepAlive(b)
	return b, nil
}
func (c *winClipFixture) backup(ctx context.Context) ([]winClipValue, uintptr, error) {
	if e := c.open(ctx); e != nil {
		return nil, 0, e
	}
	defer c.u("CloseClipboard").Call()
	seq := c.sequence()
	var values []winClipValue
	limit := desktop.MaxClipboardBytes
	for prev := uintptr(0); ; {
		id, _, _ := c.u("EnumClipboardFormats").Call(prev)
		if id == 0 {
			break
		}
		prev = id
		if len(values) >= 16 {
			return nil, 0, errors.New("too many clipboard formats")
		}
		// Only exact HGLOBAL data formats can be safely restored. In particular
		// files, private formats, GDI bitmaps and delayed media are not overwritten.
		if id != c.png && id != 1 && id != 7 && id != 8 && id != 13 && id != 16 && id != 17 {
			return nil, 0, errors.New("clipboard contains unsupported native format")
		}
		data, e := c.readGlobal(id, limit)
		if e != nil {
			return nil, 0, e
		}
		limit -= len(data)
		values = append(values, winClipValue{id, data})
	}
	return values, seq, nil
}
func (c *winClipFixture) write(ctx context.Context, values []winClipValue, expect uintptr) (uintptr, error) {
	handles := make([]uintptr, len(values))
	defer func() {
		for _, h := range handles {
			if h != 0 {
				c.k("GlobalFree").Call(h)
			}
		}
	}()
	for i, v := range values {
		if len(v.data) == 0 {
			return 0, errors.New("empty native representation")
		}
		h, _, _ := c.k("GlobalAlloc").Call(0x42, uintptr(len(v.data)))
		if h == 0 {
			return 0, errors.New("clipboard allocation")
		}
		handles[i] = h
		p, _, _ := c.k("GlobalLock").Call(h)
		if p == 0 {
			return 0, errors.New("clipboard lock")
		}
		c.k("RtlMoveMemory").Call(p, uintptr(unsafe.Pointer(&v.data[0])), uintptr(len(v.data)))
		runtime.KeepAlive(v.data)
		c.k("GlobalUnlock").Call(h)
	}
	if e := c.open(ctx); e != nil {
		return 0, e
	}
	defer c.u("CloseClipboard").Call()
	if c.sequence() != expect {
		return 0, errors.New("clipboard changed; preserving new contents")
	}
	if ok, _, _ := c.u("EmptyClipboard").Call(); ok == 0 {
		return 0, errors.New("clipboard clear failed")
	}
	for i, v := range values {
		if ok, _, _ := c.u("SetClipboardData").Call(v.id, handles[i]); ok == 0 {
			return c.sequence(), errors.New("clipboard write failed")
		}
		handles[i] = 0
	}
	return c.sequence(), nil
}
func (c *winClipFixture) check(ctx context.Context, want desktop.ClipboardContent) (uintptr, error) {
	if e := c.open(ctx); e != nil {
		return 0, e
	}
	defer c.u("CloseClipboard").Call()
	text, e := c.readGlobal(13, 1024)
	if e != nil {
		return 0, e
	}
	png, e := c.readGlobal(c.png, desktop.MaxClipboardBytes)
	if e != nil {
		return 0, e
	}
	var u []uint16
	for i := 0; i+2 <= len(text); i += 2 {
		v := binary.LittleEndian.Uint16(text[i:])
		if v == 0 {
			break
		}
		u = append(u, v)
	}
	if string(utf16.Decode(u)) != want.Text || len(png) < len(want.PNG) || !bytes.Equal(png[:len(want.PNG)], want.PNG) {
		return 0, errors.New("native fixture mismatch")
	}
	return c.sequence(), nil
}
func autoClipboard(ctx context.Context, d desktop.Desktop, r *report) (ret error) {
	src, ok := d.(desktop.ClipboardSource)
	sink, sok := d.(desktop.ClipboardSink)
	if !ok || !sok {
		r.Clipboard = "unsupported"
		return nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, e := newWinClipFixture()
	if e != nil {
		r.Clipboard = "skipped: " + e.Error()
		return nil
	}
	defer c.close()
	old, seq, e := c.backup(ctx)
	if e != nil {
		r.Clipboard = "skipped: " + e.Error()
		return nil
	}
	a, b := clipboardFixture(1), clipboardFixture(2)
	u := utf16.Encode([]rune(a.Text))
	u = append(u, 0)
	var raw []byte
	for _, v := range u {
		raw = binary.LittleEndian.AppendUint16(raw, v)
	}
	current, e := c.write(ctx, []winClipValue{{13, raw}, {c.png, a.PNG}}, seq)
	if e != nil {
		r.Clipboard = "skipped: " + e.Error()
		if current != 0 {
			_, _ = c.write(ctx, old, current)
		}
		return nil
	}
	defer func() {
		rc, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, e := c.write(rc, old, current); e != nil {
			r.Clipboard += "; newer clipboard preserved or restore failed"
			ret = errors.Join(ret, e)
		} else {
			r.Clipboard += "; original formats restored"
		}
	}()
	if e = waitClipboard(ctx, src, a); e != nil {
		r.Clipboard = "FAIL native event/read"
		return e
	}
	if c.sequence() != current {
		r.Clipboard = "skipped: clipboard changed by another application"
		return nil
	}
	if e = sink.SetClipboard(ctx, b); e != nil {
		r.Clipboard = "FAIL SDK write"
		return e
	}
	q, e := c.check(ctx, b)
	if e != nil {
		r.Clipboard = "FAIL independent OS read"
		return e
	}
	current = q
	r.Clipboard = "PASS independent Windows clipboard→SDK event→SDK write→OS exact Unicode and PNG"
	return nil
}
