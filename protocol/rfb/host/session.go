// Package host exposes transport-neutral, event-driven RFB sessions for
// foreign hosts (WASM, Rust/GPUI, JS). The RFB driver runs on Go goroutines;
// every host-facing operation is bounded and nonblocking except CPU copies.
package host

import (
	"context"
	"errors"
	"image"
	"io"
	"strings"
	"sync"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
	"github.com/VaalaCat/go-desktop/internal/hostwake"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

type Status uint8

const (
	Connecting Status = iota + 1
	Ready
	Closed
	Failed
)

type Session struct {
	stream    *queue.Stream
	change    *hostwake.Change
	cancel    context.CancelFunc
	mu        sync.Mutex
	status    Status
	err       error
	client    *rfb.Client
	server    *memory.Desktop
	metadata  *hostDesktop
	input     chan desktop.Event
	latest    frame.PixelFrame
	encoding  string
	maxPixels int
}
type FrameInfo struct {
	Width, Height, Stride int
	Sequence              uint64
	Encoding              string
}

func newSession(capacity, max int) (*Session, context.Context, error) {
	if max <= 0 {
		max = frame.DefaultMaxPixels
	}
	if max > frame.DefaultMaxPixels {
		return nil, nil, errors.New("host: pixel limit too high")
	}
	s, e := queue.New(capacity)
	if e != nil {
		return nil, nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	change := hostwake.New()
	s.SetHostWake(change.Wake())
	return &Session{stream: s, change: change, cancel: cancel, status: Connecting, input: make(chan desktop.Event, 128), maxPixels: max}, ctx, nil
}

// OnChange registers the callback for coalesced host-visible updates. Nil unregisters it.
// Registration schedules an initial call. Callbacks run serially and may
// re-enter Session methods. Unregistration does not wait for an in-flight call.
func (s *Session) OnChange(fn func()) { s.change.OnChange(fn) }

// MetadataOptions explicitly opt in to host metadata. Default constructors are capture-only.
type MetadataOptions struct {
	Cursor, Clipboard, ContinuousUpdates bool
	// Client quality offer and server permission are explicit and independent.
	JPEGQuality int
	AllowJPEG   bool
}

func NewClient(capacity, max int, allowNone bool) (*Session, error) {
	return NewClientWithOptions(capacity, max, allowNone, MetadataOptions{})
}
func NewClientWithOptions(capacity, max int, allowNone bool, opt MetadataOptions) (*Session, error) {
	return newClientWithAuth(capacity, max, allowNone, "", opt)
}

// NewClientWithPassword opts in to classic RFB VNC challenge/response
// authentication. It never falls back to None. This authentication is not
// encryption; the caller must use an appropriate private/authenticated transport.
func NewClientWithPassword(capacity, max int, password string, opt MetadataOptions) (*Session, error) {
	if len(password) < 1 || len(password) > 8 || strings.ContainsRune(password, 0) {
		return nil, errors.New("host: VNC password must contain 1–8 non-NUL bytes")
	}
	return newClientWithAuth(capacity, max, false, password, opt)
}
func newClientWithAuth(capacity, max int, allowNone bool, password string, opt MetadataOptions) (*Session, error) {
	if opt.JPEGQuality < 0 || opt.JPEGQuality > 100 {
		return nil, errors.New("host: JPEG quality must be 0..100")
	}
	s, ctx, e := newSession(capacity, max)
	if e != nil {
		return nil, e
	}
	go func() {
		var encoding string
		c, e := rfb.Connect(ctx, s.stream, rfb.ClientConfig{AllowNone: allowNone, VNCPassword: password, EnableCursor: opt.Cursor, ContinuousUpdates: opt.ContinuousUpdates, EnableClipboard: opt.Clipboard, JPEGQuality: opt.JPEGQuality, PreferTight: opt.JPEGQuality > 0, MetadataWake: s.change.Wake(), ObserveImageEncoding: func(name string) { encoding = name }, Limits: rfb.Limits{MaxPixels: s.maxPixels}})
		if e != nil {
			s.finish(e)
			return
		}
		s.mu.Lock()
		if s.status == Closed {
			s.mu.Unlock()
			c.Close()
			return
		}
		s.client = c
		s.status = Ready
		s.mu.Unlock()
		hostwake.Signal(s.change.Wake())
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case ev := <-s.input:
					hostwake.Signal(s.change.Wake())
					if e := c.SendInput(ev); e != nil {
						s.finish(e)
						return
					}
				}
			}
		}()
		resized := false
		e = c.Run(ctx, func(u frame.Update) error {
			s.mu.Lock()
			ready, prior := s.status == Ready, s.latest
			s.mu.Unlock()
			if !ready {
				return io.ErrClosedPipe
			}
			if u.Resized {
				resized = true
				return nil // wait for the first complete image in the new dimensions
			}
			if len(u.Damage) == 0 {
				return nil
			}
			damage := u.Damage
			if resized || prior.Buffer == nil || prior.Buffer.Bounds() != u.Buffer.Bounds() || len(damage) > 256 {
				damage = nil
			}
			next := frame.PixelFrame{
				Buffer:   framestore.DecodedSnapshot(prior.Buffer, u.Buffer, damage, nil),
				Sequence: prior.Sequence + 1,
			}
			if damage != nil {
				next.DamageBase = prior.Sequence
				next.Damage = append([]image.Rectangle{}, damage...)
				next.DamageTrail = frame.ExtendDamageTrail(prior.DamageTrail, prior.Sequence, next.Sequence, damage)
			}
			// This callback is the sole publisher. Build the snapshot outside
			// the host lock; a concurrent renderer can retain the old one.
			s.mu.Lock()
			if s.status != Ready {
				s.mu.Unlock()
				return io.ErrClosedPipe
			}
			s.latest = next
			s.encoding = encoding
			s.mu.Unlock()
			hostwake.Signal(s.change.Wake())
			resized = false
			return nil
		})
		s.finish(e)
	}()
	return s, nil
}
func NewServer(capacity, max, w, h int, allowNone bool) (*Session, error) {
	return NewServerWithOptions(capacity, max, w, h, allowNone, MetadataOptions{})
}
func NewServerWithOptions(capacity, max, w, h int, allowNone bool, opt MetadataOptions) (*Session, error) {
	s, ctx, e := newSession(capacity, max)
	if e != nil {
		return nil, e
	}
	b, e := frame.New(w, h, s.maxPixels)
	if e != nil {
		s.Close()
		return nil, e
	}
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	d, e := memory.NewOwnedWithInputWake(b, s.change.Wake())
	if e != nil {
		s.Close()
		return nil, e
	}
	s.server = d
	s.metadata = newHostDesktop(d, opt)
	s.status = Ready
	go func() {
		e := rfb.NewServer(s.metadata, rfb.ServerConfig{AllowNone: allowNone, AllowClipboard: opt.Clipboard, AllowJPEG: opt.AllowJPEG, Limits: rfb.Limits{MaxPixels: s.maxPixels}, MaxViewers: 1}).ServeConn(ctx, s.stream)
		s.finish(e)
	}()
	return s, nil
}
func (s *Session) finish(e error) {
	defer s.change.Finish()
	s.mu.Lock()
	if s.status != Closed && s.status != Failed {
		if e != nil && !errors.Is(e, context.Canceled) && !errors.Is(e, io.EOF) {
			s.status = Failed
			s.err = e
		} else {
			s.status = Closed
		}
	}
	s.mu.Unlock()
	s.cancel()
	s.stream.Close()
	if s.metadata != nil {
		s.metadata.Close()
	} else if s.server != nil {
		s.server.Close()
	}
}
func (s *Session) Close() {
	s.change.Close()
	s.mu.Lock()
	s.status = Closed
	s.latest = frame.PixelFrame{}
	s.mu.Unlock()
	s.cancel()
	s.stream.Close()
	if s.metadata != nil {
		s.metadata.Close()
	} else if s.server != nil {
		s.server.Close()
	}
}
func (s *Session) Feed(b []byte) (int, error) { return s.stream.Feed(b) }
func (s *Session) Drain(b []byte) int         { return s.stream.Drain(b) }
func (s *Session) State() (Status, queue.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stream.StateSnapshot()
	return s.status, st, s.err
}
func (s *Session) FrameInfo() FrameInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latest.Buffer == nil {
		return FrameInfo{}
	}
	b := s.latest.Buffer.Bounds()
	return FrameInfo{Width: b.Dx(), Height: b.Dy(), Stride: b.Dx() * 4, Sequence: s.latest.Sequence, Encoding: s.encoding}
}

