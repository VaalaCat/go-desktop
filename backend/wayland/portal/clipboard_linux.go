//go:build linux && !android

package portal

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/backend/internal/clipboard"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

const ifaceClipboard = busName + ".Clipboard"
const mimeUTF8 = "text/plain;charset=utf-8"
const mimePlain = "text/plain"
const mimePNG = "image/png"

type clipboardAPI interface {
	set(context.Context, []string) error
	read(context.Context, string) (int, error)
	write(context.Context, uint32) (int, error)
	done(context.Context, uint32, bool) error
}
type dbusClipboard struct{ s *session }

func (d dbusClipboard) set(ctx context.Context, mimes []string) error {
	return d.s.bus.CallWithContext(ctx, ifaceClipboard+".SetSelection", 0, d.s.handle, map[string]dbus.Variant{"mime_types": dbus.MakeVariant(mimes)}).Err
}
func (d dbusClipboard) read(ctx context.Context, mime string) (int, error) {
	return d.s.callFD(ctx, ifaceClipboard+".SelectionRead", d.s.handle, mime)
}
func (d dbusClipboard) write(ctx context.Context, serial uint32) (int, error) {
	return d.s.callFD(ctx, ifaceClipboard+".SelectionWrite", d.s.handle, serial)
}
func (d dbusClipboard) done(ctx context.Context, serial uint32, ok bool) error {
	return d.s.bus.CallWithContext(ctx, ifaceClipboard+".SelectionWriteDone", 0, d.s.handle, serial, ok).Err
}

// Clipboard extends only a user-consented RemoteDesktop session. Files,
// uri lists and arbitrary MIME types are deliberately not requested.
type clipboardBackend struct {
	api                     clipboardAPI
	handle                  dbus.ObjectPath
	store                   *clipboard.Store
	ctx                     context.Context
	cancel                  context.CancelFunc
	once                    sync.Once
	wg                      sync.WaitGroup
	setMu                   sync.Mutex
	mu                      sync.Mutex
	offered                 desktop.ClipboardContent
	hasOffer                bool
	offerValid, setInFlight bool
	offerID                 uint64
	ownerID                 uint64
	pending                 *ownerNotice
	cancelRead              context.CancelFunc
	notify                  chan struct{}
	requests                chan writeRequest
	serials                 map[uint32]bool
}
type ownerNotice struct {
	revision uint64
	mimes    []string
}
type writeRequest struct {
	serial  uint32
	mime    string
	content desktop.ClipboardContent
	ok      bool
}

