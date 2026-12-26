package rfb

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"hash/adler32"
	"io"
	"math/bits"
	"strings"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/clipbitmap"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// ExtendedClipboard is the public RFB signed-length CutText extension.
// See rfbproto.rst, Extended Clipboard Pseudo-Encoding.
const EncodingExtendedClipboard int32 = -1063131698 // 0xc0a1e5ce
const (
	clipText             uint32 = 1 << 0
	clipDIB              uint32 = 1 << 3
	clipFormats          uint32 = 0xffff
	clipSupportedFormats        = clipText | clipDIB
	clipCaps             uint32 = 1 << 24
	clipRequest          uint32 = 1 << 25
	clipPeek             uint32 = 1 << 26
	clipNotify           uint32 = 1 << 27
	clipProvide          uint32 = 1 << 28
	clipActions                 = clipCaps | clipRequest | clipPeek | clipNotify | clipProvide
	maxDIBClipboardBytes        = 32 << 20
)

type clipExtended struct {
	flags   uint32
	sizes   [16]uint32
	content desktop.ClipboardContent
}

func clipboardTextLimit(l Limits) int { return min(l.MaxText, desktop.MaxClipboardBytes) }
func clipTextWireLimit(l Limits) int  { return clipboardTextLimit(l)*2 + 1 }
func clipWireLimit(l Limits) int      { return maxDIBClipboardBytes + clipTextWireLimit(l) + (64 << 10) }
func availableClipFormats(c desktop.ClipboardContent, l Limits) uint32 {
	var flags uint32
	if (c.Text != "" || len(c.PNG) == 0) && len(c.Text) <= clipboardTextLimit(l) && utf8.ValidString(c.Text) && !strings.ContainsRune(c.Text, 0) {
		flags |= clipText
	}
	if len(c.PNG) > 0 && clipbitmap.PNGFitsDIBV5(c.PNG, maxDIBClipboardBytes) {
		flags |= clipDIB
	}
	return flags
}
func encodeExtendedText(text string, l Limits) ([]byte, error) {
	if len(text) > clipboardTextLimit(l) || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return nil, desktop.ErrInvalidClipboard
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	return append([]byte(strings.ReplaceAll(normalized, "\n", "\r\n")), 0), nil
}
func decodeExtendedText(data []byte, l Limits) (string, error) {
	if len(data) == 0 || data[len(data)-1] != 0 || bytes.IndexByte(data[:len(data)-1], 0) >= 0 || !utf8.Valid(data[:len(data)-1]) {
		return "", desktop.ErrInvalidClipboard
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(data[:len(data)-1]), "\r\n", "\n"), "\r", "\n")
	if len(text) > clipboardTextLimit(l) {
		return "", desktop.ErrInvalidClipboard
	}
	return text, nil
}
func clipCapabilities() clipExtended { return clipExtended{flags: clipActions | clipSupportedFormats} }
func clipDefaultClientCaps() clipExtended {
	x := clipExtended{flags: clipCaps | clipRequest | clipNotify | clipProvide | clipText}
	x.sizes[0] = 20 << 20
	return x
}
func readCutText(r io.Reader, l Limits, extendedAllowed ...bool) (string, *clipExtended, error) {
	var size [4]byte
	if e := wire.Read(r, size[:]); e != nil {
		return "", nil, e
	}
	n := int32(wire.U32(size[:]))
	if n >= 0 {
		if int64(n) > int64(clipboardTextLimit(l)) {
			return "", nil, fmt.Errorf("rfb: clipboard text exceeds limit")
		}
		b := make([]byte, int(n))
		e := wire.Read(r, b)
		return string(b), nil, e
	}
	if len(extendedAllowed) > 0 && !extendedAllowed[0] {
		return "", nil, fmt.Errorf("%w: extended clipboard disabled", desktop.ErrUnsupportedClipboard)
	}
	length := -int64(n)
	if length < 4 || length > int64(clipWireLimit(l)) {
		return "", nil, fmt.Errorf("rfb: invalid extended clipboard length %d", length)
	}
	p := make([]byte, int(length))
	if e := wire.Read(r, p); e != nil {
		return "", nil, e
	}
	x, e := decodeExtendedClipboard(p, l)
	if e != nil {
		return "", nil, e
	}
	return "", &x, nil
}
func decodeExtendedClipboard(p []byte, l Limits) (out clipExtended, err error) {
	if len(p) < 4 {
		return out, desktop.ErrInvalidClipboard
	}
	out.flags = wire.U32(p)
	if out.flags & ^(clipFormats|clipActions) != 0 {
		return out, fmt.Errorf("rfb: reserved clipboard flags")
	}
	actions := out.flags & clipActions
	formats := out.flags & clipFormats
	body := p[4:]
	if actions&clipCaps != 0 {
		if len(body) != bits.OnesCount32(formats)*4 {
			return out, fmt.Errorf("rfb: malformed clipboard caps")
		}
		for i := 0; i < 16; i++ {
			if formats&(1<<i) != 0 {
				out.sizes[i] = wire.U32(body)
				body = body[4:]
			}
		}
		return out, nil
	}
	if bits.OnesCount32(actions) != 1 {
		return out, fmt.Errorf("rfb: invalid clipboard actions")
	}
	if actions != clipProvide {
		if len(body) != 0 || actions == clipPeek && formats != 0 {
			return out, fmt.Errorf("rfb: malformed clipboard action")
		}
		return out, nil
	}
	if formats & ^clipSupportedFormats != 0 {
		return out, fmt.Errorf("rfb: unsupported clipboard provide format")
	}
	compressed := bytes.NewReader(body)
	r, e := zlib.NewReader(compressed)
	if e != nil {
		return out, e
	}
	defer func() { _ = r.Close() }()
	digest := adler32.New()
	decoded := io.TeeReader(r, digest)
	var decodedBytes int64
	var size [4]byte
	for _, f := range []uint32{clipText, clipDIB} {
		if formats&f == 0 {
			continue
		}
		if e = wire.Read(decoded, size[:]); e != nil {
			return out, e
		}
		n := int64(wire.U32(size[:]))
		limit := int64(maxDIBClipboardBytes)
		if f == clipText {
			limit = int64(clipTextWireLimit(l))
		}
		if n <= 0 || n > limit {
			return out, fmt.Errorf("rfb: clipboard field exceeds limit")
		}
		data := make([]byte, int(n))
		if e = wire.Read(decoded, data); e != nil {
			return out, e
		}
		decodedBytes += 4 + n
		if f == clipText {
			out.content.Text, e = decodeExtendedText(data, l)
		} else {
			out.content.PNG, e = clipbitmap.DIBV5ToPNGStrict(data, desktop.MaxClipboardBytes-len(out.content.Text))
		}
		if e != nil {
			return out, e
		}
	}
	// Force checksum/EOF validation; reject additional uncompressed data,
	// concatenated streams and trailing compressed junk.
	var extra [1]byte
	n, e := io.ReadFull(decoded, extra[:])
	if n != 0 || compressed.Len() != 0 {
		return out, fmt.Errorf("rfb: invalid clipboard zlib tail")
	}
	if e != io.EOF {
		// noVNC uses Z_FULL_FLUSH rather than Z_FINISH for each standalone
		// clipboard Provide. Accept only the exact byte-aligned empty
		// stored-block marker, and validate the whole stream by appending
		// an empty terminal block and checksum of the already bounded data.
		if e != io.ErrUnexpectedEOF || !validFullFlush(body, decodedBytes, digest.Sum32()) {
			return out, fmt.Errorf("rfb: invalid clipboard zlib tail: %w", e)
		}
	}
	if e = out.content.Validate(); e != nil {
		return out, e
	}
	return out, nil
}

