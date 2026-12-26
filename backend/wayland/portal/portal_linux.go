//go:build linux && !android

// Package portal adapts the user-consented XDG Desktop Portal ScreenCast and
// RemoteDesktop interfaces to go-desktop. Native PipeWire video is consumed
// by a private pure-Go wire client over the portal-supplied FD.
//
// Actual GNOME/KDE compositor consent and capture require platform acceptance
// testing. Root SDK/CLI select this backend before attempting capture; a
// denied or failed portal session is never retried through another backend.
package portal

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/backend/wayland/portal/internal/pipewire"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
	"github.com/godbus/dbus/v5"
)

const (
	busName                           = "org.freedesktop.portal.Desktop"
	objectPath        dbus.ObjectPath = "/org/freedesktop/portal/desktop"
	ifaceSC                           = busName + ".ScreenCast"
	ifaceRD                           = busName + ".RemoteDesktop"
	ifaceRequest                      = busName + ".Request"
	ifaceSession                      = busName + ".Session"
	sourceMonitor     uint32          = 1
	sourceVirtual     uint32          = 4
	deviceKeyboard    uint32          = 1
	devicePointer     uint32          = 2
	deviceTouchscreen uint32          = 4
	cursorHidden      uint32          = 1
	cursorEmbedded    uint32          = 2
	cursorMetadata    uint32          = 4
)

// Deprecated: the native PipeWire client now owns deterministic teardown.
var ErrExperimental = errors.New("wayland portal: obsolete experimental restriction")

// ErrSelectThroughPortal is the desktop-wide native consent selection sentinel.
var ErrSelectThroughPortal = desktop.ErrDisplaySelectionRequired

type Options struct {
	// Deprecated: retained for source compatibility; no effect. Explicit use
	// of this backend still obtains the compositor consent UI.
	AllowExperimental bool
	AllowInput        bool
	AllowClipboard    bool // explicitly requests clipboard access through RemoteDesktop
	OptionalClipboard bool // allow capture if the requested clipboard access is unavailable
	// RestoreTokenPath enables persistent consent and stores the portal's
	// single-use token in a private file. An empty path or a clipboard-only RemoteDesktop
	// session uses ordinary consent.
	RestoreTokenPath  string
	MaxPixels         int
	ConsentTimeout    time.Duration
	FirstFrameTimeout time.Duration
	// ParentWindow is an optional portal parent window identifier supplied by
	// the integrating UI (e.g. wayland:<exported handle>). Empty is headless UI.
	ParentWindow string
	HideCursor   bool
	// RequireIndependentCursor rejects embedded or hidden cursor modes.
	RequireIndependentCursor bool
	// AllowHiddenCursorFallback keeps capture usable when no visible cursor mode is offered.
	AllowHiddenCursorFallback bool
}
type Provider struct{ opt Options }

