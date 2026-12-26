// Package cliprdr supplies bounded image clipboard reception on a caller-
// owned, already negotiated MS-RDPECLIP virtual channel. The pinned gen2brain
// high-level client does not expose raw clipboard PDUs; this adapter must
// NOT be attached to that client's automatic clipboard decoder. The host
// supplies a channel whose reassembly limit is enforced before allocation.
package cliprdr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"math"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	wire "github.com/gen2brain/rdp/cliprdr"
)

const (
	// MaxImagePixels also bounds decoded DIB and PNG pixel allocations.
	MaxImagePixels  = 4 << 20
	MaxPDUBodyBytes = desktop.MaxClipboardBytes
	MaxOfferBytes   = 64 << 10
	MaxPDUBytes     = MaxPDUBodyBytes + 8
)

var (
	ErrUnsupportedImage = errors.New("rdp cliprdr: remote clipboard offers no supported image")
	ErrInvalidPDU       = errors.New("rdp cliprdr: invalid clipboard PDU")
	ErrOfferChanged     = errors.New("rdp cliprdr: remote clipboard offer changed")
	ErrResponseRefused  = errors.New("rdp cliprdr: remote clipboard refused image data")
	// ErrChannelOutOfSync means a pending format request was interrupted or
	// the peer sent an unexpected PDU. Never reuse that raw channel: format
	// responses do not carry a request ID.
	ErrChannelOutOfSync = errors.New("rdp cliprdr: clipboard channel is out of sync")
)

// Channel transfers complete uncompressed CLIPRDR PDUs after RDP channel
// reassembly. ReceivePDU must enforce maxBytes *before* allocating the
// reassembly buffer and honor ctx. The channel is exclusively held while
// RequestImage is running; no other reader or format requests may interleave.
// A transport failure or ErrChannelOutOfSync requires the host to discard
// that channel. This interface does not open TCP or negotiate TLS/RDP itself.
type Channel interface {
	SendPDU(context.Context, []byte) error
	ReceivePDU(context.Context, int) ([]byte, error)
}

type ImageFormat uint8

const (
	Automatic ImageFormat = iota // prefer advertised PNG; do not auto-retry
	PNG
	DIB
)
const cfDIBV5 uint32 = 17

// Offer contains supported image formats, never file paths or metadata.
// Sequence is the generation of the accepted Format List PDU.
type Offer struct {
	Sequence uint64
	PNG, DIB bool
}

// ImageReceiver handles explicit image pulls after the host negotiates the
// clipboard capabilities and receives a Format List. LongFormatNames must
// agree with the negotiated capabilities. The host MUST NOT request files,
// text, or other data concurrently on this channel.
type ImageReceiver struct {
	mu           sync.Mutex
	channel      Channel
	longNames    bool
	offer        Offer
	pngID, dibID uint32
	poisoned     bool
}

func NewImageReceiver(ch Channel, longFormatNames bool) (*ImageReceiver, error) {
	if ch == nil {
		return nil, ErrInvalidPDU
	}
	return &ImageReceiver{channel: ch, longNames: longFormatNames}, nil
}
func (r *ImageReceiver) Offer() Offer { r.mu.Lock(); defer r.mu.Unlock(); return r.offer }

