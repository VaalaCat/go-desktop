package rfb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

const (
	// EncodingQEMUExtendedKeyEvent is the published QEMU RFB pseudo-encoding.
	EncodingQEMUExtendedKeyEvent int32 = -258
	// EncodingGoDesktopTypeText is an unregistered, private opt-in extension ("GDT1").
	// Standard RFB has no whole UTF-8 native text injection operation.
	EncodingGoDesktopTypeText int32 = 0x47445431
	msgQEMU                   byte  = 255
	msgGoDesktopTypeText      byte  = 244 // IANA unassigned at implementation; private pair only
	maxTypeTextBytes                = 64 << 10
	maxPendingText                  = 32
)

var (
	ErrTypeTextNotNegotiated = errors.New("rfb: native UTF-8 text extension not negotiated")
	ErrInputReadOnly         = errors.New("rfb: viewer is read-only")
	ErrInvalidTypeText       = errors.New("rfb: invalid or over-limit UTF-8 text")
	ErrRemoteTypeText        = errors.New("rfb: native text injection failed remotely; text may have been partially applied")
)

type textStatus byte

const (
	textOK textStatus = iota
	textUnsupported
	textDenied
	textBusy
	textInvalid
	textFailed
	textCancelled
	textTimeout
)

func (s textStatus) err() error {
	switch s {
	case textOK:
		return nil
	case textUnsupported:
		return desktop.ErrUnsupportedInput
	case textDenied:
		return ErrInputReadOnly
	case textBusy:
		return desktop.ErrControlBusy
	case textInvalid:
		return ErrInvalidTypeText
	case textFailed:
		return ErrRemoteTypeText
	case textCancelled:
		return context.Canceled
	case textTimeout:
		return context.DeadlineExceeded
	default:
		return fmt.Errorf("rfb: unknown native text response status %d", s)
	}
}

type clientPhysicalRoute struct {
	extended        bool
	keysym, keycode uint32
}
type keyboardClient struct {
	physicalRequested, textRequested bool
	physicalSupported, textSupported atomic.Bool
	physicalMu                       sync.Mutex
	held                             map[desktop.KeyUsage]clientPhysicalRoute
	textMu                           sync.Mutex
	nextID                           uint32
	pending                          map[uint32]chan error
	closed                           bool
}

func (c *Client) ExtendedKeyEvents() bool { return c.keyboard.physicalSupported.Load() }
func (c *Client) TypeTextSupported() bool { return c.keyboard.textSupported.Load() }

// SendPhysicalKey prefers negotiated QEMU XT keycodes. If the server has not
// acknowledged support or the HID usage cannot be mapped, the supplied keysym
// is the ordinary RFB fallback; an unknown/zero keysym is not guessed.
// The accepted down-event route and keysym are retained through release.
func (c *Client) SendPhysicalKey(usage desktop.KeyUsage, keysym uint32, down bool) error {
	if usage == 0 {
		if keysym == 0 {
			return desktop.ErrUnsupportedInput
		}
		return c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: keysym, Down: down})
	}
	k := &c.keyboard
	k.physicalMu.Lock()
	defer k.physicalMu.Unlock()
	if c.ctx != nil && c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	route, held := k.held[usage]
	if !held {
		if down && len(k.held) >= 512 {
			return desktop.ErrControlBusy
		}
		code, ok := QEMUKeycodeForHID(usage)
		if ok && k.physicalSupported.Load() {
			route = clientPhysicalRoute{extended: true, keysym: keysym, keycode: code}
		} else {
			if keysym == 0 {
				return desktop.ErrUnsupportedInput
			}
			route.keysym = keysym
		}
	}
	var e error
	if route.extended {
		var b [12]byte
		b[0] = msgQEMU
		if down {
			wire.Put16(b[2:], 1)
		}
		wire.Put32(b[4:], route.keysym)
		wire.Put32(b[8:], route.keycode)
		e = c.send(b[:])
	} else {
		e = c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: route.keysym, Down: down})
	}
	if e != nil {
		return e
	}
	if down {
		if k.held == nil {
			k.held = make(map[desktop.KeyUsage]clientPhysicalRoute)
		}
		k.held[usage] = route
	} else {
		delete(k.held, usage)
	}
	return nil
}
func (c *Client) KeyPhysical(ctx context.Context, usage desktop.KeyUsage, down bool) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	return c.SendPhysicalKey(usage, 0, down)
}