func validFullFlush(body []byte, expected int64, sum uint32) bool {
	if len(body) < 6 || !bytes.Equal(body[len(body)-4:], []byte{0, 0, 255, 255}) {
		return false
	}
	complete := make([]byte, 0, len(body)+9)
	complete = append(complete, body...)
	complete = append(complete, 1, 0, 0, 255, 255)
	var checksum [4]byte
	wire.Put32(checksum[:], sum)
	complete = append(complete, checksum[:]...)
	src := bytes.NewReader(complete)
	r, e := zlib.NewReader(src)
	if e != nil {
		return false
	}
	n, e := io.Copy(io.Discard, io.LimitReader(r, expected+1))
	closeErr := r.Close()
	return e == nil && closeErr == nil && n == expected && src.Len() == 0
}
func encodeExtendedClipboard(kind byte, x clipExtended, l Limits) ([]byte, error) {
	payload := make([]byte, 4)
	wire.Put32(payload, x.flags)
	if x.flags&clipCaps != 0 {
		for i := 0; i < 16; i++ {
			if x.flags&(1<<i) != 0 {
				var b [4]byte
				wire.Put32(b[:], x.sizes[i])
				payload = append(payload, b[:]...)
			}
		}
	} else if x.flags&clipProvide != 0 {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		for _, f := range []uint32{clipText, clipDIB} {
			if x.flags&f == 0 {
				continue
			}
			var data []byte
			var e error
			if f == clipText {
				data, e = encodeExtendedText(x.content.Text, l)
			} else {
				data, e = clipbitmap.PNGToDIBV5Limit(x.content.PNG, maxDIBClipboardBytes)
			}
			if e != nil {
				_ = w.Close()
				return nil, e
			}
			var n [4]byte
			wire.Put32(n[:], uint32(len(data)))
			if _, e = w.Write(n[:]); e != nil {
				_ = w.Close()
				return nil, e
			}
			if _, e = w.Write(data); e != nil {
				_ = w.Close()
				return nil, e
			}
		}
		if e := w.Close(); e != nil {
			return nil, e
		}
		payload = append(payload, z.Bytes()...)
	}
	if len(payload) > clipWireLimit(l) {
		return nil, desktop.ErrInvalidClipboard
	}
	out := make([]byte, 8+len(payload))
	out[0] = kind
	wire.Put32(out[4:], uint32(-int32(len(payload))))
	copy(out[8:], payload)
	return out, nil
}
func wireClipboardOffer(content desktop.ClipboardContent, peer clipExtended, l Limits) (clipExtended, bool) {
	formats := availableClipFormats(content, l) & peer.flags & clipSupportedFormats
	if peer.flags&clipNotify != 0 {
		return clipExtended{flags: clipNotify | formats}, true
	}
	if peer.flags&clipProvide == 0 {
		return clipExtended{}, false
	}
	// Unsolicited provide is used only when the peer cannot receive notify,
	// and only inside its advertised unsolicited size limits.
	var provide uint32
	if formats&clipText != 0 {
		data, e := encodeExtendedText(content.Text, l)
		if e == nil && uint64(len(data)) <= uint64(peer.sizes[0]) {
			provide |= clipText
		}
	}
	if formats&clipDIB != 0 {
		if n, ok := clipbitmap.DIBV5Size(content.PNG); ok && uint64(n) <= uint64(peer.sizes[3]) {
			provide |= clipDIB
		}
	}
	return clipExtended{flags: clipProvide | provide, content: content}, provide != 0
}
func clipEqual(a, b desktop.ClipboardContent) bool {
	return a.Text == b.Text && bytes.Equal(a.PNG, b.PNG)
}