func NewProvider(opt Options) *Provider {
	if opt.MaxPixels <= 0 {
		opt.MaxPixels = frame.DefaultMaxPixels
	}
	if opt.ConsentTimeout <= 0 {
		opt.ConsentTimeout = 2 * time.Minute
	}
	if opt.FirstFrameTimeout <= 0 {
		opt.FirstFrameTimeout = 10 * time.Second
	}
	return &Provider{opt: opt}
}
func (p *Provider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// No synthetic display list: screen IDs/resolutions are only disclosed in
	// Start after the user chooses a source. Caller opens with an empty Spec.
	return nil, ErrSelectThroughPortal
}
func prop(ctx context.Context, o dbus.BusObject, iface, name string) (uint32, error) {
	var v dbus.Variant
	if e := o.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, iface, name).Store(&v); e != nil {
		return 0, e
	}
	n, ok := v.Value().(uint32)
	if !ok {
		return 0, fmt.Errorf("portal: invalid property %s.%s", iface, name)
	}
	return n, nil
}
func caps(ctx context.Context, o dbus.BusObject, opt Options) (desktop.Capabilities, uint32, error) {
	sources, e := prop(ctx, o, ifaceSC, "AvailableSourceTypes")
	if e != nil {
		return desktop.Capabilities{}, 0, e
	}
	modes, e := prop(ctx, o, ifaceSC, "AvailableCursorModes")
	if e != nil {
		return desktop.Capabilities{}, 0, e
	}
	c := desktop.Capabilities{Capture: sources&(sourceMonitor|sourceVirtual) != 0, VirtualDisplay: sources&sourceVirtual != 0}
	mode, e := selectCursorMode(modes, opt)
	if e != nil {
		return c, 0, e
	}
	c.Cursor = mode == cursorMetadata
	if opt.AllowInput {
		dev, e := prop(ctx, o, ifaceRD, "AvailableDeviceTypes")
		if e != nil {
			return c, 0, e
		}
		c.Input = c.Capture && dev&(deviceKeyboard|devicePointer) == deviceKeyboard|devicePointer
		c.PhysicalKeys = c.Input
		c.TextInput = c.Input // NotifyKeyboardKeysym; compositor decides text semantics
		if c.Capture && dev&deviceTouchscreen != 0 {
			c.Digitizer.MaxTouches = portalMaxTouches
		}
	}
	if opt.AllowClipboard {
		version, e := prop(ctx, o, ifaceClipboard, "version")
		if e == nil && version >= 1 {
			c.Clipboard = c.Capture
		} else if !opt.OptionalClipboard {
			return c, 0, fmt.Errorf("portal: clipboard interface unavailable: %v", e)
		}
	}
	return c, mode, nil
}

// Keep negotiation separate from source selection so strict callers never
// accept an embedded fallback when they need a cursor side channel.
func selectCursorMode(modes uint32, opt Options) (uint32, error) {
	if opt.RequireIndependentCursor {
		if opt.HideCursor {
			return 0, fmt.Errorf("portal: independent and hidden cursor options conflict")
		}
		if modes&cursorMetadata == 0 {
			return 0, fmt.Errorf("portal: independent cursor metadata unavailable")
		}
		return cursorMetadata, nil
	}
	if opt.HideCursor {
		if modes&cursorHidden == 0 {
			return 0, fmt.Errorf("portal: hidden cursor unavailable")
		}
		return cursorHidden, nil
	}
	if modes&cursorMetadata != 0 {
		return cursorMetadata, nil
	}
	if modes&cursorEmbedded != 0 {
		return cursorEmbedded, nil
	}
	if opt.AllowHiddenCursorFallback && modes&cursorHidden != 0 {
		return cursorHidden, nil
	}
	return 0, fmt.Errorf("portal: no supported visible cursor mode")
}
func connectSessionBus() (*dbus.Conn, error) {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if address == "" {
		return nil, fmt.Errorf("portal: DBUS_SESSION_BUS_ADDRESS is not configured")
	}
	return dbus.Connect(address)
}
func (p *Provider) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	conn, e := connectSessionBus()
	if e != nil {
		return desktop.Capabilities{}, e
	}
	defer conn.Close()
	c, _, e := caps(ctx, conn.Object(busName, objectPath), p.opt)
	return c, e
}

type session struct {
	touchGranted                         bool
	conn                                 *dbus.Conn
	bus                                  dbus.BusObject
	handle                               dbus.ObjectPath
	signals                              chan *dbus.Signal
	closeOnce                            sync.Once
	clipboardRequested, clipboardGranted bool
	pendingClipboard                     []*dbus.Signal
}

func newSession(ctx context.Context) (*session, error) {
	conn, e := connectSessionBus()
	if e != nil {
		return nil, e
	}
	return sessionFromConn(ctx, conn)
}

