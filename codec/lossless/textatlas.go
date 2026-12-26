package lossless

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/zlibpool"
)

const (
	textAtlasHeight  = 24
	textAtlasColors  = 4096
	textAtlasColumns = 8192
	// TextAtlasMaxPixels is the largest independently encodable rectangle.
	TextAtlasMaxPixels = 512 * 1024
)

var textAtlasPool = sync.Pool{New: func() any { z, _ := zlib.NewWriterLevel(io.Discard, 6); return z }}

type atlasColumn [textAtlasHeight]uint16

// Atlas scratch never owns source pixels or returned compressed payloads.
// Reusing bounded dictionaries and row/layout storage avoids repeated
// multi-megabyte allocation on text-heavy full refreshes.
type atlasEncodeScratch struct {
	colors      []uint32
	colorIDs    map[uint32]uint16
	indices     []uint16
	simple      []bool
	dict        []atlasColumn
	lookup      map[atlasColumn]uint16
	layout, raw []byte
}

var atlasEncodePool = sync.Pool{New: func() any {
	return &atlasEncodeScratch{
		colorIDs: make(map[uint32]uint16, 512), lookup: make(map[atlasColumn]uint16, 256),
	}
}}

type atlasDecodeScratch struct {
	raw    bytes.Buffer
	colors []uint32
	dict   [][textAtlasHeight]uint32
	ids    []uint16
	out    []byte
}

var atlasDecodePool = sync.Pool{New: func() any { return new(atlasDecodeScratch) }}

// TextAtlasLikely estimates whether wide horizontal strip geometry is likely
// to benefit from an exact text atlas. It handles a whole frame, not just the
// smaller rectangle limit of EncodeTextAtlas. The probe is bounded to 64 point
// samples and at most 32 scanlines, no full-frame traversal or heap allocation.
// False is a heuristic, not a claim about compressibility.
func TextAtlasLikely(src frame.PixelReader, r image.Rectangle) bool {
	if src == nil || r.Empty() || !r.In(src.Bounds()) || r.Dx() < 64 || r.Dy() < 8 ||
		r.Dx() > 65535 || r.Dy() > 65535 {
		return false
	}
	used, peak, seen, e := atlasProbe(src, r)
	if e != nil || used < 8 || peak*4 < seen {
		return false
	}
	w, h := r.Dx(), r.Dy()
	n := min(h, 32)
	simple := 0
	for i := 0; i < n; i++ {
		y := r.Min.Y + int((int64(i)*int64(h))/int64(n))
		row := src.Row(y, r.Min.X, w)
		if len(row) != w*4 {
			return false
		}
		if atlasSimpleRow(row, w) {
			simple++
		}
	}
	return simple*10 >= n && (n-simple)*10 >= n
}

func atlasSimpleRow(row []byte, w int) bool {
	runs, limit := 1, max(4, w/64)
	prev := binary.LittleEndian.Uint32(row)
	for x := 1; x < w; x++ {
		c := binary.LittleEndian.Uint32(row[x*4:])
		if c != prev {
			runs++
			if runs > limit {
				return false
			}
			prev = c
		}
	}
	return true
}

func atlasProbe(src frame.PixelReader, r image.Rectangle) (int, int, int, error) {
	w, area := r.Dx(), int64(r.Dx())*int64(r.Dy())
	if area < 1 {
		return 0, 0, 0, nil
	}
	var probe [64]uint32
	var counts [64]int
	used, peak, seen := 0, 0, 0
	for k := int64(0); k < area && seen < len(probe); k += max(1, area/int64(len(probe))) | 1 {
		row := src.Row(r.Min.Y+int(k/int64(w)), r.Min.X+int(k%int64(w)), 1)
		if len(row) != 4 {
			return 0, 0, 0, errors.New("lossless: invalid atlas probe")
		}
		p := binary.LittleEndian.Uint32(row)
		j := 0
		for j < used && probe[j] != p {
			j++
		}
		if j == used {
			probe[j] = p
			used++
		}
		counts[j]++
		peak = max(peak, counts[j])
		seen++
	}
	return used, peak, seen, nil
}

