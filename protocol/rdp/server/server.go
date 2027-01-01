// Package server is an optional RDP implementation adapter. It embeds only the
// protocol engine: go-desktop desktop providers keep capture/input no-CGO,
// including macOS. No listener, native GUI, or default authorization.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	safeclip "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	"github.com/VaalaCat/go-desktop/protocol/rdp/internal/keymap"
	wire "github.com/VaalaCat/go-desktop/protocol/rdp/internal/yardwire"
	"github.com/VaalaCat/go-desktop/protocol/rdp/rail"
	yard "github.com/tailscale/yardparty/rdp"
	"image"
	"net"
	"strings"
	"sync"
	"time"
)

type ConnInfo = yard.ConnInfo
type Authenticator = yard.Authenticator

// TargetRouting runs only after the server's Authorize callback accepts the
// authenticated connection. Principal maps authenticated ConnInfo to a host
// identity (and optional preconfigured child selection), not arbitrary
// credential claims. Connector applies the common target access policy.
type TargetRouting struct {
	Connector desktop.TargetConnector
	Principal func(context.Context, *ConnInfo) (identity string, requested desktop.TargetRef, err error)
}

// RemoteAppConfig publishes exactly one pre-authorized target window as a
// standard classic RAIL RemoteApp. It neither launches arbitrary executables
// nor grants desktop access. Host TargetRouting maps authenticated identities.
type RemoteAppConfig struct {
	Alias string
}

type ServerConfig struct {
	MaxViewers int
	TLSConfig  *tls.Config
	NLA        yard.Authenticator
	// RequireNLA rejects peers that do not offer CredSSP; no TLS-only downgrade.
	RequireNLA bool
	Authorize  func(context.Context, *yard.ConnInfo) error
	Open       func(context.Context, *yard.ConnInfo) (desktop.Desktop, error)
	Targets    *TargetRouting
	RemoteApp  *RemoteAppConfig
	AllowInput bool
	// AllowExperimentalResize advertises Display Control only if the selected desktop
	// implements desktop.Resizer. A successful request mutates that host.
	// The server requests the original size when the authorized session ends.
	// Both legacy bitmap and GFX reactivation have isolated wire tests. Default off.
	AllowExperimentalResize bool
	// AllowResize is the preferred equivalent; old callers remain compatible.
	AllowResize bool
	// SeparateCursor exposes server pointer shapes only if the host has
	// explicitly selected a cursor-free capture and a CursorSource.
	SeparateCursor bool
	FrameInterval  time.Duration
	// LosslessGFX requests planar graphics for peers that negotiate GFX.
	// It does not enable GFX on clients or change the legacy bitmap path.
	LosslessGFX bool
	// AVC420Encoder opts into standard lossy H.264 graphics after peer capability negotiation.
	// The factory must produce the RDPGFX AVC420 color convention (full-range BT.709).
	// Nil preserves the previous lossless/progressive behavior.
	AVC420Encoder h264.EncoderFactory
	// AVC444Encoder opts into the RDPGFX dual-view YUV444 mode with exact
	// packed YCbCr420 samples. One encoder instance accepts both views.
	AVC444Encoder h264.YCbCrEncoderFactory
	// PreferAVC444V2 selects 10.1's explicit YUV444v2 capability when
	// offered. Otherwise negotiate 10.0 YUV444 (or AVC420 on 8.1).
	PreferAVC444V2 bool
	// FullVideo sends all changed pictures as AVC when negotiated.
	// Normally AVC is used only for changing continuous-image regions;
	// structured desktop pixels and exact repair remain lossless.
	FullVideo bool
	// TextClipboard is opt-in per authorized connection. The host explicitly
	// chooses source/sink; a nil pair disables clipboard. Pinned Yardparty
	// uses Unicode text by default; AllowImageClipboard adds PNG/DIB. This never discovers a system clipboard.
	TextClipboard func(context.Context, *ConnInfo) (Clipboard, error)
	// AllowImageClipboard extends an explicitly authorized clipboard with bounded PNG/DIB.
	AllowImageClipboard bool
	// FileClipboard supplies an explicit per-connection host-owned file exchange.
	FileClipboard func(context.Context, *ConnInfo) (*safeclip.FileExchange, error)
}
type Server struct {
	cfg               ServerConfig
	slots             chan struct{}
	controller        sync.Mutex
	resizeController  sync.Mutex
	targetMu          sync.Mutex
	targetControllers map[desktop.TargetRef]*targetControl
}