func sessionFromConn(ctx context.Context, conn *dbus.Conn) (*session, error) {
	var e error
	s := &session{conn: conn, bus: conn.Object(busName, objectPath), signals: make(chan *dbus.Signal, 128)}
	conn.Signal(s.signals)
	for _, iface := range []string{ifaceRequest, ifaceSession} {
		if e = conn.AddMatchSignalContext(ctx, dbus.WithMatchSender(busName), dbus.WithMatchInterface(iface)); e != nil {
			s.close()
			return nil, e
		}
	}
	return s, nil
}
func token() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	} // OS entropy failure is fatal for secure handles.
	return "godesktop_" + hex.EncodeToString(b[:])
}
func requestPath(sender, tok string) dbus.ObjectPath {
	sender = strings.ReplaceAll(strings.TrimPrefix(sender, ":"), ".", "_")
	return dbus.ObjectPath(string(objectPath) + "/request/" + sender + "/" + tok)
}
func (s *session) closeRequest(path dbus.ObjectPath) {
	if !path.IsValid() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.conn.Object(busName, path).CallWithContext(ctx, ifaceRequest+".Close", 0).Err
}
func (s *session) request(ctx context.Context, method string, args ...any) (map[string]dbus.Variant, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("portal: missing request options")
	}
	options, ok := args[len(args)-1].(map[string]dbus.Variant)
	if !ok {
		return nil, fmt.Errorf("portal: invalid request options")
	}
	tok := token()
	options["handle_token"] = dbus.MakeVariant(tok)
	expected := requestPath(s.conn.Names()[0], tok)
	// A single session serializes setup requests. Signal match + buffering were
	// installed before the method call, so an immediate response is not lost.
	var got dbus.ObjectPath
	if e := s.bus.CallWithContext(ctx, method, 0, args...).Store(&got); e != nil {
		if ctx.Err() != nil {
			s.closeRequest(expected)
			return nil, ctx.Err()
		}
		return nil, e
	}
	if !got.IsValid() {
		return nil, fmt.Errorf("portal: invalid request path")
	}
	for {
		select {
		case <-ctx.Done():
			s.closeRequest(got)
			if ctx.Err() == context.DeadlineExceeded && (method == ifaceSC+".Start" || method == ifaceRD+".Start") {
				return nil, fmt.Errorf("portal: waiting for consent: %w: %w", desktop.ErrPermissionRequired, ctx.Err())
			}
			return nil, ctx.Err()
		case sig, ok := <-s.signals:
			if !ok {
				return nil, fmt.Errorf("portal: session bus closed")
			}
			if sig == nil {
				continue
			}
			if sig.Path == s.handle && sig.Name == ifaceSession+".Closed" {
				return nil, fmt.Errorf("portal: session revoked during setup")
			}
			if s.clipboardRequested && (sig.Name == ifaceClipboard+".SelectionOwnerChanged" || sig.Name == ifaceClipboard+".SelectionTransfer") {
				if handle, ok := clipboardSignalHandle(sig); ok && handle == s.handle {
					// Coalesce startup owner notifications, which can precede Start's response.
					if sig.Name == ifaceClipboard+".SelectionOwnerChanged" {
						for i := len(s.pendingClipboard) - 1; i >= 0; i-- {
							if s.pendingClipboard[i].Name == sig.Name {
								s.pendingClipboard = append(s.pendingClipboard[:i], s.pendingClipboard[i+1:]...)
							}
						}
					}
					if len(s.pendingClipboard) < 16 {
						s.pendingClipboard = append(s.pendingClipboard, sig)
					}
				}
				continue
			}
			if sig.Path != got || sig.Name != ifaceRequest+".Response" {
				continue
			}
			return parseResponse(sig.Body)
		}
	}
}
func parseResponse(body []any) (map[string]dbus.Variant, error) {
	if len(body) != 2 {
		return nil, fmt.Errorf("portal: malformed response")
	}
	code, ok := body[0].(uint32)
	if !ok {
		return nil, fmt.Errorf("portal: malformed response code")
	}
	switch code {
	case 1:
		return nil, fmt.Errorf("portal: user canceled selection: %w", desktop.ErrPermissionRequired)
	case 2:
		return nil, fmt.Errorf("portal: selection failed")
	case 0:
	default:
		return nil, fmt.Errorf("portal: response code %d", code)
	}
	props, ok := body[1].(map[string]dbus.Variant)
	if !ok {
		return nil, fmt.Errorf("portal: malformed response properties")
	}
	return props, nil
}
func parseHandle(res map[string]dbus.Variant) (dbus.ObjectPath, error) {
	var path dbus.ObjectPath
	switch h := res["session_handle"].Value().(type) {
	case string:
		path = dbus.ObjectPath(h)
	case dbus.ObjectPath:
		path = h
	}
	if !path.IsValid() || !strings.HasPrefix(string(path), string(objectPath)+"/session/") {
		return "", fmt.Errorf("portal: invalid session handle")
	}
	return path, nil
}