// handleKeyboardAck handles zero-payload pseudo rectangles; QEMU commonly
// sends framebuffer-sized geometry rather than 0x0. Geometry is not pixels.
func (c *Client) handleKeyboardAck(enc int32, x, y, w, h int) (bool, error) {
	k := &c.keyboard
	switch enc {
	case EncodingQEMUExtendedKeyEvent:
		if !k.physicalRequested {
			return true, fmt.Errorf("rfb: unsolicited QEMU keyboard notification")
		}
		k.physicalSupported.Store(true)
	case EncodingGoDesktopTypeText:
		if !k.textRequested || x != 0 || y != 0 || w != 0 || h != 0 {
			return true, fmt.Errorf("rfb: invalid private native text notification")
		}
		k.textSupported.Store(true)
	default:
		return false, nil
	}
	return true, nil
}
func textLimit(l Limits) int {
	n := l.MaxText
	if n <= 0 || n > maxTypeTextBytes {
		n = maxTypeTextBytes
	}
	return n
}
func validTypeText(text string, l Limits) bool {
	return len(text) <= textLimit(l) && utf8.ValidString(text)
}
func (c *Client) closeKeyboard() {
	k := &c.keyboard
	k.textMu.Lock()
	defer k.textMu.Unlock()
	k.closed = true
	for id, ch := range k.pending {
		ch <- io.ErrClosedPipe
		delete(k.pending, id)
	}
}
func (c *Client) registerText() (uint32, chan error, error) {
	k := &c.keyboard
	k.textMu.Lock()
	defer k.textMu.Unlock()
	if k.closed {
		return 0, nil, io.ErrClosedPipe
	}
	if len(k.pending) >= maxPendingText {
		return 0, nil, desktop.ErrControlBusy
	}
	if k.pending == nil {
		k.pending = make(map[uint32]chan error)
	}
	for {
		k.nextID++
		if k.nextID == 0 {
			continue
		}
		if k.pending[k.nextID] == nil {
			break
		}
	}
	id := k.nextID
	ch := make(chan error, 1)
	k.pending[id] = ch
	return id, ch, nil
}
func (c *Client) forgetText(id uint32) {
	k := &c.keyboard
	k.textMu.Lock()
	delete(k.pending, id)
	k.textMu.Unlock()
}

// TypeText requests the remote native TextSink and waits for its explicit
// outcome. Run/ReadUpdate (or their native-surface versions) must be reading
// concurrently; do not call this blocking method on the render callback.
// Canceling after an attempted write closes the owned stream to stop remote
// injection and release control; no clipboard fallback, automatic retry or
// claimed all-or-nothing text insertion.
func (c *Client) TypeText(ctx context.Context, text string) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if !c.TypeTextSupported() {
		return ErrTypeTextNotNegotiated
	}
	if !validTypeText(text, c.limits) {
		return ErrInvalidTypeText
	}
	id, ch, e := c.registerText()
	if e != nil {
		return e
	}
	b := make([]byte, 16+len(text))
	b[0] = msgGoDesktopTypeText
	b[1] = 1
	wire.Put32(b[4:], uint32(EncodingGoDesktopTypeText))
	wire.Put32(b[8:], id)
	wire.Put32(b[12:], uint32(len(text)))
	copy(b[16:], text)
	if e = ctx.Err(); e != nil {
		c.forgetText(id)
		return e
	}
	cancel := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer cancel()
	if e = c.send(b); e != nil {
		c.forgetText(id)
		_ = c.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return e
	}
	select {
	case e = <-ch:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return e
	case <-ctx.Done():
		_ = c.conn.Close()
		return ctx.Err()
	}
}
func (c *Client) readTextResponse() error {
	if !c.TypeTextSupported() {
		return fmt.Errorf("rfb: unsolicited private native text response")
	}
	var p [11]byte
	if e := wire.Read(c.read, p[:]); e != nil {
		return e
	}
	if p[1] != 0 || p[2] != 0 || wire.U32(p[3:]) != uint32(EncodingGoDesktopTypeText) {
		return fmt.Errorf("rfb: invalid native text response header")
	}
	status := textStatus(p[0])
	if status > textTimeout {
		return fmt.Errorf("rfb: invalid native text result")
	}
	id := wire.U32(p[7:])
	k := &c.keyboard
	k.textMu.Lock()
	defer k.textMu.Unlock()
	ch := k.pending[id]
	if ch == nil {
		if k.closed {
			return io.ErrClosedPipe
		}
		return fmt.Errorf("rfb: unknown native text request ID")
	}
	delete(k.pending, id)
	ch <- status.err()
	return nil
}
func writeTextResponse(w *bufio.Writer, id uint32, status textStatus) error {
	var b [12]byte
	b[0] = msgGoDesktopTypeText
	b[1] = byte(status)
	wire.Put32(b[4:], uint32(EncodingGoDesktopTypeText))
	wire.Put32(b[8:], id)
	if e := wire.Write(w, b[:]); e != nil {
		return e
	}
	return w.Flush()
}
func readKeyboardMessage(r io.Reader, m *clientMessage, l Limits) error {
	switch m.kind {
	case msgQEMU:
		var h [11]byte
		if e := wire.Read(r, h[:]); e != nil {
			return e
		}
		if h[0] != 0 {
			return fmt.Errorf("rfb: unsupported QEMU client subtype %d", h[0])
		}
		m.event = desktop.Event{Kind: desktop.Key, Down: wire.U16(h[1:]) != 0, Keysym: wire.U32(h[3:])}
		m.keycode = wire.U32(h[7:])
		if m.keycode == 0 || m.keycode >= 255 || m.keycode == 127 || m.keycode == 128 {
			return fmt.Errorf("rfb: invalid QEMU XT make-keycode")
		}
		return nil
	case msgGoDesktopTypeText:
		var h [15]byte
		if e := wire.Read(r, h[:]); e != nil {
			return e
		}
		if h[0] != 1 || h[1] != 0 || h[2] != 0 || wire.U32(h[3:]) != uint32(EncodingGoDesktopTypeText) {
			return fmt.Errorf("rfb: invalid private native text request")
		}
		m.textID = wire.U32(h[7:])
		n := wire.U32(h[11:])
		if m.textID == 0 {
			return fmt.Errorf("rfb: invalid native text request ID")
		}
		// Bound the wire allocation absolutely. A configured server limit
		// below the protocol bound can reject a well-framed request with an
		// explicit status after reading it, without closing the connection.
		if n > maxTypeTextBytes {
			return ErrInvalidTypeText
		}
		data := make([]byte, int(n))
		if e := wire.Read(r, data); e != nil {
			return e
		}
		m.typeText = string(data)
		return nil
	}
	return fmt.Errorf("rfb: unexpected keyboard message")
}

