package rfb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/hostwake"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// Classic RFB CutText has ISO-8859-1 semantics. Unicode and PNG use
// the negotiated Extended Clipboard. The client can opt into a receive-only
// UTF-8 fallback for servers that use UTF-8 in classic CutText.
func encodeCutText(text string, max int) ([]byte, error) {
	if !utf8.ValidString(text) {
		return nil, desktop.ErrInvalidClipboard
	}
	b := make([]byte, 0, min(max, len(text)))
	for _, r := range text {
		if r > 255 || len(b) == max {
			return nil, fmt.Errorf("rfb: clipboard text not representable as bounded ISO-8859-1")
		}
		b = append(b, byte(r))
	}
	return b, nil
}
func decodeCutText(text string) (string, error) {
	var s strings.Builder
	s.Grow(len(text))
	for i := 0; i < len(text); i++ {
		s.WriteRune(rune(text[i]))
	}
	return s.String(), nil
}

func writeServerCutText(w io.Writer, b []byte) error {
	var h [8]byte
	h[0] = 3
	wire.Put32(h[4:], uint32(len(b)))
	if e := wire.Write(w, h[:]); e != nil {
		return e
	}
	return wire.Write(w, b)
}

type clipboardWireState struct {
	seq               uint64
	lastRemote        desktop.ClipboardContent
	hasRemote         bool
	started, extended bool
	peer              clipExtended
}

func writeLegacyCutText(kind byte, text []byte) []byte {
	b := make([]byte, 8+len(text))
	b[0] = kind
	wire.Put32(b[4:], uint32(len(text)))
	copy(b[8:], text)
	return b
}
func (s *clipboardWireState) negotiate(enc []int32, cfg ServerConfig, l Limits, receiveFormats uint32) ([]byte, error) {
	s.started = true
	extended := false
	for _, v := range enc {
		if v == EncodingExtendedClipboard {
			extended = true
			break
		}
	}
	s.extended = extended && !cfg.DisableExtendedClipboard && cfg.AllowClipboard
	s.seq = 0
	if !s.extended {
		return nil, nil
	}
	s.peer = clipDefaultClientCaps()
	caps := clipCapabilities()
	caps.flags = (caps.flags &^ clipFormats) | receiveFormats
	return encodeExtendedClipboard(3, caps, l)
}
func (s *clipboardWireState) scan(ctx context.Context, p desktop.ClipboardSource, cfg ServerConfig, l Limits) ([]byte, <-chan struct{}, error) {
	if p == nil {
		return nil, nil, nil
	}
	snap, ch, e := p.ClipboardSnapshot(ctx)
	if e != nil {
		return nil, nil, nil
	}
	if snap.Sequence == 0 || snap.Sequence == s.seq {
		return nil, ch, nil
	}
	s.seq = snap.Sequence
	if snap.Content.Validate() != nil {
		return nil, ch, nil
	}
	if s.hasRemote {
		match := clipEqual(s.lastRemote, snap.Content)
		s.hasRemote = false
		s.lastRemote = desktop.ClipboardContent{}
		if match {
			return nil, ch, nil
		}
	}
	if s.extended {
		x, ok := wireClipboardOffer(snap.Content, s.peer, l)
		if !ok {
			return nil, ch, nil
		}
		b, e := encodeExtendedClipboard(3, x, l)
		if e != nil && x.flags&clipProvide != 0 && x.flags&clipDIB != 0 {
			x.flags &^= clipDIB
			if x.flags&clipSupportedFormats == 0 {
				return nil, ch, nil
			}
			b, e = encodeExtendedClipboard(3, x, l)
		}
		return b, ch, e
	}
	if snap.Content.Text == "" && len(snap.Content.PNG) > 0 {
		return nil, ch, nil
	}
	b, e := encodeCutText(snap.Content.Text, clipboardTextLimit(l))
	if e != nil {
		return nil, ch, nil
	}
	return writeLegacyCutText(3, b), ch, nil
}

func (s *Server) clipboardReceiveFormats() uint32 {
	if _, ok := s.source.(desktop.ClipboardSink); ok {
		return clipSupportedFormats
	}
	if _, ok := s.source.(desktop.InputSink); ok {
		return clipText
	}
	return 0
}