func NewServer(c ServerConfig) (*Server, error) {
	if c.RequireNLA && c.NLA == nil {
		return nil, fmt.Errorf("rdp: NLA required without authenticator")
	}
	if c.TLSConfig == nil || len(c.TLSConfig.Certificates) == 0 && c.TLSConfig.GetCertificate == nil {
		return nil, fmt.Errorf("rdp: TLS certificate required")
	}
	if c.Authorize == nil || (c.Open == nil) == (c.Targets == nil) {
		return nil, fmt.Errorf("rdp: explicit authorization and desktop factory required")
	}
	if c.Targets != nil {
		if c.Targets.Connector == nil || c.Targets.Principal == nil {
			return nil, fmt.Errorf("rdp: explicit authenticated target connector and principal required")
		}
		// Explicitly routed target grants do not imply clipboard, file or
		// display resize permissions. Existing custom Open path can supply
		// those separate callbacks under its own host authorization.
		if c.TextClipboard != nil || c.FileClipboard != nil || c.AllowResize || c.AllowExperimentalResize {
			return nil, fmt.Errorf("rdp: target routing does not grant desktop extensions")
		}
		copyTargets := *c.Targets
		c.Targets = &copyTargets
	}
	if c.RemoteApp != nil {
		if c.Targets == nil || !strings.HasPrefix(c.RemoteApp.Alias, "||") || len(c.RemoteApp.Alias) <= 2 {
			return nil, fmt.Errorf("rdp: RemoteApp requires routed target and a published ||alias")
		}
		if _, err := (rail.ExecuteRequest{ExeOrFile: c.RemoteApp.Alias}).PDU(); err != nil {
			return nil, err
		}
		if c.AVC420Encoder != nil || c.AVC444Encoder != nil {
			return nil, fmt.Errorf("rdp: classic RemoteApp does not support GFX video")
		}
		copyApp := *c.RemoteApp
		c.RemoteApp = &copyApp
	}
	if c.FullVideo && c.AVC420Encoder == nil && c.AVC444Encoder == nil {
		return nil, fmt.Errorf("rdp: FullVideo requires an AVC encoder")
	}
	if c.LosslessGFX && (c.AVC420Encoder != nil || c.AVC444Encoder != nil) {
		return nil, fmt.Errorf("rdp: LosslessGFX and AVC encoders are mutually exclusive")
	}
	c.TLSConfig = c.TLSConfig.Clone()
	if c.TLSConfig.MinVersion < tls.VersionTLS12 {
		c.TLSConfig.MinVersion = tls.VersionTLS12
	}
	if c.FrameInterval <= 0 {
		c.FrameInterval = 33 * time.Millisecond
	}
	if c.MaxViewers <= 0 {
		c.MaxViewers = 8
	}
	if c.MaxViewers > 64 {
		return nil, fmt.Errorf("rdp: viewer limit too high")
	}
	return &Server{cfg: c, slots: make(chan struct{}, c.MaxViewers)}, nil
}
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) error {
	if conn == nil {
		return fmt.Errorf("rdp: nil conn")
	}
	if e := ctx.Err(); e != nil {
		conn.Close()
		return e
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		conn.Close()
		return fmt.Errorf("rdp: viewer limit reached")
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	experiment := ""
	if s.cfg.LosslessGFX {
		experiment = "noprog"
	} // pinned Yardparty planar-only GFX
	var resize *resizeAdapter
	var rich *clipboardAdapter
	var files *safeclip.FileExchange
	var digitizer *digitizerAdapter
	var targetRelease func()
	var remoteTitle string
	defer func() {
		if targetRelease != nil {
			targetRelease()
		}
	}()
	srv := &wire.Server{Experiment: experiment, FullVideo: s.cfg.FullVideo, AllowImageClipboard: s.cfg.AllowImageClipboard, TLSConfig: s.cfg.TLSConfig, NLA: s.cfg.NLA, RequireNLA: s.cfg.RequireNLA, FrameInterval: s.cfg.FrameInterval, Logf: func(string, ...any) {}, NewSession: func(info *yard.ConnInfo) (yard.Desktop, error) {
		if e := s.cfg.Authorize(ctx, info); e != nil {
			return nil, fmt.Errorf("rdp: authorization rejected")
		}
		var d desktop.Desktop
		var bound desktop.AuthenticatedTarget
		var e error
		if s.cfg.Targets != nil {
			identity, requested, authErr := s.cfg.Targets.Principal(ctx, info)
			if authErr != nil || identity == "" {
				return nil, fmt.Errorf("rdp: target authorization rejected")
			}
			bound, e = s.cfg.Targets.Connector.BindAuthenticated(ctx, identity, requested)
			d = bound
		} else {
			d, e = s.cfg.Open(ctx, info)
		}
		if e != nil {
			return nil, e
		}
		if d == nil {
			return nil, fmt.Errorf("rdp: nil desktop")
		}
		a := &adapter{ctx: ctx, d: d, held: make(map[uint32]bool), controller: &s.controller}
		inputAllowed := s.cfg.AllowInput
		if bound != nil {
			meta, err := bound.CurrentTarget(ctx)
			if err != nil {
				_ = d.Close()
				return nil, err
			}
			if s.cfg.RemoteApp != nil {
				if meta.Ref.Kind != desktop.TargetWindow {
					_ = d.Close()
					return nil, desktop.ErrUnsupportedTarget
				}
				remoteTitle = meta.Title
			}
			inputAllowed = inputAllowed && bound.AllowInput() && (meta.Input.Pointer || meta.Input.Keys || meta.Input.Text)
			a.targetCaps = &meta.Input
			if meta.Ref.Kind == desktop.TargetWindow && inputAllowed {
				a.controller, targetRelease = s.targetControl(meta.Ref)
			}
		}
		if inputAllowed {
			a.sink, _ = d.(desktop.InputSink)
			a.text, _ = d.(desktop.TextSink)
			if a.targetCaps != nil {
				if !a.targetCaps.Keys && !a.targetCaps.Pointer {
					a.sink = nil
				}
				if !a.targetCaps.Text {
					a.text = nil
				}
			}
			digitizer = newDigitizerAdapter(a)
			a.digitizer = digitizer
		}
		var clip yard.Clipboard
		if s.cfg.TextClipboard != nil {
			cb, err := s.cfg.TextClipboard(ctx, info)
			if err != nil {
				_ = a.Close()
				return nil, err
			}
			if cb.Source != nil || cb.Sink != nil {
				rich = &clipboardAdapter{adapter: a, clipboard: cb, rich: s.cfg.AllowImageClipboard}
				clip = rich
			}
		}
		if s.cfg.FileClipboard != nil {
			files, e = s.cfg.FileClipboard(ctx, info)
			if e != nil {
				_ = a.Close()
				return nil, e
			}
			if files != nil && rich == nil {
				rich = &clipboardAdapter{adapter: a}
				clip = rich
			}
		}
		var base yard.Desktop = a
		var rz yard.Resizer
		if s.cfg.AllowResize || s.cfg.AllowExperimentalResize {
			if target, ok := d.(desktop.Resizer); ok {
				resize = &resizeAdapter{ctx: ctx, source: d, target: target, controller: &s.resizeController}
				rz = resize
				base = &restoreDesktop{Desktop: a, resize: resize}
			}
		}
		var ptr yard.PointerSource
		if s.cfg.SeparateCursor {
			if source, ok := d.(desktop.CursorSource); ok {
				ptr = &pointerAdapter{ctx: ctx, source: source}
			}
		}
		return sessionFeatures(base, clip, rz, ptr), nil
	}}
	if s.cfg.RemoteApp != nil {
		srv.RemoteApp = &wire.RemoteApp{Alias: s.cfg.RemoteApp.Alias, Title: func() string { return remoteTitle }}
	}
	if s.cfg.AllowInput && s.cfg.RemoteApp == nil {
		srv.Digitizer = func() *wire.Digitizer { return digitizer.wire() }
	}
	if s.cfg.AllowImageClipboard || s.cfg.FileClipboard != nil {
		srv.ClipboardContent = func() wire.ContentClipboard {
			if rich == nil {
				return nil
			}
			return rich
		}
	}
	if s.cfg.FileClipboard != nil {
		srv.FileClipboard = func() *safeclip.FileExchange { return files }
	}
	if s.cfg.AVC420Encoder != nil {
		srv.AVC420Factory = func(call context.Context, _ *yard.ConnInfo, w, h int) (wire.AVC420Encoder, error) {
			a, err := newAVCAdapter(call, s.cfg.AVC420Encoder, w, h)
			if err != nil {
				return nil, err
			}
			return a, nil
		}
	}
	if s.cfg.AVC444Encoder != nil {
		srv.PreferAVC444V2 = s.cfg.PreferAVC444V2
		srv.AVC444Factory = func(call context.Context, _ *yard.ConnInfo, w, h int, v2 bool) (wire.AVC444Encoder, error) {
			a, err := newAVC444Adapter(call, s.cfg.AVC444Encoder, w, h, v2)
			if err != nil {
				return nil, err
			}
			return a, nil
		}
	}
	err := srv.ServeConn(conn)
	if resize != nil {
		err = errors.Join(err, resize.RestoreSize())
	}
	return err
}

type adapter struct {
	ctx            context.Context
	d              desktop.Desktop
	sink           desktop.InputSink
	targetCaps     *desktop.TargetInputCapabilities
	text           desktop.TextSink
	digitizer      *digitizerAdapter
	unicodeHigh    uint16
	mu             sync.Mutex
	held           map[uint32]bool
	buttons        uint8
	wheelX, wheelY int
	pos            image.Point
	err            error
	last           frame.PixelReader
	lastSeq        uint64
	cached         *yard.Frame
	once           sync.Once
	controller     *sync.Mutex
	ownsControl    bool
}

func (a *adapter) Capture() (*yard.Frame, error) {
	a.mu.Lock()
	e := a.err
	a.mu.Unlock()
	if e != nil {
		return nil, e
	}
	f, _, e := desktop.ReadPixels(a.ctx, a.d)
	if e != nil {
		return nil, e
	}
	if f.Buffer == nil {
		return nil, fmt.Errorf("rdp: nil source frame")
	}
	if e = f.Buffer.Validate(0); e != nil {
		return nil, e
	}
	size := f.Buffer.Bounds().Size()
	if a.cached != nil && f.Sequence != 0 && f.Sequence == a.lastSeq && a.last != nil && a.last.Bounds() == f.Buffer.Bounds() {
		a.cached.DirtyValid = true
		a.cached.Dirty = nil
		a.cached.Moves = nil
		return a.cached, nil
	}
	// yardparty Desktop.Capture explicitly permits the frame being reused
	// by the next call. Keep one private per-session contiguous buffer and
	// update only source-relative dirty regions rather than materializing
	// an immutable full buffer and cloning it on every paint.
	sameSize := a.cached != nil && a.cached.Width == size.X && a.cached.Height == size.Y
	hints, known := f.DamageSince(a.lastSeq)
	dirtyValid := sameSize && a.last != nil && known && f.Sequence != 0
	if !sameSize {
		b, e := frame.New(size.X, size.Y, 0)
		if e != nil {
			return nil, e
		}
		a.cached = &yard.Frame{Width: b.Width, Height: b.Height, Stride: b.Stride, Pix: b.Pix}
	}
	a.cached.DirtyValid = dirtyValid
	a.cached.Dirty = a.cached.Dirty[:0]
	a.cached.Moves = a.cached.Moves[:0]
	if dirtyValid {
		if vectors := f.Motion.Since(a.lastSeq); len(vectors) > 0 {
			d := lossless.PlanSourceMotion(a.last, f.Buffer, hints, 256, vectors)
			for _, m := range frame.OrderInPlaceCopies(d.Copies) {
				a.cached.Moves = append(a.cached.Moves, yard.Move{Src: m.Source, Dst: m.Destination})
			}
		}
		for _, hint := range hints {
			r := hint.Intersect(f.Buffer.Bounds())
			if r.Empty() {
				continue
			}
			a.cached.Dirty = append(a.cached.Dirty, r)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				i := y*a.cached.Stride + r.Min.X*4
				copy(a.cached.Pix[i:i+r.Dx()*4], f.Buffer.Row(y, r.Min.X, r.Dx()))
			}
		}
	} else {
		for y := 0; y < size.Y; y++ {
			copy(a.cached.Pix[y*a.cached.Stride:(y+1)*a.cached.Stride], f.Buffer.Row(y, 0, size.X))
		}
	}
	a.last = f.Buffer
	a.lastSeq = f.Sequence
	return a.cached, nil
}