func newClipboardAPI(api clipboardAPI, handle dbus.ObjectPath) *clipboardBackend {
	ctx, cancel := context.WithCancel(context.Background())
	b := &clipboardBackend{api: api, handle: handle, store: clipboard.NewStore(), ctx: ctx, cancel: cancel, notify: make(chan struct{}, 1), requests: make(chan writeRequest, 16), serials: make(map[uint32]bool)}
	b.wg.Add(3)
	go b.ownerLoop()
	for range 2 {
		go b.writeLoop()
	}
	return b
}
func newClipboard(s *session) *clipboardBackend {
	if !s.clipboardGranted {
		return nil
	}
	b := newClipboardAPI(dbusClipboard{s}, s.handle)
	for _, sig := range s.pendingClipboard {
		b.signal(sig)
	}
	s.pendingClipboard = nil
	return b
}
func (b *clipboardBackend) close() {
	if b == nil {
		return
	}
	b.once.Do(func() {
		b.cancel()
		b.store.Fail(desktop.ErrUnsupportedClipboard)
		b.setMu.Lock()
		b.setMu.Unlock() // wait in-flight SetSelection
		b.wg.Wait()
		b.mu.Lock()
		b.pending = nil
		b.offered = desktop.ClipboardContent{}
		b.hasOffer = false
		b.mu.Unlock()
	})
}
func (b *clipboardBackend) snapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if b == nil {
		return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
	}
	return b.store.Snapshot(ctx)
}
func (b *clipboardBackend) cancelOwnerLocked() {
	b.ownerID++
	b.pending = nil
	if b.cancelRead != nil {
		b.cancelRead()
		b.cancelRead = nil
	}
}
func (b *clipboardBackend) set(ctx context.Context, c desktop.ClipboardContent) error {
	if b == nil {
		return desktop.ErrUnsupportedClipboard
	}
	if e := c.Validate(); e != nil {
		return e
	}
	b.setMu.Lock()
	defer b.setMu.Unlock()
	if e := b.ctx.Err(); e != nil {
		return desktop.ErrUnsupportedClipboard
	}
	bounded, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	stop := context.AfterFunc(b.ctx, cancel)
	defer stop()
	c = c.Clone()
	mimes := make([]string, 0, 3)
	if c.Text != "" || len(c.PNG) == 0 {
		mimes = append(mimes, mimeUTF8, mimePlain)
	}
	if len(c.PNG) > 0 {
		mimes = append(mimes, mimePNG)
	}
	b.mu.Lock()
	b.cancelOwnerLocked()
	b.offerID++
	id := b.offerID
	b.offered = c
	b.hasOffer = true
	b.offerValid = true
	b.setInFlight = true
	b.mu.Unlock()
	// Install immutable bytes before invoking SetSelection: a compositor may
	// immediately issue SelectionTransfer before the method reply arrives.
	e := b.api.set(bounded, mimes)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setInFlight = false
	if e != nil {
		if b.offerID == id {
			b.hasOffer = false
			b.offerValid = false
			b.offered = desktop.ClipboardContent{}
		}
		return e
	}
	// An intervening owner change supersedes our write; do not echo stale data.
	if b.hasOffer && b.offerID == id {
		return b.store.Publish(c)
	}
	return nil
}
func (b *clipboardBackend) signal(sig *dbus.Signal) {
	if b == nil || sig == nil || b.ctx.Err() != nil || len(sig.Body) == 0 {
		return
	}
	handle, ok := sig.Body[0].(dbus.ObjectPath)
	if !ok || handle != b.handle {
		return
	}
	switch sig.Name {
	case ifaceClipboard + ".SelectionOwnerChanged":
		if len(sig.Body) != 2 {
			return
		}
		props, ok := sig.Body[1].(map[string]dbus.Variant)
		if !ok {
			return
		}
		self, _ := props["session_is_owner"].Value().(bool)
		mimes, _ := props["mime_types"].Value().([]string)
		// Only copy the two supported formats; do not retain arbitrary MIME lists.
		text, png := chooseMIMEs(mimes)
		b.mu.Lock()
		b.cancelOwnerLocked()
		if self {
			if b.offerValid {
				b.hasOffer = true
				_ = b.store.Publish(b.offered)
			}
			b.mu.Unlock()
			return
		}
		// External owner signals can race SetSelection's reply. Keep the last
		// immutable offer until its replacement arrives; a subsequent self
		// notification confirms ownership without echo-reading our own data.
		b.hasOffer = false
		b.pending = &ownerNotice{revision: b.ownerID, mimes: []string{text, png}}
		b.mu.Unlock()
		select {
		case b.notify <- struct{}{}:
		default:
		}
	case ifaceClipboard + ".SelectionTransfer":
		if len(sig.Body) != 3 {
			return
		}
		mime, ok := sig.Body[1].(string)
		if !ok {
			return
		}
		serial, ok := sig.Body[2].(uint32)
		if !ok {
			return
		}
		b.mu.Lock()
		if b.serials[serial] {
			b.mu.Unlock()
			return
		}
		req := writeRequest{serial: serial, mime: mime, content: b.offered, ok: b.offerValid && (b.hasOffer || b.setInFlight)}
		b.serials[serial] = true
		b.mu.Unlock()
		select {
		case b.requests <- req:
		default:
			// Bound queue memory; explicitly reject a request we cannot service.
			b.ack(serial, false)
		}
	}
}
func chooseMIMEs(mimes []string) (text, png string) {
	// Offer exact advertised MIME on read. UTF-8 MIME is preferred over
	// text/plain; other text charsets, URLs and file portal MIME are excluded.
	for _, m := range mimes {
		switch {
		case strings.EqualFold(m, mimeUTF8):
			text = m
		case text == "" && strings.EqualFold(m, mimePlain):
			text = m
		case text == "" && m == "UTF8_STRING":
			text = m
		case strings.EqualFold(m, mimePNG):
			png = m
		}
	}
	return
}
func (b *clipboardBackend) ownerLoop() {
	defer b.wg.Done()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-b.notify:
		}
		b.mu.Lock()
		notice := b.pending
		b.pending = nil
		if notice == nil {
			b.mu.Unlock()
			continue
		}
		ctx, cancel := context.WithTimeout(b.ctx, 4*time.Second)
		b.cancelRead = cancel
		b.mu.Unlock()
		c, e := b.readSelection(ctx, notice.mimes)
		cancel()
		b.mu.Lock()
		if notice.revision == b.ownerID {
			b.cancelRead = nil
			if e == nil && b.ctx.Err() == nil {
				_ = b.store.Publish(c)
			}
		}
		b.mu.Unlock()
	}
}
func (b *clipboardBackend) readSelection(ctx context.Context, mimes []string) (desktop.ClipboardContent, error) {
	var c desktop.ClipboardContent
	for i, m := range mimes {
		if m == "" {
			continue
		}
		fd, e := b.api.read(ctx, m)
		if e != nil {
			return desktop.ClipboardContent{}, e
		}
		data, e := readClipboardFD(ctx, fd, desktop.MaxClipboardBytes-len(c.Text)-len(c.PNG))
		if e != nil {
			return desktop.ClipboardContent{}, e
		}
		if i == 0 {
			c.Text = string(data)
		} else {
			c.PNG = data
		}
	}
	if e := c.Validate(); e != nil {
		return desktop.ClipboardContent{}, e
	}
	return c, nil
}
func (b *clipboardBackend) writeLoop() {
	defer b.wg.Done()
	for {
		select {
		case <-b.ctx.Done():
			return
		case req := <-b.requests:
			func() {
				success := false
				defer func() { b.ack(req.serial, success) }()
				if !req.ok || b.ctx.Err() != nil {
					return
				}
				var text string
				var data []byte
				switch {
				case strings.EqualFold(req.mime, mimeUTF8) || strings.EqualFold(req.mime, mimePlain):
					if req.content.Text == "" && len(req.content.PNG) > 0 {
						return
					}
					text = req.content.Text
				case strings.EqualFold(req.mime, mimePNG):
					if len(req.content.PNG) == 0 {
						return
					}
					data = req.content.PNG
				default:
					return
				}
				if data == nil {
					data = []byte(text)
				}
				ctx, cancel := context.WithTimeout(b.ctx, 4*time.Second)
				defer cancel()
				fd, e := b.api.write(ctx, req.serial)
				if e != nil {
					return
				}
				success = writeClipboardFD(ctx, fd, data) == nil
			}()
		}
	}
}
func (b *clipboardBackend) ack(serial uint32, success bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = b.api.done(ctx, serial, success)
	b.mu.Lock()
	delete(b.serials, serial)
	b.mu.Unlock()
}
func waitClipboardFD(ctx context.Context, fd int, events int16) error {
	fds := []unix.PollFd{{Fd: int32(fd), Events: events}}
	for {
		if e := ctx.Err(); e != nil {
			return e
		}
		n, e := unix.Poll(fds, 50)
		if e == unix.EINTR {
			continue
		}
		if e != nil {
			return e
		}
		if n == 0 {
			continue
		}
		revents := fds[0].Revents
		if revents&unix.POLLNVAL != 0 {
			return fmt.Errorf("portal: clipboard fd invalid")
		}
		if revents&events != 0 || (events == unix.POLLIN && revents&unix.POLLHUP != 0) {
			return nil
		}
		if revents&(unix.POLLERR|unix.POLLHUP) != 0 {
			return fmt.Errorf("portal: clipboard FD transfer failed")
		}
	}
}

