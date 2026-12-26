//go:build linux && !android

package wayland

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/backend/internal/clipboard"
	"github.com/VaalaCat/go-desktop/desktop"
	"golang.org/x/sys/unix"
)

const extDataControl = "ext_data_control_manager_v1"
const wlrDataControl = "zwlr_data_control_manager_v1"
const mimeText = "text/plain;charset=utf-8"
const mimePNG = "image/png"

type dataControl struct {
	r               *registry
	manager, device uint32
	store           *clipboard.Store
	life            context.Context
	cancel          context.CancelFunc
	done            chan struct{}
	once            sync.Once
	commands        chan clipCommand
	results         chan clipResult
	reader          *clipboardReader
	workers         sync.WaitGroup
	outgoing        chan struct{}
	reads           chan struct{}
}
type clipCommand struct {
	ctx     context.Context
	content desktop.ClipboardContent
	done    chan error
}
type clipResult struct {
	generation uint64
	png        bool
	data       []byte
	err        error
}
type clipOffer struct{ mime map[string]bool }
type clipIncoming struct {
	generation uint64
	cancel     context.CancelFunc
	remaining  int
	content    desktop.ClipboardContent
	failed     bool
}
type clipSource struct{ content desktop.ClipboardContent }

func clipboardProtocol(r *registry) string {
	// A clipboard is scoped to a seat. Never guess which user to read when
	// the compositor advertises multiple seats.
	if len(r.globals["wl_seat"]) != 1 {
		return ""
	}
	if r.has(extDataControl, 1) {
		return extDataControl
	}
	if r.has(wlrDataControl, 1) {
		return wlrDataControl
	}
	return ""
}
func newDataControl(ctx context.Context, opt Options) (*dataControl, error) {
	if opt.OpenTimeout <= 0 {
		opt.OpenTimeout = 8 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, opt.OpenTimeout)
	defer cancel()
	r, e := discover(ctx, opt)
	if e != nil {
		return nil, e
	}
	return newDataControlRegistry(ctx, r)
}
func newDataControlRegistry(ctx context.Context, r *registry) (*dataControl, error) {
	w := r.wire
	success := false
	defer func() {
		if !success {
			_ = w.close()
		}
	}()
	protocol := clipboardProtocol(r)
	if protocol == "" {
		return nil, fmt.Errorf("%w: Wayland clipboard requires one seat and an advertised data-control manager", desktop.ErrUnsupportedClipboard)
	}
	// v1 covers regular clipboard; bind v1 of wlr protocol to avoid
	// requesting primary selection. ext v1 may advertise PRIMARY; ignore it.
	manager, e := r.one(protocol, 1, 1)
	if e != nil {
		return nil, e
	}
	seat, e := r.one("wl_seat", 1, 1)
	if e != nil {
		return nil, e
	}
	device := w.alloc()
	if e = w.send(manager, 1, words(device, seat)); e != nil {
		return nil, e
	}
	life, cancel := context.WithCancel(context.Background())
	b := &dataControl{r: r, manager: manager, device: device, store: clipboard.NewStore(), life: life, cancel: cancel, done: make(chan struct{}), commands: make(chan clipCommand), results: make(chan clipResult, 8), reader: &clipboardReader{conn: w.conn}, outgoing: make(chan struct{}, 8), reads: make(chan struct{}, 8)}
	ready := make(chan error, 1)
	go b.run(ready)
	select {
	case e = <-ready:
		if e != nil {
			b.close()
			return nil, e
		}
	case <-ctx.Done():
		b.close()
		return nil, ctx.Err()
	}
	success = true
	return b, nil
}
func (b *dataControl) close() {
	if b == nil {
		return
	}
	b.once.Do(func() { b.cancel(); _ = b.r.wire.close(); <-b.done })
}
func (b *dataControl) set(ctx context.Context, c desktop.ClipboardContent) error {
	if b == nil {
		return desktop.ErrUnsupportedClipboard
	}
	if e := c.Validate(); e != nil {
		return e
	}
	// The protocol request itself has no success result; the sync callback
	// confirms processing, then wait for an observed selection matching
	// this content. Do not report success if compositor policy declined it.
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := clipCommand{ctx: ctx, content: c.Clone(), done: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return desktop.ErrUnsupportedClipboard
	case b.commands <- cmd:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
		return desktop.ErrUnsupportedClipboard
	case e := <-cmd.done:
		if e != nil {
			return e
		}
	}
	for {
		s, ch, e := b.store.Snapshot(ctx)
		if e != nil {
			return e
		}
		if s.Sequence > 0 && s.Content.Text == cmd.content.Text && bytes.Equal(s.Content.PNG, cmd.content.PNG) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wayland clipboard: selection not observed: %w", ctx.Err())
		case <-b.done:
			return desktop.ErrUnsupportedClipboard
		case <-ch:
		}
	}
}
func (b *dataControl) receive(ctx context.Context, offer uint32, mime string, generation uint64, png bool, budget *atomic.Int64) error {
	select {
	case b.reads <- struct{}{}:
	default:
		return fmt.Errorf("wayland clipboard: incoming transfers backpressured")
	}
	started := false
	defer func() {
		if !started {
			<-b.reads
		}
	}()
	var fds [2]int
	if e := unix.Pipe2(fds[:], unix.O_CLOEXEC); e != nil {
		return e
	}
	rd, wr := fds[0], fds[1]
	if e := unix.SetNonblock(rd, true); e != nil {
		unix.Close(rd)
		unix.Close(wr)
		return e
	}
	e := b.r.wire.write(offer, 0, stringArg(mime), wr)
	// The compositor gets its own duplicate; transfer ownership of the
	// local read end only to the worker, and always close our write end.
	_ = unix.Close(wr)
	if e != nil {
		_ = unix.Close(rd)
		return e
	}
	b.workers.Add(1)
	started = true
	go func() {
		defer b.workers.Done()
		defer func() { <-b.reads }()
		data, e := clipRead(ctx, rd, budget)
		select {
		case b.results <- clipResult{generation: generation, png: png, data: data, err: e}:
		case <-b.life.Done():
		}
	}()
	return nil
}
func (b *dataControl) send(fd int, data []byte) {
	var info unix.Stat_t
	if e := unix.Fstat(fd, &info); e != nil || info.Mode&unix.S_IFMT != unix.S_IFIFO {
		_ = unix.Close(fd)
		return
	}
	select {
	case b.outgoing <- struct{}{}:
		b.workers.Add(1)
		go func() {
			defer b.workers.Done()
			defer func() { <-b.outgoing }()
			ctx, cancel := context.WithTimeout(b.life, 5*time.Second)
			defer cancel()
			_ = clipWrite(ctx, fd, data)
		}()
	default:
		_ = unix.Close(fd)
	}
}
func textMIME(offer *clipOffer) string {
	for _, m := range []string{mimeText, "text/plain;charset=UTF-8", "UTF8_STRING", "text/plain"} {
		if offer.mime[m] {
			return m
		}
	}
	return ""
}
func (b *dataControl) run(ready chan<- error) {
	w := b.r.wire
	var result error = desktop.ErrUnsupportedClipboard
	defer close(b.done)
	events := make(chan event, 32)
	readErr := make(chan error, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(events)
		for {
			ev, e := b.reader.read()
			if e != nil {
				readErr <- e
				return
			}
			select {
			case events <- ev:
			case <-b.life.Done():
				return
			}
		}
	}()
	defer func() {
		b.cancel()
		_ = w.close()
		<-readerDone
		b.reader.closeFDs()
		b.workers.Wait()
		b.store.Fail(result)
	}()
	readySent := false
	defer func() {
		if !readySent {
			ready <- result
		}
	}()
	// Wait for compositor to actually process data-device creation.
	start := w.alloc()
	w.retire(start)
	if e := w.send(1, 0, words(start)); e != nil {
		result = e
		return
	}
	offers := make(map[uint32]*clipOffer)
	sources := make(map[uint32]clipSource)
	ack := make(map[uint32]chan error)
	var generation uint64
	var selected, primary uint32
	var incoming *clipIncoming
	stopIncoming := func() {
		if incoming != nil {
			incoming.cancel()
			incoming = nil
		}
	}
	dropOffer := func(id uint32) error {
		if id == 0 {
			return nil
		}
		delete(offers, id)
		// Server-created object IDs are not part of client's reusable pool.
		return w.send(id, 1, nil)
	}
	selection := func(id uint32) error {
		stopIncoming()
		generation++
		if selected != 0 && selected != id {
			if e := dropOffer(selected); e != nil {
				return e
			}
		}
		selected = id
		if id == 0 {
			return b.store.Publish(desktop.ClipboardContent{})
		}
		o := offers[id]
		if o == nil {
			return fmt.Errorf("wayland clipboard: selection without offer")
		}
		t := textMIME(o)
		hasPNG := o.mime[mimePNG]
		if t == "" && !hasPNG {
			return nil
		}
		ctx, cancel := context.WithTimeout(b.life, 5*time.Second)
		incoming = &clipIncoming{generation: generation, cancel: cancel}
		budget := &atomic.Int64{}
		budget.Store(desktop.MaxClipboardBytes)
		if t != "" {
			incoming.remaining++
			if e := b.receive(ctx, id, t, generation, false, budget); e != nil {
				return e
			}
		}
		if hasPNG {
			incoming.remaining++
			if e := b.receive(ctx, id, mimePNG, generation, true, budget); e != nil {
				return e
			}
		}
		return nil
	}
	dispatch := func(ev event) error {
		if ev.id == 1 {
			if ev.op == 0 {
				return fmt.Errorf("wayland clipboard: compositor protocol error")
			}
			if ev.op == 1 {
				if e := ev.body.require(1); e != nil {
					return e
				}
				id, _ := ev.body.u(0)
				if w.retired[id] {
					delete(w.retired, id)
					w.free = append(w.free, id)
				}
			}
			return nil
		}
		if ev.id == start && !readySent {
			if ev.op != 0 {
				return fmt.Errorf("wayland clipboard: invalid startup callback")
			}
			if e := ev.body.require(1); e != nil {
				return e
			}
			readySent = true
			ready <- nil
			return nil
		}
		if done, ok := ack[ev.id]; ok {
			if ev.op != 0 {
				return fmt.Errorf("wayland clipboard: invalid selection callback")
			}
			if e := ev.body.require(1); e != nil {
				return e
			}
			delete(ack, ev.id)
			done <- nil
			return nil
		}
		if ev.id == b.device {
			switch ev.op {
			case 0: // data_offer
				if e := ev.body.require(1); e != nil {
					return e
				}
				id, _ := ev.body.u(0)
				if id == 0 || offers[id] != nil || len(offers) >= 32 {
					return fmt.Errorf("wayland clipboard: invalid or excessive offers")
				}
				offers[id] = &clipOffer{mime: make(map[string]bool)}
			case 1: // selection
				if e := ev.body.require(1); e != nil {
					return e
				}
				id, _ := ev.body.u(0)
				return selection(id)
			case 2:
				return fmt.Errorf("%w: clipboard device finished", desktop.ErrUnsupportedClipboard)
			case 3: // PRIMARY (ext or wlr v2). Don't read it.
				if e := ev.body.require(1); e != nil {
					return e
				}
				id, _ := ev.body.u(0)
				if primary != 0 && primary != id {
					if e := dropOffer(primary); e != nil {
						return e
					}
				}
				primary = id
			}
			return nil
		}
		if o := offers[ev.id]; o != nil {
			if ev.op != 0 {
				return fmt.Errorf("wayland clipboard: invalid offer event")
			}
			mime, next, e := ev.body.str(0)
			if e != nil || next*4 != len(ev.body) || len(mime) > 256 {
				return fmt.Errorf("wayland clipboard: malformed MIME")
			}
			if len(o.mime) >= 64 {
				return fmt.Errorf("wayland clipboard: excessive MIME types")
			}
			o.mime[mime] = true
			return nil
		}
		if source, ok := sources[ev.id]; ok {
			switch ev.op {
			case 0: // send(mime, fd)
				fd, e := b.reader.takeFD()
				if e != nil {
					return e
				}
				mime, next, e := ev.body.str(0)
				if e != nil || next*4 != len(ev.body) {
					unix.Close(fd)
					return fmt.Errorf("wayland clipboard: malformed send")
				}
				switch mime {
				case mimeText, "text/plain", "UTF8_STRING":
					b.send(fd, []byte(source.content.Text))
				case mimePNG:
					if len(source.content.PNG) > 0 {
						b.send(fd, source.content.PNG)
					} else {
						unix.Close(fd)
					}
				default:
					unix.Close(fd)
				}
			case 1: // cancelled
				if e := ev.body.require(0); e != nil {
					return e
				}
				delete(sources, ev.id)
				return w.destroy(ev.id, 1)
			}
			return nil
		}
		return b.r.dispatch(ev)
	}
	for {
		select {
		case <-b.life.Done():
			return
		case ev, ok := <-events:
			if !ok {
				select {
				case result = <-readErr:
				default:
				}
				return
			}
			if e := dispatch(ev); e != nil {
				result = e
				return
			}
		case got := <-b.results:
			if incoming == nil || got.generation != incoming.generation {
				continue
			}
			if got.err != nil {
				incoming.failed = true
			}
			if got.png {
				incoming.content.PNG = got.data
			} else {
				incoming.content.Text = string(got.data)
			}
			incoming.remaining--
			if incoming.remaining == 0 {
				if !incoming.failed {
					_ = b.store.Publish(incoming.content)
				}
				stopIncoming()
			}
		case cmd := <-b.commands:
			if e := cmd.ctx.Err(); e != nil {
				cmd.done <- e
				continue
			}
			if len(sources) >= 8 || len(ack) >= 8 {
				cmd.done <- fmt.Errorf("wayland clipboard: selection updates backpressured")
				continue
			}
			id := w.alloc()
			if e := w.send(b.manager, 0, words(id)); e != nil {
				cmd.done <- e
				result = e
				return
			}
			sources[id] = clipSource{content: cmd.content}
			for _, m := range []string{mimeText, "text/plain", "UTF8_STRING"} {
				if e := w.send(id, 0, stringArg(m)); e != nil {
					cmd.done <- e
					result = e
					return
				}
			}
			if len(cmd.content.PNG) > 0 {
				if e := w.send(id, 0, stringArg(mimePNG)); e != nil {
					cmd.done <- e
					result = e
					return
				}
			}
			if e := cmd.ctx.Err(); e != nil {
				_ = w.destroy(id, 1)
				delete(sources, id)
				cmd.done <- e
				continue
			}
			if e := w.send(b.device, 0, words(id)); e != nil {
				cmd.done <- e
				result = e
				return
			}
			callback := w.alloc()
			w.retire(callback)
			ack[callback] = cmd.done
			if e := w.send(1, 0, words(callback)); e != nil {
				cmd.done <- e
				result = e
				return
			}
		}
	}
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

var _ desktop.ClipboardSource = (*captured)(nil)
var _ desktop.ClipboardSink = (*captured)(nil)
