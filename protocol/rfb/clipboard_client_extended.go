package rfb

import (
	"context"
	"fmt"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/clipbitmap"
)

// ExtendedClipboardSupported reports receipt of the peer's public caps
// response, not just the optimistic SetEncodings advertisement.
func (c *Client) ExtendedClipboardSupported() bool {
	c.clipboardMu.Lock()
	defer c.clipboardMu.Unlock()
	return c.clipExtendedNegotiated && !c.clipboardClosed
}

// SetClipboard sends/announces caller-owned text and PNG. An extension peer
// may request data asynchronously; the caller must keep the normal stream
// reader running. Before negotiation, only compatible legacy text is sent.
func (c *Client) SetClipboard(ctx context.Context, content desktop.ClipboardContent) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := content.Validate(); e != nil {
		return e
	}
	if len(content.Text) > clipboardTextLimit(c.limits) {
		return desktop.ErrInvalidClipboard
	}
	if len(content.PNG) > 0 {
		// Reject malformed encoded images before advertising them. The
		// converter checks the raw byte budget before allocating pixels.
		if _, e := clipbitmap.PNGToDIBV5Limit(content.PNG, maxDIBClipboardBytes); e != nil {
			return e
		}
	}
	c.clipboardMu.Lock()
	if !c.clipboardEnabled || c.clipboardClosed {
		c.clipboardMu.Unlock()
		return desktop.ErrUnsupportedClipboard
	}
	extended, peer := c.clipExtendedNegotiated, c.clipPeer
	if extended {
		formats := availableClipFormats(content, c.limits)
		if len(content.PNG) > 0 && formats&clipDIB == 0 || content.Text != "" && formats&clipText == 0 {
			c.clipboardMu.Unlock()
			return desktop.ErrInvalidClipboard
		}
		if formats & ^peer.flags != 0 {
			c.clipboardMu.Unlock()
			return fmt.Errorf("%w: peer clipboard format unavailable", desktop.ErrUnsupportedClipboard)
		}
		c.clipLocal = content.Clone()
		c.clipLocalKnown = true
		c.clipboardMu.Unlock()
		x, ok := wireClipboardOffer(content, peer, c.limits)
		if !ok {
			return desktop.ErrUnsupportedClipboard
		}
		b, e := encodeExtendedClipboard(msgCutText, x, c.limits)
		if e != nil {
			return e
		}
		return c.send(b)
	}
	c.clipboardMu.Unlock()
	if len(content.PNG) > 0 {
		return fmt.Errorf("%w: extended clipboard not negotiated", desktop.ErrUnsupportedClipboard)
	}
	text, e := encodeCutText(content.Text, c.limits.MaxText)
	if e != nil {
		return fmt.Errorf("%w: %v", desktop.ErrUnsupportedClipboard, e)
	}
	c.clipboardMu.Lock()
	c.clipLocal = content.Clone()
	c.clipLocalKnown = true
	c.clipboardMu.Unlock()
	return c.send(writeLegacyCutText(msgCutText, text))
}
func (c *Client) handleExtendedClipboard(x clipExtended) error {
	if !c.clipExtendedRequested || !c.clipboardEnabled {
		return fmt.Errorf("rfb: unsolicited extended clipboard")
	}
	c.clipboardMu.Lock()
	if x.flags&clipCaps != 0 {
		caps := clipCapabilities()
		// Use classic CutText for servers advertising this profile. Some
		// of them reject a valid zlib stream on Provide.
		if x.flags == clipCaps|clipRequest|clipPeek|clipProvide|clipText && x.sizes[0] == 1<<20 {
			caps = clipExtended{flags: clipCaps}
		}
		c.clipExtendedNegotiated = caps.flags&clipFormats != 0
		c.clipPeer = x
		c.clipboardMu.Unlock()
		b, e := encodeExtendedClipboard(msgCutText, caps, c.limits)
		if e != nil {
			return e
		}
		return c.send(b)
	}
	if !c.clipExtendedNegotiated {
		capsReceived := c.clipPeer.flags&clipCaps != 0
		c.clipboardMu.Unlock()
		if capsReceived {
			// The peer may have sent an extension message before reading our
			// fallback reply. The decoder has already validated the message.
			return nil
		}
		return fmt.Errorf("rfb: extended clipboard before caps")
	}
	local, known, peer := c.clipLocal, c.clipLocalKnown, c.clipPeer
	c.clipboardMu.Unlock()
	var response clipExtended
	switch x.flags & clipActions {
	case clipNotify:
		formats := x.flags & clipSupportedFormats
		if formats == 0 || peer.flags&clipRequest == 0 {
			return nil
		}
		response.flags = clipRequest | formats
	case clipProvide:
		if x.flags&clipSupportedFormats != 0 {
			c.publishClipboardContent(x.content)
		}
		return nil
	case clipPeek, clipRequest:
		var formats uint32
		if known {
			formats = availableClipFormats(local, c.limits) & peer.flags & clipSupportedFormats
		}
		if x.flags&clipPeek != 0 {
			if peer.flags&clipNotify == 0 {
				return nil
			}
			response.flags = clipNotify | formats
		} else {
			if peer.flags&clipProvide == 0 {
				return nil
			}
			response = clipExtended{flags: clipProvide | (formats & x.flags), content: local}
		}
	default:
		return fmt.Errorf("rfb: unsupported extended clipboard action")
	}
	b, e := encodeExtendedClipboard(msgCutText, response, c.limits)
	if e != nil {
		return e
	}
	return c.send(b)
}