type streamDesc struct {
	Node       uint32
	Properties map[string]dbus.Variant
}

func parseStream(res map[string]dbus.Variant) (streamDesc, error) {
	var streams []streamDesc
	e := dbus.Store([]any{res["streams"].Value()}, &streams)
	if e != nil || len(streams) != 1 || streams[0].Node == 0 {
		return streamDesc{}, fmt.Errorf("portal: expected exactly one granted monitor stream: %v", e)
	}
	return streams[0], nil
}
func sizeOf(props map[string]dbus.Variant) image.Point {
	for _, name := range []string{"logical_size", "size"} {
		var pair struct{ X, Y int32 }
		v, ok := props[name]
		if !ok {
			continue
		}
		if e := dbus.Store([]any{v.Value()}, &pair); e == nil && pair.X > 0 && pair.Y > 0 {
			return image.Pt(int(pair.X), int(pair.Y))
		}
	}
	return image.Point{}
}
func (s *session) close() {
	s.closeOnce.Do(func() {
		if s.conn == nil {
			return
		}
		if s.handle.IsValid() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = s.conn.Object(busName, s.handle).CallWithContext(ctx, ifaceSession+".Close", 0).Err
			cancel()
		}
		_ = s.conn.Close()
	})
}
func (s *session) negotiate(ctx context.Context, opt Options, virtual bool) (_ streamDesc, _ uint32, err error) {
	capability, mode, e := caps(ctx, s.bus, opt)
	if e != nil {
		return streamDesc{}, 0, e
	}
	if virtual && !capability.VirtualDisplay {
		return streamDesc{}, 0, fmt.Errorf("portal: compositor does not advertise virtual sources")
	}
	if !virtual {
		types, e := prop(ctx, s.bus, ifaceSC, "AvailableSourceTypes")
		if e != nil {
			return streamDesc{}, 0, e
		}
		if types&sourceMonitor == 0 {
			return streamDesc{}, 0, fmt.Errorf("portal: monitor sources unavailable")
		}
	}
	if !capability.Capture {
		return streamDesc{}, 0, fmt.Errorf("portal: monitor capture unavailable")
	}
	if opt.AllowInput && !capability.Input {
		return streamDesc{}, 0, fmt.Errorf("portal: remote keyboard and pointer unavailable")
	}
	owner := ifaceSC
	if opt.AllowInput || capability.Clipboard {
		owner = ifaceRD
	}
	var persistence map[string]dbus.Variant
	if owner == ifaceSC || opt.AllowInput {
		persistence = restoreOptions(ctx, s.bus, owner, opt.RestoreTokenPath)
	}
	if _, restoring := persistence["restore_token"]; restoring {
		// A method error can echo its options. Do not expose the portal's error body.
		defer func() {
			var busError dbus.Error
			if errors.As(err, &busError) {
				_ = os.Remove(opt.RestoreTokenPath)
				err = errors.New("portal: session request failed")
			}
		}()
	}
	res, e := s.request(ctx, owner+".CreateSession", map[string]dbus.Variant{"session_handle_token": dbus.MakeVariant(token())})
	if e != nil {
		return streamDesc{}, 0, e
	}
	s.handle, e = parseHandle(res)
	if e != nil {
		return streamDesc{}, 0, e
	}
	if opt.AllowInput {
		types := deviceKeyboard | devicePointer
		if capability.Digitizer.MaxTouches > 0 {
			types |= deviceTouchscreen
		}
		options := map[string]dbus.Variant{"types": dbus.MakeVariant(types)}
		maps.Copy(options, persistence)
		_, e = s.request(ctx, ifaceRD+".SelectDevices", s.handle, options)
		if e != nil {
			return streamDesc{}, 0, e
		}
	}
	source := sourceMonitor
	if virtual {
		source = sourceVirtual
	}
	sources := map[string]dbus.Variant{"types": dbus.MakeVariant(source), "multiple": dbus.MakeVariant(false), "cursor_mode": dbus.MakeVariant(mode)}
	if owner == ifaceSC {
		maps.Copy(sources, persistence)
	}
	_, e = s.request(ctx, ifaceSC+".SelectSources", s.handle, sources)
	if e != nil {
		return streamDesc{}, 0, e
	}
	if capability.Clipboard {
		e = s.conn.AddMatchSignalContext(ctx, dbus.WithMatchSender(busName), dbus.WithMatchInterface(ifaceClipboard))
		if e == nil {
			e = s.bus.CallWithContext(ctx, ifaceClipboard+".RequestClipboard", 0, s.handle, map[string]dbus.Variant{}).Err
		}
		if e != nil && (!opt.OptionalClipboard || ctx.Err() != nil) {
			return streamDesc{}, 0, e
		}
		s.clipboardRequested = e == nil
	}
	res, e = s.request(ctx, owner+".Start", s.handle, opt.ParentWindow, map[string]dbus.Variant{})
	if e != nil {
		return streamDesc{}, 0, e
	}
	if opt.AllowInput {
		granted, _ := res["devices"].Value().(uint32)
		if granted&(deviceKeyboard|devicePointer) != deviceKeyboard|devicePointer {
			return streamDesc{}, 0, fmt.Errorf("portal: input not granted: %w", desktop.ErrPermissionRequired)
		}
		s.touchGranted = capability.Digitizer.MaxTouches > 0 && granted&deviceTouchscreen != 0
	}
	if s.clipboardRequested {
		s.clipboardGranted, _ = res["clipboard_enabled"].Value().(bool)
		if !s.clipboardGranted && !opt.OptionalClipboard {
			return streamDesc{}, 0, fmt.Errorf("portal: requested clipboard not granted")
		}
	}
	chosen, e := parseStream(res)
	if e != nil {
		return streamDesc{}, 0, e
	}
	if v, ok := chosen.Properties["source_type"]; ok {
		if typ, ok := v.Value().(uint32); !ok || typ != source {
			return streamDesc{}, 0, fmt.Errorf("portal: compositor returned a different source type")
		}
	}
	if next, ok := res["restore_token"].Value().(string); persistence != nil && ok && next != "" {
		saveRestoreToken(opt.RestoreTokenPath, next)
	}
	return chosen, mode, nil
}

