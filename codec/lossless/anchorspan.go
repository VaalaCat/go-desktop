package lossless

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"math/bits"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/zlibpool"
)

const (
	maxAnchorBand          = 24
	anchorSpanSlots        = 1 << 16
	anchorScratchMinPixels = 2048
	// MaxAnchorSpanPixels caps the expanded rectangle, regardless of wire size.
	MaxAnchorSpanPixels = 256 * 1024
)

// AnchorSpanIndex retains bounded sample locations, not a copy of the
// already retained immutable reference. Hashes nominate candidates; all
// emitted bytes are verified against complete source spans.
type AnchorSpanIndex struct {
	width, height int
	slots         [anchorSpanSlots][2]uint32
}

func spanKey(p []byte) (uint16, bool) {
	_ = p[15]
	a, b := binary.LittleEndian.Uint64(p), binary.LittleEndian.Uint64(p[8:])
	if a == b && uint32(a) == uint32(a>>32) {
		return 0, false
	}
	return uint16((a ^ bits.RotateLeft64(b, 23)) * 0x9e3779b185ebca87 >> 48), true
}

// Two-row keys discriminate repeated text edges by vertical shape. The
// ordinary key remains available in the lower half of the table for
// single-row bands. Candidate matches are still fully checked.
func spanPairKey(p, q []byte) (uint16, bool) {
	a, ok := spanKey(p)
	b, ok2 := spanKey(q)
	if !ok && !ok2 {
		return 0, false
	}
	return uint16((uint32(a)*0x9e3779b1^uint32(b)*0x85ebca77)>>17) | 0x8000, true
}

// NewAnchorSpanIndex samples at most ~512K source positions. Two recent
// occurrences per bucket bound memory (512 KiB) and lookup work.
func NewAnchorSpanIndex(ref frame.PixelReader) *AnchorSpanIndex {
	if ref == nil || ref.Validate(MaxAnchorPixels) != nil {
		return nil
	}
	b := ref.Bounds()
	if b.Min != (image.Point{}) || b.Dx() < 4 || int64(b.Dx())*int64(b.Dy()) > MaxAnchorPixels {
		return nil
	}
	a := &AnchorSpanIndex{width: b.Dx(), height: b.Dy()}
	step := max(1, (a.width*a.height+512*1024-1)/(512*1024))
	for y := 0; y < a.height; y += step {
		row := ref.Row(y, 0, a.width)
		var next []byte
		if y+1 < a.height {
			next = ref.Row(y+1, 0, a.width)
		}
		for x := 0; x <= a.width-4; x++ {
			if k, ok := spanKey(row[x*4:]); ok {
				k &= 0x7fff
				a.slots[k][1] = a.slots[k][0]
				a.slots[k][0] = uint32(y*a.width + x + 1)
			}
			if next != nil {
				if k, ok := spanPairKey(row[x*4:], next[x*4:]); ok {
					a.slots[k][1] = a.slots[k][0]
					a.slots[k][0] = uint32(y*a.width + x + 1)
				}
			}
		}
	}
	return a
}