// EncodeTextAtlas tries a bounded exact column dictionary and scanline RLE for
// text-dominated rectangles. It returns nil if inapplicable or not smaller than
// raw BGRA. Source must be valid and stable during this call.
func EncodeTextAtlas(src frame.PixelReader, r image.Rectangle) ([]byte, error) {
	if src == nil || r.Empty() || !r.In(src.Bounds()) || r.Dx() > 65535 || r.Dy() > 65535 {
		return nil, nil
	}
	area64 := int64(r.Dx()) * int64(r.Dy())
	if area64 < 4096 || area64 > TextAtlasMaxPixels || r.Dy() < 8 {
		return nil, nil
	}
	area, w, h := int(area64), r.Dx(), r.Dy()
	// Reject high-entropy and low-color (already cheap palette) rectangles
	// before allocating indexes. Five sampled colors preserves sparse text.
	used, peak, seen, e := atlasProbe(src, r)
	if e != nil {
		return nil, e
	}
	if used < 5 || peak*4 < seen {
		return nil, nil
	}
	// Exact color indexes, assigned by first encounter. Run scanning amortizes
	// dictionary lookup across long blank/text-background areas.
	ws := atlasEncodePool.Get().(*atlasEncodeScratch)
	colors := ws.colors[:0]
	colorIDs := ws.colorIDs
	indices, simple := ws.indices, ws.simple
	if cap(indices) < area {
		indices = make([]uint16, area)
	} else {
		indices = indices[:area]
	}
	if cap(simple) < h {
		simple = make([]bool, h)
	} else {
		simple = simple[:h]
	}
	dict := ws.dict[:0]
	lookup := ws.lookup
	layout, raw := ws.layout[:0], ws.raw[:0]
	defer func() {
		ws.colors, ws.indices, ws.simple, ws.dict = colors[:0], indices[:0], simple[:0], dict[:0]
		ws.layout = layout[:0]
		if cap(raw) > 2<<20 {
			ws.raw = nil
		} else {
			ws.raw = raw[:0]
		}
		clear(colorIDs)
		clear(lookup)
		atlasEncodePool.Put(ws)
	}()
	var solidRows int
	for y := 0; y < h; y++ {
		row := src.Row(r.Min.Y+y, r.Min.X, w)
		if len(row) != w*4 {
			return nil, errors.New("lossless: invalid atlas row")
		}
		runs := 0
		for x := 0; x < w; {
			c := binary.LittleEndian.Uint32(row[x*4:])
			end := x + 1
			for end < w && binary.LittleEndian.Uint32(row[end*4:]) == c {
				end++
			}
			id, ok := colorIDs[c]
			if !ok {
				if len(colors) == textAtlasColors {
					return nil, nil
				}
				id = uint16(len(colors))
				colors = append(colors, c)
				colorIDs[c] = id
			}
			for i := x; i < end; i++ {
				indices[y*w+i] = id
			}
			x = end
			runs++
		}
		// Unlike a background-only delimiter, a simple scanline can include
		// multiple exact backgrounds, borders, and window chrome.
		simple[y] = runs <= max(4, w/64)
		if simple[y] {
			solidRows++
		}
	}
	// Text rows are most profitable with natural blank/chrome delimiters.
	// Require some simple rows to avoid expensive dictionary attempts on
	// irregular images (even if a small sample had a solid background).
	if solidRows*10 < h {
		return nil, nil
	}
	if cap(layout) < area/3 {
		layout = make([]byte, 0, area/3)
	}
	for y := 0; y < h; {
		if simple[y] {
			layout = append(layout, 0)
			row := indices[y*w : (y+1)*w]
			for x := 0; x < w; {
				end := x + 1
				for end < w && row[end] == row[x] {
					end++
				}
				layout = binary.AppendUvarint(layout, uint64(end-x))
				layout = atlasAppendID(layout, row[x])
				x = end
			}
			y++
			continue
		}
		end := y + 1
		for end < h && end-y < textAtlasHeight && !simple[end] {
			end++
		}
		n := end - y
		layout = append(layout, byte(n))
		for x := 0; x < w; x++ {
			var col atlasColumn
			for j := 0; j < n; j++ {
				col[j] = indices[(y+j)*w+x]
			}
			id, ok := lookup[col]
			if !ok {
				if len(dict) == textAtlasColumns {
					return nil, nil
				}
				id = uint16(len(dict))
				dict = append(dict, col)
				lookup[col] = id
			}
			layout = atlasAppendID(layout, id)
		}
		y = end
		if len(layout) > area {
			return nil, nil
		}
	}
	// Dictionaries use one/two-byte exact rank IDs and a zero-padded tail
	// omitted from wire. Compression exploits shared repeated columns.
	reserve := 4 + len(colors)*4 + len(dict)*8 + len(layout)
	if cap(raw) < reserve {
		raw = make([]byte, 4, reserve)
	} else {
		raw = raw[:4]
	}
	binary.BigEndian.PutUint16(raw, uint16(len(colors)))
	binary.BigEndian.PutUint16(raw[2:], uint16(len(dict)))
	for _, c := range colors {
		raw = binary.LittleEndian.AppendUint32(raw, c)
	}
	for _, col := range dict {
		end := len(col)
		for end > 0 && col[end-1] == 0 {
			end--
		}
		raw = append(raw, byte(end))
		for _, id := range col[:end] {
			raw = atlasAppendID(raw, id)
		}
	}
	raw = append(raw, layout...)
	var out bytes.Buffer
	z := textAtlasPool.Get().(*zlib.Writer)
	defer func() { z.Reset(io.Discard); textAtlasPool.Put(z) }()
	z.Reset(&out)
	if _, e := z.Write(raw); e != nil {
		return nil, e
	}
	if e := z.Close(); e != nil {
		return nil, e
	}
	if out.Len() >= area*4 {
		return nil, nil
	}
	return out.Bytes(), nil
}