// AcceptOffer validates and acknowledges a raw Format List packet and
// advances the generation. It never requests any data or accesses a local
// clipboard. The host's event loop must call this for every new Format List.
func (r *ImageReceiver) AcceptOffer(ctx context.Context, pdu []byte) (Offer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.poisoned {
		return Offer{}, ErrChannelOutOfSync
	}
	e := r.acceptOffer(ctx, pdu)
	if e != nil {
		return Offer{}, e
	}
	return r.offer, nil
}
func (r *ImageReceiver) acceptOffer(ctx context.Context, pdu []byte) error {
	msg, e := parseStrict(pdu, MaxOfferBytes)
	if e != nil || msg.Type != wire.MsgFormatList || msg.Flags & ^uint16(wire.FlagAsciiNames) != 0 || (r.longNames && msg.Flags&wire.FlagAsciiNames != 0) || !validFormatList(msg.Body, r.longNames) {
		r.poisoned = true
		_ = r.channel.SendPDU(ctx, wire.BuildFormatListResponse(false))
		return errors.Join(ErrChannelOutOfSync, ErrInvalidPDU)
	}
	pngID, dibID, legacyDIB := uint32(0), uint32(0), uint32(0)
	seen := make(map[uint32]bool)
	for _, f := range wire.ParseFormats(msg.Body, r.longNames, msg.Flags&wire.FlagAsciiNames != 0) {
		if f.ID == 0 || seen[f.ID] {
			r.poisoned = true
			_ = r.channel.SendPDU(ctx, wire.BuildFormatListResponse(false))
			return errors.Join(ErrChannelOutOfSync, ErrInvalidPDU)
		}
		seen[f.ID] = true
		switch {
		case f.ID == cfDIBV5:
			dibID = f.ID
		case f.ID == wire.CfDib:
			legacyDIB = f.ID
		// Registered format IDs are in 0xC000..0xFFFF. Never request a
		// reserved or predefined format masquerading as registered PNG.
		case f.Name == wire.FormatPNG && f.ID >= 0xC000 && f.ID <= 0xFFFF && pngID == 0:
			pngID = f.ID
		}
	}
	if dibID == 0 {
		dibID = legacyDIB
	}
	if r.offer.Sequence == math.MaxUint64 {
		r.poisoned = true
		return ErrChannelOutOfSync
	}
	if e = r.channel.SendPDU(ctx, wire.BuildFormatListResponse(true)); e != nil {
		r.poisoned = true
		return errors.Join(ErrChannelOutOfSync, e)
	}
	r.pngID, r.dibID = pngID, dibID
	r.offer = Offer{Sequence: r.offer.Sequence + 1, PNG: pngID != 0, DIB: dibID != 0}
	return nil
}

// RequestImage consumes exactly one correlated, explicitly selected image
// offer. If a newer Format List arrives before the Format Data Response, it
// is acknowledged but the stale response is discarded and ErrOfferChanged
// is returned. A request never retries another format automatically.
func (r *ImageReceiver) RequestImage(ctx context.Context, sequence uint64, format ImageFormat) (desktop.ClipboardContent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.poisoned {
		return desktop.ClipboardContent{}, ErrChannelOutOfSync
	}
	if e := ctx.Err(); e != nil {
		return desktop.ClipboardContent{}, e
	}
	if sequence == 0 || sequence != r.offer.Sequence {
		return desktop.ClipboardContent{}, ErrOfferChanged
	}
	if format == Automatic {
		if r.pngID != 0 {
			format = PNG
		} else {
			format = DIB
		}
	}
	var id uint32
	switch format {
	case PNG:
		id = r.pngID
	case DIB:
		id = r.dibID
	default:
		return desktop.ClipboardContent{}, ErrUnsupportedImage
	}
	if id == 0 {
		return desktop.ClipboardContent{}, ErrUnsupportedImage
	}
	if e := r.channel.SendPDU(ctx, wire.BuildFormatDataRequest(id)); e != nil {
		r.poisoned = true
		return desktop.ClipboardContent{}, errors.Join(ErrChannelOutOfSync, e)
	}
	for changes := 0; changes <= 8; changes++ {
		pdu, e := r.channel.ReceivePDU(ctx, MaxPDUBytes)
		if e != nil {
			r.poisoned = true
			return desktop.ClipboardContent{}, errors.Join(ErrChannelOutOfSync, e)
		}
		msg, e := parseStrict(pdu, MaxPDUBodyBytes)
		if e != nil {
			r.poisoned = true
			return desktop.ClipboardContent{}, errors.Join(ErrChannelOutOfSync, e)
		}
		switch msg.Type {
		case wire.MsgFormatList:
			if e = r.acceptOffer(ctx, pdu); e != nil {
				return desktop.ClipboardContent{}, errors.Join(ErrChannelOutOfSync, e)
			}
			continue
		case wire.MsgFormatDataResponse:
			if msg.Flags == wire.FlagResponseFail && len(msg.Body) == 0 {
				if r.offer.Sequence != sequence {
					return desktop.ClipboardContent{}, ErrOfferChanged
				}
				return desktop.ClipboardContent{}, ErrResponseRefused
			}
			if msg.Flags != wire.FlagResponseOK || len(msg.Body) == 0 {
				r.poisoned = true
				return desktop.ClipboardContent{}, errors.Join(ErrChannelOutOfSync, ErrInvalidPDU)
			}
			if r.offer.Sequence != sequence {
				return desktop.ClipboardContent{}, ErrOfferChanged
			}
			return DecodeImage(format, msg.Body)
		default:
			r.poisoned = true
			return desktop.ClipboardContent{}, ErrChannelOutOfSync
		}
	}
	r.poisoned = true
	return desktop.ClipboardContent{}, ErrChannelOutOfSync
}