// A portal transfer is an anonymous data stream, not authority to read or
// overwrite an arbitrary named regular file/device supplied as a descriptor.
func validateClipboardFD(fd int) error {
	var st unix.Stat_t
	if e := unix.Fstat(fd, &st); e != nil {
		return e
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFIFO, unix.S_IFSOCK:
		return nil
	case unix.S_IFREG:
		if _, e := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0); e == nil {
			path, e := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
			if e == nil && strings.HasPrefix(path, "/memfd:") {
				return nil
			}
		}
	}
	return fmt.Errorf("portal: refused non-anonymous clipboard transfer FD")
}

// FD helpers take ownership even on error/cancellation. A live pipe writer
// cannot block the SDK indefinitely, and oversized contents never accumulate.
func readClipboardFD(ctx context.Context, fd, limit int) ([]byte, error) {
	if fd < 0 {
		return nil, fmt.Errorf("portal: invalid clipboard read FD")
	}
	defer unix.Close(fd)
	unix.CloseOnExec(fd)
	if e := validateClipboardFD(fd); e != nil {
		return nil, e
	}
	if limit < 0 || limit > desktop.MaxClipboardBytes {
		return nil, desktop.ErrInvalidClipboard
	}
	if e := unix.SetNonblock(fd, true); e != nil {
		return nil, e
	}
	out := make([]byte, 0, min(limit, 32<<10))
	var buf [32 << 10]byte
	for {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		n, e := unix.Read(fd, buf[:min(len(buf), limit-len(out)+1)])
		if n > 0 {
			if n > limit-len(out) {
				return nil, desktop.ErrInvalidClipboard
			}
			out = append(out, buf[:n]...)
		}
		if e == nil && n == 0 {
			return out, nil
		}
		if e == unix.EINTR {
			continue
		}
		if e == unix.EAGAIN {
			if e = waitClipboardFD(ctx, fd, unix.POLLIN); e != nil {
				return nil, e
			}
			continue
		}
		if e != nil {
			return nil, e
		}
	}
}
func writeClipboardFD(ctx context.Context, fd int, data []byte) error {
	if fd < 0 {
		return fmt.Errorf("portal: invalid clipboard write FD")
	}
	defer unix.Close(fd)
	unix.CloseOnExec(fd)
	if e := validateClipboardFD(fd); e != nil {
		return e
	}
	if len(data) > desktop.MaxClipboardBytes {
		return desktop.ErrInvalidClipboard
	}
	if e := unix.SetNonblock(fd, true); e != nil {
		return e
	}
	for len(data) > 0 {
		if e := ctx.Err(); e != nil {
			return e
		}
		n, e := unix.Write(fd, data)
		if n > 0 {
			data = data[n:]
		}
		if e == unix.EINTR {
			continue
		}
		if e == unix.EAGAIN {
			if e = waitClipboardFD(ctx, fd, unix.POLLOUT); e != nil {
				return e
			}
			continue
		}
		if e != nil {
			return e
		}
		if n == 0 {
			return fmt.Errorf("portal: clipboard FD write made no progress")
		}
	}
	return ctx.Err()
}
func (d *captured) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return d.clip.snapshot(ctx)
}
func (d *captured) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	return d.clip.set(ctx, c)
}

var _ desktop.ClipboardSource = (*captured)(nil)
var _ desktop.ClipboardSink = (*captured)(nil)