func (a *adapter) control() bool {
	if a.sink == nil && a.text == nil && a.digitizer == nil {
		return false
	}
	if !a.ownsControl {
		if !a.controller.TryLock() {
			return false
		}
		a.ownsControl = true
	}
	return true
}
func (a *adapter) send(ev desktop.Event) {
	if a.sink == nil {
		return
	}
	if e := a.sink.Input(a.ctx, ev); e != nil && !errors.Is(e, desktop.ErrUnsupportedInput) && !errors.Is(e, desktop.ErrControlBusy) {
		a.err = e
	}
}
func (a *adapter) Key(ev yard.KeyEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.targetCaps != nil && ((ev.IsUnicode && !a.targetCaps.Text) || (!ev.IsUnicode && !a.targetCaps.Keys)) {
		return
	}
	if !a.control() {
		return
	}
	if ev.IsUnicode {
		a.inputUnicode(ev)
		return
	}
	a.unicodeHigh = 0
	if a.sink == nil || ev.Extended1 {
		return
	}
	sym := keymap.Keysym(ev.Scancode, ev.Extended)
	if sym == 0 {
		return
	}
	a.send(desktop.Event{Kind: desktop.Key, Keysym: sym, Down: ev.Down})
	if ev.Down {
		a.held[sym] = true
	} else {
		delete(a.held, sym)
	}
}
func (a *adapter) Mouse(ev yard.MouseEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.unicodeHigh = 0
	if a.targetCaps != nil && !a.targetCaps.Pointer {
		return
	}
	if a.sink == nil || !a.control() {
		return
	}
	if !ev.NoMove {
		a.pos = image.Pt(ev.X, ev.Y)
	}
	var mask uint8
	switch ev.Button {
	case yard.ButtonLeft:
		mask = 1
	case yard.ButtonMiddle:
		mask = 2
	case yard.ButtonRight:
		mask = 4
	}
	if ev.Down {
		a.buttons |= mask
	} else {
		a.buttons &= ^mask
	}
	if !ev.NoMove || mask != 0 || (ev.Wheel == 0 && ev.HWheel == 0) {
		a.send(desktop.Event{Kind: desktop.Pointer, Position: a.pos, Buttons: a.buttons})
	}
	if ev.Wheel == 0 && ev.HWheel == 0 {
		return
	}
	if desktop.ScrollCapabilities(a.sink).Has(desktop.ScrollWheel120) {
		a.send(desktop.ScrollEvent(a.pos, desktop.ScrollWheel120, int32(ev.HWheel), int32(-ev.Wheel)))
		return
	}
	// Standard discrete fallback accumulates sub-detents independently
	// instead of turning every small rotation into a full wheel click.
	a.wheelX += ev.HWheel
	a.wheelY -= ev.Wheel
	for _, w := range []struct {
		value              *int
		positive, negative uint8
	}{{&a.wheelX, 64, 32}, {&a.wheelY, 16, 8}} {
		for i := 0; i < 16 && abs(*w.value) >= 120; i++ {
			b := w.positive
			if *w.value < 0 {
				b = w.negative
				*w.value += 120
			} else {
				*w.value -= 120
			}
			a.send(desktop.Event{Kind: desktop.Pointer, Position: a.pos, Buttons: a.buttons | b})
			a.send(desktop.Event{Kind: desktop.Pointer, Position: a.pos, Buttons: a.buttons})
		}
	}

}
func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
func (a *adapter) SyncToggles(uint32) {} // intentionally not inferred from global OS locks
func (a *adapter) Close() error {
	var e error
	a.once.Do(func() {
		a.mu.Lock()
		if a.ownsControl {
			if a.digitizer != nil {
				a.digitizer.resetLocked()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			if a.sink != nil {
				for k := range a.held {
					_ = a.sink.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: k, Down: false})
				}
				if a.buttons != 0 {
					_ = a.sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: a.pos})
				}
				if r, ok := a.sink.(desktop.InputResetter); ok {
					_ = r.ResetInput(ctx)
				}
			}
			cancel()
			a.unicodeHigh = 0
			a.controller.Unlock()
			a.ownsControl = false
		}
		a.mu.Unlock()
		e = a.d.Close()
	})
	return e
}