// Short IDs use one byte, remaining ranks use at most two (limit 8192).
func atlasAppendID(b []byte, id uint16) []byte {
	if id < 224 {
		return append(b, byte(id))
	}
	id -= 224
	return append(b, byte(224+(id>>8)), byte(id))
}

type atlasCursor struct{ b []byte }

func (c *atlasCursor) byte() (byte, bool) {
	if len(c.b) == 0 {
		return 0, false
	}
	v := c.b[0]
	c.b = c.b[1:]
	return v, true
}
func (c *atlasCursor) id(limit int) (uint16, bool) {
	a, ok := c.byte()
	if !ok {
		return 0, false
	}
	v := uint16(a)
	if a >= 224 {
		b, ok := c.byte()
		if !ok {
			return 0, false
		}
		v = 224 + uint16(a-224)*256 + uint16(b)
	}
	return v, int(v) < limit
}
func (c *atlasCursor) length(limit int) (int, bool) {
	n, k := binary.Uvarint(c.b)
	if k <= 0 || n == 0 || n > uint64(limit) {
		return 0, false
	}
	c.b = c.b[k:]
	return int(n), true
}

// DecodeTextAtlas verifies all bounded input before committing any pixel to dst.
// On error the complete destination (including r) remains unchanged.
func DecodeTextAtlas(dst *frame.Buffer, r image.Rectangle, packet []byte) error {
	return decodeTextAtlas(dst, r, packet, false)
}

