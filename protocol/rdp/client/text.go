package client

import (
	"context"
	"net"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
)

const maxTextBytes = 64 << 10

// TypeText sends standard RDP Unicode keyboard events. Supplementary scalar
// values are encoded as UTF-16 surrogate pairs, not truncated to one code
// unit by the upstream client's convenience method. This does not change
// either clipboard and is not a physical keyboard/IME operation.
// A successful return confirms transport writes, not application acceptance.
// Context cancellation is checked between characters; Close interrupts a
// blocked upstream transport write. Large strings may be sent in chunks.
func (c *Client) TypeText(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(text) > maxTextBytes || !utf8.ValidString(text) {
		return desktop.ErrUnsupportedInput
	}
	c.inputMu.Lock()
	defer c.inputMu.Unlock()
	if c.closed.Load() {
		return net.ErrClosed
	}
	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.writeUnicodeRune(r); err != nil {
			return err
		}
	}
	return nil
}
func (c *Client) writeUnicodeRune(r rune) error {
	if !utf8.ValidRune(r) {
		return desktop.ErrUnsupportedInput
	}
	if r <= 0xffff {
		return c.c.KeyUnicode(r)
	}
	hi, lo := utf16.EncodeRune(r)
	// KeyUnicode's public primitive encodes a uint16 down/up pair. Passing
	// each code unit separately intentionally uses its wire-width contract.
	if e := c.c.KeyUnicode(hi); e != nil {
		return e
	}
	return c.c.KeyUnicode(lo)
}

var _ desktop.TextSink = (*Client)(nil)