func spanPrefix(a, b []byte, n int) int {
	// Verify long equal runs in a bulk comparison; otherwise bisect the
	// remaining unmatched interval. Never return a hash-only match.
	if bytes.Equal(a[:n*4], b[:n*4]) {
		return n
	}
	lo, hi := 0, n
	for lo+1 < hi {
		mid := (lo + hi) / 2
		if bytes.Equal(a[lo*4:mid*4], b[lo*4:mid*4]) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

func (a *AnchorSpanIndex) find(ref frame.PixelReader, rows [][]byte, x, w int, budget *int) (int, uint32) {
	if x+4 > w {
		return 0, 0
	}
	best := 0
	var source uint32
	for y, row := range rows {
		k, ok := spanKey(row[x*4:])
		k &= 0x7fff
		if y+1 < len(rows) {
			k, ok = spanPairKey(row[x*4:], rows[y+1][x*4:])
		}
		if !ok {
			continue
		}
		for _, encoded := range a.slots[k] {
			if encoded == 0 {
				continue
			}
			pos := int(encoded) - 1
			sy := pos/a.width - y
			sx := pos % a.width
			if sy < 0 || sy+len(rows) > a.height {
				continue
			}
			n := min(w-x, a.width-sx)
			if n <= best || n < 4 {
				continue
			}
			// Check discriminating row before other rows. Charge actual
			// candidate prefix length plus one to bound repeated misses.
			candidate := ref.Row(sy+y, sx, n)
			if len(candidate) != n*4 {
				continue
			}
			n = spanPrefix(row[x*4:], candidate, n)
			*budget -= n + 1
			if *budget <= 0 {
				return 0, 0
			}
			if n <= best || n < 4 {
				continue
			}
			for ry, p := range rows {
				if ry == y {
					continue
				}
				candidate := ref.Row(sy+ry, sx, n)
				if len(candidate) != n*4 {
					n = 0
					break
				}
				n = spanPrefix(p[x*4:], candidate, n)
				*budget -= n + 1
				if *budget <= 0 {
					return 0, 0
				}
				if n <= best || n < 4 {
					break
				}
			}
			if n > best && n >= 4 {
				best, source = n, uint32(sy*a.width+sx)
			}
			if best >= 24 || best == w-x {
				return best, source
			}
		}
	}
	return best, source
}

const (
	spanLiteral  = 0
	spanAnchor   = 1
	spanFill     = 2
	spanPrevious = 3
)

// EncodeAnchorSpans tiles a repair into bounded-height bands, then emits
// horizontal runs that are literal, anchor exact copies, single-color, or
// exact same-position previous copies. It optionally zlib-compresses the
// resulting instruction stream. A nil packet is an ordinary miss.
func EncodeAnchorSpans(a *AnchorSpanIndex, anchor, previous, current frame.PixelReader, r image.Rectangle, limit int) ([]byte, error) {
	var ws anchorSpanWorkspace
	return ws.encode(a, anchor, previous, current, r, limit)
}

// EncodeAnchorSpans returns a workspace-borrowed packet. Consume or copy
// it before the next encode or ReleaseRectWorkspace.
func (ws *RectWorkspace) EncodeAnchorSpans(a *AnchorSpanIndex, anchor, previous, current frame.PixelReader, r image.Rectangle, limit int) ([]byte, error) {
	return ws.anchorSpans.encode(a, anchor, previous, current, r, limit)
}

type anchorSpanWorkspace struct {
	body       []byte
	compressed bytes.Buffer
}

func (ws *anchorSpanWorkspace) reset() {
	const retain = 256 << 10
	if ws.compressed.Cap() > retain {
		ws.compressed = bytes.Buffer{}
	} else {
		ws.compressed.Reset()
	}
	if cap(ws.body) > retain {
		ws.body = nil
	} else {
		ws.body = ws.body[:0]
	}
}
func (ws *anchorSpanWorkspace) encode(a *AnchorSpanIndex, anchor, previous, current frame.PixelReader, r image.Rectangle, limit int) ([]byte, error) {
	if a == nil || anchor == nil || previous == nil || current == nil || anchor.Bounds() != current.Bounds() || a.width != anchor.Bounds().Dx() || a.height != anchor.Bounds().Dy() || anchor.Validate(MaxAnchorPixels) != nil || previous.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) || limit <= 8 {
		return nil, nil
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 128 || area > MaxAnchorSpanPixels {
		return nil, nil
	}
	w := r.Dx()
	if area < anchorScratchMinPixels {
		ws = new(anchorSpanWorkspace)
	}
	capacity := min(int(area)*4, limit+256)
	if cap(ws.body) < capacity {
		ws.body = make([]byte, 1, capacity)
	} else {
		ws.body = ws.body[:1]
	}
	body := ws.body
	body[0] = 0
	defer func() { ws.body = body[:0] }()
	// Per-rectangle deterministic budget; maximum processing does not
	// depend on anchor content or stream duration.
	budget := int(area) * 32
	matched := 0
	var rowStore, prevStore [maxAnchorBand][]byte
	for y := r.Min.Y; y < r.Max.Y; y += maxAnchorBand {
		h := min(maxAnchorBand, r.Max.Y-y)
		rows, prev := rowStore[:h], prevStore[:h]
		for j := 0; j < h; j++ {
			rows[j] = current.Row(y+j, r.Min.X, w)
			prev[j] = previous.Row(y+j, r.Min.X, w)
			if len(rows[j]) != w*4 || len(prev[j]) != w*4 {
				return nil, errors.New("lossless: invalid anchor span row")
			}
		}
		literalStart := 0
		flush := func(end int) {
			if end <= literalStart {
				return
			}
			body = binary.AppendUvarint(body, uint64(end-literalStart-1)<<2|spanLiteral)
			for _, row := range rows {
				body = append(body, row[literalStart*4:end*4]...)
			}
		}
		for x := 0; x < w; {
			// Prefer long unchanged regions before random anchor access.
			n := w - x
			for j, row := range rows {
				n = spanPrefix(row[x*4:], prev[j][x*4:], n)
				budget -= n + 1
				if n < 3 {
					break
				}
			}
			kind := spanPrevious
			var src uint32
			if n < 8 {
				// Flat columns are common in text views, and are cheaper
				// than an explicit copy source. Check all band rows.
				color := binary.LittleEndian.Uint32(rows[0][x*4:])
				solid := w - x
				// Scan the consecutive same-color prefix, stopping at
				// mismatch; each row shrinks the common prefix.
				for _, row := range rows {
					j := 0
					for j < solid && binary.LittleEndian.Uint32(row[(x+j)*4:]) == color {
						j++
					}
					solid = j
					budget -= j + 1
					if solid < 2 {
						break
					}
				}
				if solid >= 2 && solid >= n {
					kind, n = spanFill, solid
				}
				if n < 8 {
					copyN, copySrc := a.find(anchor, rows, x, w, &budget)
					if copyN > n && copyN >= 4 {
						kind, n, src = spanAnchor, copyN, copySrc
					}
				}
			}
			if budget <= 0 {
				return nil, nil
			}
			minimum := 3
			if kind == spanFill {
				minimum = 2
			}
			if n < minimum {
				x++
				continue
			}
			flush(x)
			body = binary.AppendUvarint(body, uint64(n-1)<<2|uint64(kind))
			switch kind {
			case spanAnchor:
				body = binary.AppendUvarint(body, uint64(src))
				matched += n * h
			case spanFill:
				body = append(body, rows[0][x*4:x*4+4]...)
				matched += n * h
			case spanPrevious:
				matched += n * h
			}
			x += n
			literalStart = x
		}
		flush(w)
	}
	// If references cover almost none of the rectangle, ordinary codecs
	// are the safer choice. Do not add a second compression pass.
	if matched*4 < int(area) {
		return nil, nil
	}
	zbytes := &ws.compressed
	zbytes.Reset()
	zbytes.WriteByte(1)
	z := fastZlibWriters.Get().(*zlib.Writer)
	z.Reset(zbytes)
	_, err := z.Write(body[1:])
	if err == nil {
		err = z.Close()
	}
	z.Reset(io.Discard)
	fastZlibWriters.Put(z)
	if err != nil {
		return nil, err
	}
	packet := body
	if zbytes.Len() < len(packet) {
		packet = zbytes.Bytes()
	}
	if len(packet) >= limit || int64(len(packet)) >= area*4 {
		return nil, nil
	}
	return packet, nil
}

// DecodeAnchorSpans fills a private candidate rectangle. Embedded reference
// bounds and total consumed stream length are checked, and the caller
// commits the canvas only after all rectangles have succeeded.
func DecodeAnchorSpans(dst *frame.Buffer, previous, anchor frame.PixelReader, r image.Rectangle, packet []byte) error {
	if dst == nil || previous == nil || anchor == nil || dst == previous || dst == anchor || dst.Bounds() != previous.Bounds() || dst.Bounds() != anchor.Bounds() {
		return errors.New("lossless: invalid anchor spans")
	}
	return DecodeAnchorSpansTo(dst, previous, anchor, r, packet)
}

// DecodeAnchorSpansTo reconstructs into a private row writer covering the
// rectangle. Neither of the immutable references may alias its pixels.
func DecodeAnchorSpansTo(dst frame.PixelWriter, previous, anchor frame.PixelReader, r image.Rectangle, packet []byte) error {
	fail := func() error { return errors.New("lossless: invalid anchor spans") }
	if dst == nil || previous == nil || anchor == nil || aliasesFramebuffer(dst, previous) || aliasesFramebuffer(dst, anchor) || previous.Bounds() != anchor.Bounds() || r.Empty() || !r.In(dst.Bounds()) || !r.In(previous.Bounds()) || len(packet) < 2 {
		return fail()
	}
	anchorBounds := anchor.Bounds()
	aw, ah := anchorBounds.Dx(), anchorBounds.Dy()
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 128 || area > MaxAnchorSpanPixels || int64(len(packet)) >= area*4 {
		return fail()
	}
	body := packet[1:]
	switch packet[0] {
	case 0:
	case 1:
		src := bytes.NewReader(body)
		z, err := zlibpool.Acquire(src)
		if err != nil {
			return fail()
		}
		// One literal per pixel plus worst-case varint and copy
		// source. Exact stream consumption is independently checked below.
		bound := int(area)*4 + 8*r.Dx()*((r.Dy()+maxAnchorBand-1)/maxAnchorBand)
		if area < anchorScratchMinPixels {
			body, err = io.ReadAll(io.LimitReader(z, int64(bound)+1))
		} else {
			work := acquireBytes(min(bound+1, max(512, len(body)*2)))
			expanded := bytes.NewBuffer(work.data[:0])
			defer func() { work.data = expanded.Bytes(); releaseBytes(work) }()
			_, err = expanded.ReadFrom(io.LimitReader(z, int64(bound)+1))
			body = expanded.Bytes()
		}
		closeErr := z.Close()
		if err != nil || closeErr != nil || len(body) > bound || src.Len() != 0 {
			return fail()
		}
	default:
		return fail()
	}
	for y := r.Min.Y; y < r.Max.Y; y += maxAnchorBand {
		h := min(maxAnchorBand, r.Max.Y-y)
		for x := r.Min.X; x < r.Max.X; {
			v, n := binary.Uvarint(body)
			if n <= 0 || v>>2 >= uint64(r.Max.X-x) {
				return fail()
			}
			body = body[n:]
			width := int(v>>2) + 1
			switch v & 3 {
			case spanLiteral:
				size := width * h * 4
				if len(body) < size {
					return fail()
				}
				for j := 0; j < h; j++ {
					copy(dst.Row(y+j, x, width), body[j*width*4:(j+1)*width*4])
				}
				body = body[size:]
			case spanAnchor:
				pos, k := binary.Uvarint(body)
				if k <= 0 || pos >= uint64(aw)*uint64(ah) {
					return fail()
				}
				body = body[k:]
				sx, sy := int(pos%uint64(aw)), int(pos/uint64(aw))
				if sx+width > aw || sy+h > ah {
					return fail()
				}
				for j := 0; j < h; j++ {
					out, in := dst.Row(y+j, x, width), anchor.Row(sy+j, sx, width)
					if len(out) != width*4 || len(in) != width*4 {
						return fail()
					}
					copy(out, in)
				}
			case spanFill:
				if len(body) < 4 {
					return fail()
				}
				row := dst.Row(y, x, width)
				copy(row, body[:4])
				body = body[4:]
				for n := 4; n < len(row); n *= 2 {
					copy(row[n:], row[:n])
				}
				for j := 1; j < h; j++ {
					copy(dst.Row(y+j, x, width), row)
				}
			case spanPrevious:
				for j := 0; j < h; j++ {
					out, in := dst.Row(y+j, x, width), previous.Row(y+j, x, width)
					if len(out) != width*4 || len(in) != width*4 {
						return fail()
					}
					copy(out, in)
				}
			}
			x += width
		}
	}
	if len(body) != 0 {
		return fail()
	}
	return nil
}