// restoreOptions requests persistence only when the session's owning portal
// supports it. The portal prompts normally if a stored token is stale.
func restoreOptions(ctx context.Context, bus dbus.BusObject, owner, path string) map[string]dbus.Variant {
	if path == "" {
		return nil
	}
	minimum := uint32(4) // ScreenCast persistence starts at version 4.
	if owner == ifaceRD {
		minimum = 2
	}
	if version, e := prop(ctx, bus, owner, "version"); e != nil || version < minimum {
		return nil
	}
	options := map[string]dbus.Variant{"persist_mode": dbus.MakeVariant(uint32(2))}
	if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
		if saved, e := os.ReadFile(path); e == nil && len(saved) != 0 && utf8.Valid(saved) && bytes.IndexByte(saved, 0) < 0 {
			options["restore_token"] = dbus.MakeVariant(string(saved))
		}
	}
	return options
}

// saveRestoreToken atomically replaces the single-use token with a 0600 file.
// File failures do not revoke an already granted session.
func saveRestoreToken(path, value string) {
	f, e := os.CreateTemp(filepath.Dir(path), ".portal-restore-*")
	if e != nil {
		return
	}
	defer os.Remove(f.Name())
	_, e = f.WriteString(value)
	closeErr := f.Close()
	if e == nil && closeErr == nil {
		_ = os.Rename(f.Name(), path)
	}
}