// DecodeTextAtlasCandidate avoids a redundant whole-rectangle staging
// allocation when the caller already owns a private transactional
// candidate. On error, discard that candidate. The public transactional
// DecodeTextAtlas API retains its original rollback contract.
func DecodeTextAtlasCandidate(dst *frame.Buffer, r image.Rectangle, packet []byte) error {
	return decodeTextAtlas(dst, r, packet, true)
}
func decodeTextAtlas(dst *frame.Buffer, r image.Rectangle, packet []byte, private bool) error {
	bad := errors.New("lossless: invalid text atlas")
	if dst == nil || dst.Validate(int(^uint(0)>>1)) != nil || r.Empty() || !r.In(dst.Bounds()) {
		return bad
	}
	area64 := int64(r.Dx()) * int64(r.Dy())
	if area64 < 4096 || area64 > TextAtlasMaxPixels || r.Dy() < 8 || len(packet) == 0 || int64(len(packet)) >= area64*4 {
		return bad
	}
	area, w, h := int(area64), r.Dx(), r.Dy()
	// Layout limit includes all possible per-pixel IDs and RLE lengths.
	maxRaw := 4 + textAtlasColors*4 + textAtlasColumns*(1+textAtlasHeight*2) + area*4 + h
	br := bytes.NewReader(packet)
	z, e := zlibpool.Acquire(br)
	if e != nil {
		return e
	}
	ws := atlasDecodePool.Get().(*atlasDecodeScratch)
	ws.raw.Reset()
	defer func() {
		if ws.raw.Cap() > 2<<20 {
			ws.raw = bytes.Buffer{}
		} else {
			ws.raw.Reset()
		}
		if cap(ws.out) > 2<<20 {
			ws.out = nil
		} else {
			ws.out = ws.out[:0]
		}
		atlasDecodePool.Put(ws)
	}()
	_, e = io.Copy(&ws.raw, io.LimitReader(z, int64(maxRaw+1)))
	ce := z.Close()
	raw := ws.raw.Bytes()
	if e != nil || ce != nil || len(raw) < 4 || len(raw) > maxRaw || br.Len() != 0 {
		return bad
	}
	n := int(binary.BigEndian.Uint16(raw))
	ncols := int(binary.BigEndian.Uint16(raw[2:]))
	if n < 1 || n > textAtlasColors || ncols > textAtlasColumns || len(raw) < 4+n*4 {
		return bad
	}
	if cap(ws.colors) < n {
		ws.colors = make([]uint32, n)
	} else {
		ws.colors = ws.colors[:n]
	}
	colors := ws.colors
	for i := range colors {
		colors[i] = binary.LittleEndian.Uint32(raw[4+i*4:])
	}
	c := atlasCursor{raw[4+n*4:]}
	// Store decoded colors directly in the dictionary; no unvalidated ID
	// accesses during expansion.
	if cap(ws.dict) < ncols {
		ws.dict = make([][textAtlasHeight]uint32, ncols)
	} else {
		ws.dict = ws.dict[:ncols]
	}
	dict := ws.dict
	for i := range dict {
		ln, ok := c.byte()
		if !ok || ln > textAtlasHeight {
			return bad
		}
		col := &dict[i]
		for j := 0; j < int(ln); j++ {
			v, ok := c.id(n)
			if !ok {
				return bad
			}
			col[j] = colors[v]
		}
		for j := int(ln); j < textAtlasHeight; j++ {
			col[j] = colors[0]
		}
	}
	if !private {
		if cap(ws.out) < area*4 {
			ws.out = make([]byte, area*4)
		} else {
			ws.out = ws.out[:area*4]
		}
	}
	rowAt := func(y int) []byte {
		if private {
			return dst.Row(r.Min.Y+y, r.Min.X, w)
		}
		return ws.out[y*w*4 : (y+1)*w*4]
	}
	if cap(ws.ids) < w {
		ws.ids = make([]uint16, w)
	} else {
		ws.ids = ws.ids[:w]
	}
	ids := ws.ids
	for y := 0; y < h; {
		ln, ok := c.byte()
		if !ok {
			return bad
		}
		if ln == 0 {
			row := rowAt(y)
			for x := 0; x < w; {
				run, ok := c.length(w - x)
				if !ok {
					return bad
				}
				id, ok := c.id(n)
				if !ok {
					return bad
				}
				v := colors[id]
				for j := x; j < x+run; j++ {
					binary.LittleEndian.PutUint32(row[j*4:], v)
				}
				x += run
			}
			y++
			continue
		}
		if ln > textAtlasHeight || int(ln) > h-y || ncols == 0 {
			return bad
		}
		for x := range ids {
			v, ok := c.id(ncols)
			if !ok {
				return bad
			}
			ids[x] = v
		}
		for j := 0; j < int(ln); j++ {
			row := rowAt(y + j)
			for x, id := range ids {
				binary.LittleEndian.PutUint32(row[x*4:], dict[id][j])
			}
		}
		y += int(ln)
	}
	if len(c.b) != 0 {
		return bad
	}
	if !private {
		for y := 0; y < h; y++ {
			copy(dst.Row(r.Min.Y+y, r.Min.X, w), rowAt(y))
		}
	}
	return nil
}