type serverPhysicalRoute struct {
	usage    desktop.KeyUsage
	keysym   uint32
	physical bool
}

func (s *Server) negotiateKeyboard(ctx context.Context, state *inputState, encodings []int32, conn io.Closer, w *bufio.Writer) error {
	if s.cfg.ReadOnly {
		return nil
	}
	_, physicalOK := s.source.(desktop.PhysicalKeySink)
	_, textOK := s.source.(desktop.TextSink)
	if target, ok := s.source.(desktop.TargetSource); ok {
		meta, e := target.CurrentTarget(ctx)
		if e != nil {
			return e
		}
		physicalOK = physicalOK && meta.Input.PhysicalKeys
		textOK = textOK && meta.Input.Text
	}
	physical, text := false, false
	for _, enc := range encodings {
		if enc == EncodingQEMUExtendedKeyEvent && physicalOK && !state.physicalNegotiated {
			physical = true
		}
		if enc == EncodingGoDesktopTypeText && s.cfg.AllowTypeText && textOK && !state.textNegotiated {
			text = true
		}
	}
	if !physical && !text {
		return nil
	}
	// Both negotiations acknowledge with empty pseudo-rectangles; standard
	// peers never receive the private encoding unless they explicitly ask.
	// Separate single-rectangle acknowledgements also work with a peer
	// configured to accept only one rectangle per update.
	if e := s.timedWrite(conn, func() error {
		for _, ack := range []struct {
			send bool
			enc  int32
		}{{physical, EncodingQEMUExtendedKeyEvent}, {text, EncodingGoDesktopTypeText}} {
			if !ack.send {
				continue
			}
			header := [4]byte{0, 0, 0, 1}
			if e := wire.Write(w, header[:]); e != nil {
				return e
			}
			h := rectHeader(image.Rectangle{}, ack.enc)
			if e := wire.Write(w, h[:]); e != nil {
				return e
			}
		}
		return w.Flush()
	}); e != nil {
		return e
	}
	if physical {
		state.physicalNegotiated = true
	}
	if text {
		state.textNegotiated = true
	}
	return nil
}
func normalizeQEMU(code uint32) uint32 {
	if code == 0xb7 {
		return 0x54
	}
	return code
}
func (s *Server) applyPhysical(ctx context.Context, state *inputState, m clientMessage, bounds image.Rectangle) error {
	if !state.physicalNegotiated {
		return fmt.Errorf("rfb: QEMU extended key event not negotiated")
	}
	if s.cfg.ReadOnly {
		return nil
	}
	code := normalizeQEMU(m.keycode)
	route, held := state.physicalRoutes[code]
	if !held && !m.event.Down {
		return nil
	} // never release another session's key
	if !held {
		key, known := HIDForQEMUKeycode(code)
		route = serverPhysicalRoute{usage: key, keysym: m.event.Keysym, physical: known}
	}
	acquired := false
	if !state.owner {
		if !s.controller.TryLock() {
			return nil
		}
		state.owner = true
		acquired = true
	}
	fail := func(e error) error {
		if acquired {
			if reset, ok := s.source.(desktop.InputResetter); ok {
				resetCtx, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
				_ = reset.ResetInput(resetCtx)
				stop()
			}
			state.owner = false
			s.controller.Unlock()
		}
		if errors.Is(e, desktop.ErrUnsupportedInput) || errors.Is(e, desktop.ErrControlBusy) {
			return nil
		}
		return e
	}
	if route.physical {
		sink, ok := s.source.(desktop.PhysicalKeySink)
		if ok {
			e := sink.KeyPhysical(ctx, route.usage, m.event.Down)
			if e == nil {
				if state.physicalRoutes == nil {
					state.physicalRoutes = make(map[uint32]serverPhysicalRoute)
				}
				if m.event.Down {
					state.physicalRoutes[code] = route
				} else {
					delete(state.physicalRoutes, code)
				}
				return nil
			}
			// Only an explicitly unsupported first down may fall back. A release
			// must use its accepted down route, never type a different character.
			if held || !errors.Is(e, desktop.ErrUnsupportedInput) || route.keysym == 0 {
				return fail(e)
			}
		}
		route.physical = false
	}
	if route.keysym == 0 {
		return fail(desktop.ErrUnsupportedInput)
	}
	sink, ok := s.source.(desktop.InputSink)
	if !ok {
		return fail(desktop.ErrUnsupportedInput)
	}
	e := desktop.Event{Kind: desktop.Key, Keysym: route.keysym, Down: m.event.Down}
	if err := sink.Input(ctx, e); err != nil {
		return fail(err)
	}
	if state.physicalRoutes == nil {
		state.physicalRoutes = make(map[uint32]serverPhysicalRoute)
	}
	if m.event.Down {
		state.physicalRoutes[code] = route
		state.pressed[route.keysym] = true
	} else {
		delete(state.physicalRoutes, code)
		delete(state.pressed, route.keysym)
	}
	return nil
}
func (s *Server) applyTypeText(ctx context.Context, state *inputState, m clientMessage) (textStatus, error) {
	if !state.textNegotiated {
		return textDenied, fmt.Errorf("rfb: private native UTF-8 text not negotiated")
	}
	if s.cfg.ReadOnly || !s.cfg.AllowTypeText {
		return textDenied, nil
	}
	if !validTypeText(m.typeText, s.limits) {
		return textInvalid, nil
	}
	sink, ok := s.source.(desktop.TextSink)
	if !ok {
		return textUnsupported, nil
	}
	// Native text cannot safely be injected with an existing held modifier/key
	// or mouse drag. The protocol does not silently release another action.
	if len(state.pressed) > 0 || len(state.physicalRoutes) > 0 || state.buttons != 0 {
		return textBusy, nil
	}
	acquired := false
	if !state.owner {
		if !s.controller.TryLock() {
			return textBusy, nil
		}
		state.owner = true
		acquired = true
	}
	timeout := s.cfg.TypeTextTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	e := sink.TypeText(bounded, m.typeText)
	cancel()
	if e == nil {
		return textOK, nil
	}
	// Backend text injection can fail after transient synthesized key-downs.
	// Reset only this session's state, and do not grant control on rejection.
	if r, ok := s.source.(desktop.InputResetter); ok {
		resetCtx, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
		_ = r.ResetInput(resetCtx)
		stop()
	}
	if acquired {
		state.owner = false
		s.controller.Unlock()
	}
	switch {
	case errors.Is(e, desktop.ErrUnsupportedInput):
		return textUnsupported, nil
	case errors.Is(e, desktop.ErrControlBusy):
		return textBusy, nil
	case errors.Is(e, context.Canceled):
		return textCancelled, nil
	case errors.Is(e, context.DeadlineExceeded):
		return textTimeout, nil
	default:
		return textFailed, nil
	}
}

var _ desktop.PhysicalKeySink = (*Client)(nil)
var _ desktop.TextSink = (*Client)(nil)