func (p *Provider) Open(ctx context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	if !spec.Target.Empty() {
		return nil, desktop.ErrUnsupportedTarget
	}
	if spec.DisplayID != "" {
		return nil, ErrSelectThroughPortal
	}
	if spec.Size != (image.Point{}) {
		return nil, fmt.Errorf("portal: explicit output size/resizing not exposed by ScreenCast")
	}
	setup, cancel := context.WithTimeout(ctx, p.opt.ConsentTimeout)
	defer cancel()
	s, e := newSession(setup)
	if e != nil {
		return nil, e
	}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	chosen, mode, e := s.negotiate(setup, p.opt, spec.Virtual)
	if e != nil {
		return nil, e
	}
	if p.opt.AllowInput && sizeOf(chosen.Properties) == (image.Point{}) {
		return nil, fmt.Errorf("portal: compositor did not disclose stream logical dimensions; cannot safely map pointer input")
	}
	fd, e := s.callFD(setup, ifaceSC+".OpenPipeWireRemote", s.handle, map[string]dbus.Variant{})
	if e != nil {
		return nil, e
	}
	d := &captured{session: s, store: framestore.NewStore(p.opt.MaxPixels), max: p.opt.MaxPixels, logical: sizeOf(chosen.Properties), node: chosen.Node, cursorMode: mode, cursorChange: make(chan struct{}), done: make(chan struct{}), stop: make(chan struct{}), failed: make(chan struct{})}
	// ConnectVideoFD owns fd, even on error. PipeWire callback frames borrow
	// native memory and must be copied before return.
	d.stream, e = pipewire.ConnectVideoFD(fd, chosen.Node, d.onFrame)
	if e != nil {
		return nil, e
	}
	d.clip = newClipboard(s)
	go d.monitor()
	first, cancelFirst := context.WithTimeout(ctx, p.opt.FirstFrameTimeout)
	defer cancelFirst()
	if _, _, e = d.store.Snapshot(first); e != nil {
		d.Close()
		ok = true
		return nil, fmt.Errorf("portal: first PipeWire frame: %w", e)
	}
	ok = true
	if p.opt.AllowInput {
		return &controlled{captured: d, keys: make(map[keyEvent]bool)}, nil
	}
	return d, nil
}

type stream interface {
	Close() error
	Err() error
	Done() <-chan struct{}
}
type captured struct {
	session *session
	stream  stream
	clip    *clipboardBackend
	store   *framestore.Store
	max     int
	// size, pixel and cursor callbacks are shared with readers; callback
	// serialization is guaranteed by the private PipeWire stream.
	mu                 sync.Mutex
	size, logical      image.Point
	geometryRevision   uint64
	node, cursorMode   uint32
	patch              []byte
	cursor             desktop.Cursor
	cursorChange       chan struct{}
	failure            error
	once               sync.Once
	done, stop, failed chan struct{}
	streamOnce         sync.Once
	streamErr          error
}

func (d *captured) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return d.store.Snapshot(ctx)
}
func (d *captured) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return d.store.PixelSnapshot(ctx)
}
func (d *captured) fail(e error) {
	d.store.Fail(e)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failure == nil {
		d.failure = e
		close(d.cursorChange)
		close(d.failed)
	}
}
func (d *captured) monitor() {
	defer close(d.done)
	defer d.session.close()
	defer d.closeStream()
	defer d.clip.close()
	for {
		select {
		case <-d.stop:
			return
		case <-d.failed:
			return
		case sig, ok := <-d.session.signals:
			if !ok {
				d.fail(fmt.Errorf("portal: bus closed"))
				return
			}
			if sig != nil && sig.Path == d.session.handle && sig.Name == ifaceSession+".Closed" {
				d.fail(fmt.Errorf("portal: session revoked"))
				return
			}
			d.clip.signal(sig)
		case <-d.stream.Done():
			e := d.stream.Err()
			if e == nil {
				e = fmt.Errorf("portal: PipeWire stream ended")
			}
			d.fail(e)
			return
		}
	}
}
func (d *captured) closeStream() error {
	d.streamOnce.Do(func() { d.streamErr = d.stream.Close() })
	return d.streamErr
}
func (d *captured) Close() error {
	d.once.Do(func() {
		d.fail(errors.New("portal: desktop closed"))
		close(d.stop)
		d.clip.close()
		_ = d.closeStream()
		d.session.close()
		<-d.done
	})
	return d.streamErr
}

var _ desktop.Provider = (*Provider)(nil)
