//go:build darwin && !ios

package darwin

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/backend/internal/clipboard"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/go-macos/objc"
)

type macClipboard struct {
	store    *clipboard.Store
	mu       sync.Mutex
	last     int64
	observed bool
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
}

func clipboardAvailable() bool {
	return objc.Load(objc.Foundation, objc.AppKit) == nil && objc.ClassID("NSPasteboard") != 0
}

func newMacClipboard() (*macClipboard, error) {
	if !clipboardAvailable() {
		return nil, desktop.ErrUnsupportedClipboard
	}
	b := &macClipboard{store: clipboard.NewStore(), stop: make(chan struct{}), done: make(chan struct{})}
	if e := b.refresh(); e != nil && e != desktop.ErrInvalidClipboard {
		return nil, e
	}
	go func() {
		defer close(b.done)
		// NSPasteboard has no supported general-pasteboard change notification.
		// Poll only its changeCount, never copy unchanged pasteboard bytes.
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-b.stop:
				return
			case <-ticker.C:
				_ = b.refresh()
			}
		}
	}()
	return b, nil
}

func generalPasteboard() objc.ID {
	return objc.ClassID("NSPasteboard").Send(objc.Sel("generalPasteboard"))
}
func clipboardData(pb objc.ID, typeName string, limit int) ([]byte, error) {
	d := pb.Send(objc.Sel("dataForType:"), objc.NSString(typeName))
	if d == 0 {
		return nil, nil
	}
	n := objc.Msg0(d, objc.Sel("length"))
	if n > uintptr(limit) {
		return nil, desktop.ErrInvalidClipboard
	}
	buf := make([]byte, int(n))
	if n != 0 {
		objc.Msg2(d, objc.Sel("getBytes:length:"), uintptr(unsafe.Pointer(&buf[0])), n)
		runtime.KeepAlive(buf)
	}
	return buf, nil
}
func (b *macClipboard) refresh() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-b.stop:
		return desktop.ErrUnsupportedClipboard
	default:
	}
	var err error
	objc.AutoreleasePool(func() {
		pb := generalPasteboard()
		if pb == 0 {
			err = desktop.ErrUnsupportedClipboard
			return
		}
		count := int64(objc.Msg0(pb, objc.Sel("changeCount")))
		if b.observed && count == b.last {
			return
		}
		text, e := clipboardData(pb, "public.utf8-plain-text", desktop.MaxClipboardBytes)
		if e != nil {
			text = nil
		} else if text == nil {
			str := pb.Send(objc.Sel("stringForType:"), objc.NSString("public.utf8-plain-text"))
			if str != 0 && objc.Msg1(str, objc.Sel("lengthOfBytesUsingEncoding:"), 4) <= desktop.MaxClipboardBytes {
				text = []byte(objc.GoString(str))
			}
		}
		if (desktop.ClipboardContent{Text: string(text)}).Validate() != nil {
			text = nil
		}
		pngData, e := clipboardData(pb, "public.png", desktop.MaxClipboardBytes-len(text))
		if e != nil || (desktop.ClipboardContent{Text: string(text), PNG: pngData}).Validate() != nil {
			pngData = nil
		}
		// Invalid/unavailable PNG must not suppress valid text or TIFF, nor
		// leave a stale snapshot of previous ownership in the SDK mailbox.
		if len(pngData) == 0 {
			raw, e := clipboardData(pb, "public.tiff", desktop.MaxClipboardBytes)
			if e == nil && len(raw) > 0 {
				pngData, e = clipboardTIFFToPNG(raw, desktop.MaxClipboardBytes-len(text))
			}
			if e != nil || (desktop.ClipboardContent{Text: string(text), PNG: pngData}).Validate() != nil {
				pngData = nil
			}
		}
		// Do not publish mismatched formats if another application copied
		// content halfway through the read.
		if int64(objc.Msg0(pb, objc.Sel("changeCount"))) != count {
			return
		}
		err = b.store.Publish(desktop.ClipboardContent{Text: string(text), PNG: pngData})
		if err == desktop.ErrInvalidClipboard {
			_ = b.store.Publish(desktop.ClipboardContent{})
		}
		b.last = count
		b.observed = true
	})
	return err
}
func (b *macClipboard) set(ctx context.Context, c desktop.ClipboardContent) error {
	if b == nil {
		return desktop.ErrUnsupportedClipboard
	}
	if err := c.Validate(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-b.stop:
		return desktop.ErrUnsupportedClipboard
	default:
	}
	var err error
	objc.AutoreleasePool(func() {
		pb := generalPasteboard()
		if pb == 0 {
			err = desktop.ErrUnsupportedClipboard
			return
		}
		item := objc.ClassID("NSPasteboardItem").Send(objc.Sel("alloc")).Send(objc.Sel("init"))
		if item == 0 {
			err = fmt.Errorf("darwin: pasteboard item allocation failed")
			return
		}
		defer item.Send(objc.Sel("release"))
		add := func(data []byte, format string) bool {
			var ptr unsafe.Pointer
			if len(data) > 0 {
				ptr = unsafe.Pointer(&data[0])
			}
			d := objc.ClassID("NSData").Send(objc.Sel("dataWithBytes:length:"), ptr, uintptr(len(data)))
			runtime.KeepAlive(data)
			return d != 0 && item.Send(objc.Sel("setData:forType:"), d, objc.NSString(format)) != 0
		}
		if !add([]byte(c.Text), "public.utf8-plain-text") || len(c.PNG) > 0 && !add(c.PNG, "public.png") {
			err = fmt.Errorf("darwin: pasteboard item rejected format")
			return
		}
		// Offer traditional AppKit TIFF as a bounded optional alternative.
		// PNG remains authoritative; failure to generate the alternative
		// must not reject the valid interoperable PNG representation.
		if len(c.PNG) > 0 {
			if raw, e := clipboardPNGToTIFF(c.PNG, desktop.MaxClipboardBytes); e == nil {
				_ = add(raw, "public.tiff")
			}
		}
		items := objc.ClassID("NSArray").Send(objc.Sel("arrayWithObject:"), item)
		if items == 0 {
			err = fmt.Errorf("darwin: pasteboard item array failed")
			return
		}
		if err = ctx.Err(); err != nil {
			return
		}
		pb.Send(objc.Sel("clearContents"))
		if pb.Send(objc.Sel("writeObjects:"), items) == 0 {
			err = fmt.Errorf("darwin: pasteboard write rejected")
			return
		}
		// Observe the actual pasteboard on the next clock; do not announce
		// a potentially raced value as verified.
		b.observed = false
	})
	return err
}
func (b *macClipboard) close() {
	if b == nil {
		return
	}
	b.once.Do(func() { close(b.stop); <-b.done; b.mu.Lock(); b.store.Fail(nil); b.mu.Unlock() })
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