func (s *Server) applyClipboardValue(ctx context.Context, state *inputState, content desktop.ClipboardContent) (bool, error) {
	if !s.cfg.AllowClipboard || content.Validate() != nil {
		return false, nil
	}
	sink, sok := s.source.(desktop.ClipboardSink)
	fallback, fok := s.source.(desktop.InputSink)
	if !sok && (!fok || len(content.PNG) > 0) {
		return false, nil
	}
	acquired := false
	if !state.owner {
		if !s.controller.TryLock() {
			return false, nil
		}
		state.owner = true
		acquired = true
	}
	var err error
	if sok {
		err = sink.SetClipboard(ctx, content)
	} else {
		err = fallback.Input(ctx, desktop.Event{Kind: desktop.Clipboard, Text: content.Text})
	}
	if err != nil {
		if acquired {
			state.owner = false
			s.controller.Unlock()
		}
		if errors.Is(err, desktop.ErrUnsupportedInput) || errors.Is(err, desktop.ErrUnsupportedClipboard) || errors.Is(err, desktop.ErrControlBusy) || errors.Is(err, desktop.ErrInvalidClipboard) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
func (s *Server) handleClipboard(ctx context.Context, state *clipboardWireState, input *inputState, m clientMessage, p desktop.ClipboardSource) ([]byte, bool, error) {
	if !s.cfg.AllowClipboard {
		return nil, false, nil
	}
	apply := func(content desktop.ClipboardContent) ([]byte, bool, error) {
		ok, e := s.applyClipboardValue(ctx, input, content)
		if ok {
			state.lastRemote = content.Clone()
			state.hasRemote = true
		}
		return nil, ok, e
	}
	if m.clipboard == nil {
		text, e := decodeCutText(m.event.Text)
		if e != nil {
			return nil, false, nil
		}
		return apply(desktop.ClipboardContent{Text: text})
	}
	if !state.extended {
		return nil, false, fmt.Errorf("rfb: unnegotiated extended clipboard")
	}
	x := *m.clipboard
	if x.flags&clipCaps != 0 {
		previous := state.peer
		state.peer = x
		// Most clients send caps in response to ours immediately. Avoid
		// issuing a duplicate Notify in that case: noVNC clears its own
		// pending local clipboard on every received Provide.
		rescan := state.seq == 0
		if p != nil {
			if snap, _, e := p.ClipboardSnapshot(ctx); e == nil && snap.Sequence != 0 {
				formats := availableClipFormats(snap.Content, s.limits)
				if formats&previous.flags != formats&x.flags ||
					(previous.flags&clipNotify == 0 && x.flags&clipNotify != 0) {
					rescan = true
				}
			}
		}
		if rescan {
			state.seq = 0
		}
		return nil, rescan, nil
	}
	var response clipExtended
	switch x.flags & clipActions {
	case clipNotify:
		formats := x.flags & s.clipboardReceiveFormats()
		if formats == 0 || state.peer.flags&clipRequest == 0 {
			return nil, false, nil
		}
		response.flags = clipRequest | formats
	case clipProvide:
		if x.flags&clipSupportedFormats == 0 || x.flags&clipSupportedFormats & ^s.clipboardReceiveFormats() != 0 {
			return nil, false, nil
		}
		return apply(x.content)
	case clipPeek, clipRequest:
		var local desktop.ClipboardContent
		var formats uint32
		if p != nil {
			if snap, _, e := p.ClipboardSnapshot(ctx); e == nil && snap.Sequence != 0 && snap.Content.Validate() == nil {
				local = snap.Content
				formats = availableClipFormats(local, s.limits) & state.peer.flags & clipSupportedFormats
			}
		}
		if x.flags&clipPeek != 0 {
			if state.peer.flags&clipNotify == 0 {
				return nil, false, nil
			}
			response.flags = clipNotify | formats
		} else {
			if state.peer.flags&clipProvide == 0 {
				return nil, false, nil
			}
			response = clipExtended{flags: clipProvide | (formats & x.flags), content: local}
		}
	default:
		return nil, false, fmt.Errorf("rfb: unsupported extended clipboard action")
	}
	b, e := encodeExtendedClipboard(3, response, s.limits)
	// The local native source may hold a malformed or newly unsupported
	// encoded image. Never disconnect an otherwise good viewer merely
	// because its local clipboard request cannot be represented as DIBv5.
	if e != nil && response.flags&clipProvide != 0 && response.flags&clipDIB != 0 {
		response.flags &^= clipDIB
		b, e = encodeExtendedClipboard(3, response, s.limits)
	}
	return b, false, e
}

// ClipboardSnapshot exposes inbound server text independently of screen data.
// Run or ReadUpdate must own the stream reader. A clipboard-only update closes
// the channel without forcing a new framebuffer or callback.
func (c *Client) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return desktop.ClipboardSnapshot{}, nil, e
	}
	c.clipboardMu.Lock()
	defer c.clipboardMu.Unlock()
	if !c.clipboardEnabled || c.clipboardClosed {
		return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
	}
	snap := c.clipboard
	snap.Content = snap.Content.Clone()
	return snap, c.clipboardChanged, nil
}
func (c *Client) publishClipboard(text string) {
	if !c.clipboardEnabled {
		return
	}
	if c.legacyClipboardUTF8Fallback && utf8.ValidString(text) {
		c.publishClipboardContent(desktop.ClipboardContent{Text: text})
		return
	}
	decoded, e := decodeCutText(text)
	if e != nil {
		return
	}
	c.publishClipboardContent(desktop.ClipboardContent{Text: decoded})
}
func (c *Client) publishClipboardContent(content desktop.ClipboardContent) {
	if !c.clipboardEnabled || content.Validate() != nil {
		return
	}
	c.clipboardMu.Lock()
	defer c.clipboardMu.Unlock()
	if c.clipboardClosed {
		return
	}
	if c.clipboard.Sequence != 0 && clipEqual(c.clipboard.Content, content) {
		return
	}
	c.clipboard.Sequence++
	c.clipboard.Content = content.Clone()
	close(c.clipboardChanged)
	c.clipboardChanged = make(chan struct{})
	hostwake.Signal(c.metadataWake)
}
func (c *Client) closeClipboard() {
	c.clipboardMu.Lock()
	defer c.clipboardMu.Unlock()
	if c.clipboardEnabled && !c.clipboardClosed {
		close(c.clipboardChanged)
	}
	c.clipboardClosed = true
	c.clipLocal = desktop.ClipboardContent{}
	c.clipLocalKnown = false
	c.clipboard = desktop.ClipboardSnapshot{}
}