// Exact length checks intentionally precede the dependency's permissive
// parser: it otherwise falls back to all remaining bytes on truncation.
func parseStrict(p []byte, max int) (*wire.Message, error) {
	if len(p) < 8 || len(p)-8 > max || uint64(binary.LittleEndian.Uint32(p[4:8])) != uint64(len(p)-8) {
		return nil, ErrInvalidPDU
	}
	return wire.Parse(p)
}
func validFormatList(b []byte, long bool) bool {
	if !long {
		return len(b)%36 == 0 && len(b)/36 <= 256
	}
	// Validate complete NUL-terminated UTF-16 entries before letting the
	// upstream parser allocate names, stopping at 256 names of <=256 units.
	for n := 0; len(b) > 0; n++ {
		if n >= 256 || len(b) < 6 {
			return false
		}
		b = b[4:]
		terminated := false
		for units := 0; units <= 256 && len(b) >= 2; units++ {
			u := binary.LittleEndian.Uint16(b[:2])
			b = b[2:]
			if u == 0 {
				terminated = true
				break
			}
		}
		if !terminated {
			return false
		}
	}
	return true
}

// DecodeImage converts a bounded PNG or Windows DIB data response to a
// validated ClipboardContent PNG. Check declared dimensions *before* decoding.
// A PNG is copied exactly after full validation. DIB pixels are normalized
// by the upstream decoder (no file paths, no compressed DIB formats).
func DecodeImage(format ImageFormat, data []byte) (desktop.ClipboardContent, error) {
	if len(data) == 0 || len(data) > MaxPDUBodyBytes {
		return desktop.ClipboardContent{}, desktop.ErrInvalidClipboard
	}
	var output []byte
	switch format {
	case PNG:
		cfg, e := png.DecodeConfig(bytes.NewReader(data))
		if e != nil || !validDimensions(int64(cfg.Width), int64(cfg.Height)) {
			return desktop.ClipboardContent{}, desktop.ErrInvalidClipboard
		}
		img, e := png.Decode(bytes.NewReader(data))
		if e != nil || img == nil || !validDimensions(int64(img.Bounds().Dx()), int64(img.Bounds().Dy())) {
			return desktop.ClipboardContent{}, desktop.ErrInvalidClipboard
		}
		output = bytes.Clone(data)
	case DIB:
		w, h, e := dibDimensions(data)
		if e != nil {
			return desktop.ClipboardContent{}, e
		}
		img, e := wire.DecodeDIB(data)
		if e != nil || img == nil || img.Bounds().Size() != image.Pt(w, h) {
			return desktop.ClipboardContent{}, desktop.ErrInvalidClipboard
		}
		var buf boundedWriter
		if e = png.Encode(&buf, img); e != nil {
			return desktop.ClipboardContent{}, desktop.ErrInvalidClipboard
		}
		output = buf.Bytes()
	default:
		return desktop.ClipboardContent{}, ErrUnsupportedImage
	}
	content := desktop.ClipboardContent{PNG: output}
	if e := content.Validate(); e != nil {
		return desktop.ClipboardContent{}, e
	}
	return content, nil
}
func validDimensions(w, h int64) bool {
	return w > 0 && h > 0 && w <= MaxImagePixels && h <= MaxImagePixels && w <= MaxImagePixels/h
}
func dibDimensions(data []byte) (int, int, error) {
	if len(data) < 40 {
		return 0, 0, desktop.ErrInvalidClipboard
	}
	header := binary.LittleEndian.Uint32(data[:4])
	// Standard BITMAPINFOHEADER and its common V2/V3/V4/V5 extensions.
	switch header {
	case 40, 52, 56, 108, 124:
	default:
		return 0, 0, desktop.ErrInvalidClipboard
	}
	if uint64(header) > uint64(len(data)) {
		return 0, 0, desktop.ErrInvalidClipboard
	}
	w := int64(int32(binary.LittleEndian.Uint32(data[4:8])))
	h := int64(int32(binary.LittleEndian.Uint32(data[8:12])))
	if h < 0 {
		h = -h
	}
	planes, bpp := binary.LittleEndian.Uint16(data[12:14]), binary.LittleEndian.Uint16(data[14:16])
	compression := binary.LittleEndian.Uint32(data[16:20])
	palette := binary.LittleEndian.Uint32(data[32:36])
	if !validDimensions(w, h) || planes != 1 || palette > 256 {
		return 0, 0, desktop.ErrInvalidClipboard
	}
	switch bpp {
	case 1, 4, 8, 16, 24, 32:
	default:
		return 0, 0, desktop.ErrInvalidClipboard
	}
	switch compression {
	case 0:
	case 3, 6:
		if bpp != 16 && bpp != 32 {
			return 0, 0, desktop.ErrInvalidClipboard
		}
	default:
		return 0, 0, desktop.ErrInvalidClipboard
	}
	// A complete bitmap must fit in the bounded buffer. The upstream
	// parser then validates masks, palette and exact pixel offset.
	stride := ((w*int64(bpp) + 31) / 32) * 4
	if stride*h > int64(len(data))-int64(header) {
		return 0, 0, desktop.ErrInvalidClipboard
	}
	// V5 profiles may point at external objects. This adapter accepts only
	// ordinary packed pixels (no ICC profile or linked profile offsets).
	if header == 124 && (binary.LittleEndian.Uint32(data[112:116]) != 0 || binary.LittleEndian.Uint32(data[116:120]) != 0) {
		return 0, 0, desktop.ErrInvalidClipboard
	}
	return int(w), int(h), nil
}

type boundedWriter struct{ bytes.Buffer }

func (w *boundedWriter) Write(p []byte) (int, error) {
	if len(p) > MaxPDUBodyBytes-w.Len() {
		return 0, desktop.ErrInvalidClipboard
	}
	return w.Buffer.Write(p)
}

// ParseOfferFormats preflights standard format names and lengths before parsing.
func ParseOfferFormats(body []byte, long bool, flags uint16) ([]wire.Format, error) {
	if len(body) > MaxOfferBytes || flags & ^uint16(wire.FlagAsciiNames) != 0 || long && flags&wire.FlagAsciiNames != 0 || !validFormatList(body, long) {
		return nil, ErrInvalidPDU
	}
	formats := wire.ParseFormats(body, long, flags&wire.FlagAsciiNames != 0)
	seen := make(map[uint32]bool)
	for _, f := range formats {
		if f.ID == 0 || seen[f.ID] {
			return nil, ErrInvalidPDU
		}
		seen[f.ID] = true
	}
	return formats, nil
}