// CopyFrameDelta exports an immutable latest frame using the caller's exact
// previously drawn sequence. A bounded trail covers frames skipped by the host.
func (s *Session) CopyFrameDelta(after uint64, dst []byte) (frame.PixelDelta, error) {
	s.mu.Lock()
	f := s.latest
	s.mu.Unlock()
	return f.CopyDelta(after, dst)
}

// CopyFrame preserves the legacy packed full-frame API.
func (s *Session) CopyFrame(dst []byte) (FrameInfo, error) {
	s.mu.Lock()
	f, encoding := s.latest, s.encoding
	s.mu.Unlock()
	d, err := f.CopyDelta(0, dst)
	return FrameInfo{Width: d.Width, Height: d.Height, Stride: d.Width * 4, Sequence: d.Sequence, Encoding: encoding}, err
}
func (s *Session) PublishFrame(pix []byte, w, h int) error {
	s.mu.Lock()
	d, st := s.server, s.status
	s.mu.Unlock()
	if st != Ready || d == nil {
		return errors.New("host: server unavailable")
	}
	b, e := frame.New(w, h, s.maxPixels)
	if e != nil {
		return e
	}
	if len(pix) != len(b.Pix) {
		return errors.New("host: frame size mismatch")
	}
	copy(b.Pix, pix)
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	return d.PublishOwned(b)
}
func (s *Session) SendInput(e desktop.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil {
		return errors.New("host: client unavailable")
	}
	if e.Kind != desktop.Key && e.Kind != desktop.Pointer && e.Kind != desktop.Clipboard {
		return errors.New("host: unsupported input kind")
	}
	if e.Kind == desktop.Clipboard && len(e.Text) > 1<<20 {
		return errors.New("host: clipboard too large")
	}
	if e.Kind == desktop.Pointer && (e.Position.X < 0 || e.Position.Y < 0 || e.Position.X > 65535 || e.Position.Y > 65535) {
		return errors.New("host: pointer out of range")
	}
	select {
	case s.input <- e:
		return nil
	default:
		return queue.ErrFull
	}
}
func (s *Session) NextInput() (desktop.Event, bool) {
	if s.server == nil {
		return desktop.Event{}, false
	}
	select {
	case e := <-s.server.Events():
		return e, true
	default:
		return desktop.Event{}, false
	}
}
func Key(sym uint32, down bool) desktop.Event {
	return desktop.Event{Kind: desktop.Key, Keysym: sym, Down: down}
}
func Pointer(x, y int, buttons uint8) desktop.Event {
	return desktop.Event{Kind: desktop.Pointer, Position: image.Pt(x, y), Buttons: buttons}
}

func (s *Session) EndInput() { s.stream.EndInput() }
