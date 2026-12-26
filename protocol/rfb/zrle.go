package rfb

// ZRLE: RFC 6143 section 7.7.6. One zlib stream per connection, flushed
// at each rectangle. No palette reuse. Small rectangles can remain Raw.
import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"image"
	"io"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/rectplan"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// cpixel is the contiguous on-wire span containing the negotiated channels.
// Prefer the least significant three bytes when either span could be used.
func (p PixelFormat) cpixel() (offset, n int) {
	n = p.bytes()
	if n != 4 || p.Depth > 24 {
		return 0, n
	}
	used := uint32(p.RedMax)<<p.RedShift | uint32(p.GreenMax)<<p.GreenShift | uint32(p.BlueMax)<<p.BlueShift
	if used&0xff000000 == 0 {
		if p.BigEndian {
			return 1, 3
		}
		return 0, 3
	}
	if used&255 == 0 {
		if p.BigEndian {
			return 0, 3
		}
		return 1, 3
	}
	return 0, 4
}

type zrleEncoder struct {
	compressed           bytes.Buffer
	fast, short, huffman *flate.Writer
	active               *flate.Writer
	started              bool
	// fixed-size scratch reused across tiles and updates
	pix     [64 * 64 * 4]byte
	row     [64 * 4]byte
	rowAlt  [64 * 4]byte
	indexes [64 * 64]byte
	palette [127][4]byte
	tile    []byte
}

// ZRLE is one continuous zlib stream. A compressor can start with a fresh
// empty dictionary at any sync-flushed block boundary; the peer's longer
// dictionary remains valid because the new blocks never reference old bytes.
// Large/noisy filtered payloads stay on BestSpeed. The short compressor
// avoids Go's fast deflate path storing <=32 filtered bytes uncompressed,
// a common case for solid desktop regions.
type zrleDeflateMode uint8

const (
	zrleFast zrleDeflateMode = iota
	zrleShort
	zrleHuffman
)

func (e *zrleEncoder) selectWriter(mode zrleDeflateMode) (*flate.Writer, error) {
	target := &e.fast
	level := flate.BestSpeed
	switch mode {
	case zrleShort:
		target, level = &e.short, 7
	case zrleHuffman:
		target, level = &e.huffman, flate.HuffmanOnly
	}
	if !e.started {
		e.compressed.Write([]byte{0x78, 0x01}) // zlib header: deflate, 32 KiB, no dictionary
		e.started = true
	}
	if *target == nil {
		w, err := flate.NewWriter(&e.compressed, level)
		if err != nil {
			return nil, err
		}
		*target = w
	} else if e.active != *target {
		// Changing encoders discards encoder history; references must not
		// refer to bytes produced by the other encoder.
		(*target).Reset(&e.compressed)
	}
	e.active = *target
	return e.active, nil
}

// Raw true-color tiles often have weak LZ repetition but strongly skewed
// local byte histograms (e.g. smooth image tiles). The Go speed compressor
// can choose stored blocks for these. Bounded sampling identifies that case
// and uses a local Huffman block per tile; uniformly random or repetitive
// data remains on the fast LZ path. This is ordinary DEFLATE, not a new RFB
// encoding, and all modes keep one zlib header and byte-aligned boundaries.
func huffmanTileWorth(data []byte) bool {
	if len(data) < 1024 || data[0] != 0 {
		return false
	}
	data = data[1:]
	var histogram [256]uint16
	var keys [128]uint32
	var seen [128]bool
	step := max(1, len(data)/768) | 1
	if step%3 == 0 {
		step += 2
	}
	n, collisions, repeats, probes := 0, 0, 0, 0
	for i := 0; i < len(data); i += step {
		v := data[i]
		collisions += int(histogram[v])
		histogram[v]++
		n++
		if n%4 == 0 && i+4 <= len(data) {
			key := binary.LittleEndian.Uint32(data[i:])
			h := int((key * 0x9e3779b1) >> 25)
			if seen[h] && keys[h] == key {
				repeats++
			}
			seen[h] = true
			keys[h] = key
			probes++
		}
	}
	// Effective alphabet < 200 (uniform noise ~=256) with few repeated
	// sampled 4-byte windows. Exact encoder may still choose stored block.
	return collisions*2*200 > n*(n-1) && repeats*12 < probes
}

func (e *zrleEncoder) encode(w *bufio.Writer, src frame.PixelReader, r image.Rectangle, p PixelFormat) error {
	return e.encodeRegion(w, src, r, p, nil)
}

// encodeRegion uses a byte-proven solid pixel to avoid reading its tiles a
// second time. It follows the same continuous zlib stream and flush rules.
func (e *zrleEncoder) encodeRegion(w *bufio.Writer, src frame.PixelReader, r image.Rectangle, p PixelFormat, solid *[4]byte) error {
	e.compressed.Reset()
	var solidTile [5]byte
	var solidData []byte
	if solid != nil {
		off, n := p.cpixel()
		var wirep [4]byte
		p.encode(wirep[:p.bytes()], solid[:])
		solidTile[0] = 1
		copy(solidTile[1:], wirep[off:off+n])
		solidData = solidTile[:n+1]
	}
	var prefix [128]byte
	nPrefix := 0
	var z *flate.Writer
	var mode zrleDeflateMode
	pending := false
	flush := func() error {
		if !pending {
			return nil
		}
		if err := z.Flush(); err != nil {
			return err
		}
		pending = false
		return nil
	}
	selectMode := func(next zrleDeflateMode) error {
		if z != nil && mode == next {
			return nil
		}
		if err := flush(); err != nil {
			return err
		}
		var err error
		z, err = e.selectWriter(next)
		mode = next
		return err
	}
	write := func(data []byte) error {
		if len(data) == 0 {
			return nil
		}
		if _, err := z.Write(data); err != nil {
			return err
		}
		pending = true
		return nil
	}
	for y := r.Min.Y; y < r.Max.Y; y += 64 {
		for x := r.Min.X; x < r.Max.X; x += 64 {
			t := image.Rect(x, y, min(x+64, r.Max.X), min(y+64, r.Max.Y))
			data := solidData
			if solid == nil {
				data = e.encodeTile(src, t, p)
			}
			if z == nil && nPrefix+len(data) <= len(prefix) {
				nPrefix += copy(prefix[nPrefix:], data)
				continue
			}
			next := zrleFast
			if huffmanTileWorth(data) {
				next = zrleHuffman
			}
			if err := selectMode(next); err != nil {
				return err
			}
			if nPrefix > 0 {
				if err := write(prefix[:nPrefix]); err != nil {
					return err
				}
				nPrefix = 0
			}
			if err := write(data); err != nil {
				return err
			}
			// A separate Huffman block preserves local tile entropy instead
			// of averaging distributions across the desktop.
			if next == zrleHuffman {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	if z == nil {
		if err := selectMode(zrleShort); err != nil {
			return err
		}
		if err := write(prefix[:nPrefix]); err != nil {
			return err
		}
	}
	if err := flush(); err != nil {
		return err
	}
	var h [4]byte
	wire.Put32(h[:], uint32(e.compressed.Len()))
	if err := wire.Write(w, h[:]); err != nil {
		return err
	}
	return wire.Write(w, e.compressed.Bytes())
}
func (e *zrleEncoder) encodeTile(src frame.PixelReader, r image.Rectangle, p PixelFormat) []byte {
	return e.encodeTileMode(src, r, p, true)
}

func (e *zrleEncoder) encodeTileMode(src frame.PixelReader, r image.Rectangle, p PixelFormat, nativePalette bool) []byte {
	off, n := p.cpixel()
	step := p.bytes()
	w, h := r.Dx(), r.Dy()
	count := w * h
	// Most desktop tiles are solid. Check a single row for uniformity and
	// compare remaining rows using the optimized bytes.Equal path.
	if v, ok := e.solidTile(src, r); ok {
		var wirep [4]byte
		p.encode(wirep[:step], v[:])
		e.tile = append(e.tile[:0], 1)
		e.tile = append(e.tile, wirep[off:off+n]...)
		return e.tile
	}
	// The common desktop format already stores exact RGB in the low
	// 24 bits of its native pixels. Low-color tiles need only a palette
	// and indices, not a complete packed-RGB intermediate. A small
	// probe rejects dense data and the 17th color bounds fallback work.
	if nativePalette && p == DefaultPixelFormat() && count >= 256 {
		if colors := e.nativeSmallPalette(src, r); colors != 0 {
			if data := e.paletteTile(colors, n, w, h); data != nil {
				return data
			}
		}
	}
	pix := e.pix[:count*n]
	j := 0
	if p == DefaultPixelFormat() {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := e.nativeRow(src, y, r.Min.X, w)
			packBGR24(pix[j:j+w*3], row)
			j += w * 3
		}
	} else {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := e.row[:w*step]
			p.encode(row, src.Row(y, r.Min.X, w))
			for i := 0; i < len(row); i += step {
				copy(pix[j:j+n], row[i+off:i+off+n])
				j += n
			}
		}
	}
	// ZRLE packed palettes permit 2..16 colors; palette RLE permits up to
	// 127. A fixed open-addressed table avoids per-pixel linear searches.
	// In noisy tiles the 128th color stops palette analysis immediately.
	var lookup [256]uint8 // palette index+1; zero = unused
	colors := 0
	var lastKey uint32
	lastIndex := 0
	for i := 0; i < count; i++ {
		var v [4]byte
		copy(v[:], pix[i*n:(i+1)*n])
		key := binary.LittleEndian.Uint32(v[:])
		if i > 0 && key == lastKey {
			e.indexes[i] = byte(lastIndex)
			continue
		}
		h := int((key * 0x9e3779b1) >> 24)
		k := 0
		for lookup[h] != 0 {
			k = int(lookup[h]) - 1
			if e.palette[k] == v {
				break
			}
			h = (h + 1) & 255
		}
		if lookup[h] == 0 {
			if colors == 127 {
				colors = 128
				break
			}
			k = colors
			e.palette[k] = v
			colors++
			lookup[h] = byte(k + 1)
		}
		e.indexes[i] = byte(k)
		lastKey, lastIndex = key, k
	}
	if colors <= 127 {
		if data := e.paletteTile(colors, n, w, h); data != nil {
			return data
		}
	}
	e.tile = e.tile[:0]
	best, mode := 1+len(pix), byte(0)
	if colors > 127 && rleLikely(pix, n, count) {
		sz := 1
		for i := 0; i < count && sz < best; {
			j := i + 1
			v := cpixelKey(pix[i*n : (i+1)*n])
			for j < count && cpixelKey(pix[j*n:(j+1)*n]) == v {
				j++
			}
			sz += n + 1 + (j-i-1)/255
			i = j
		}
		if sz < best {
			mode = 128
		}
	}
	e.tile = append(e.tile, mode)
	if mode == 0 {
		e.tile = append(e.tile, pix...)
		return e.tile
	}
	for i := 0; i < count; {
		j := i + 1
		v := cpixelKey(pix[i*n : (i+1)*n])
		for j < count && cpixelKey(pix[j*n:(j+1)*n]) == v {
			j++
		}
		e.tile = append(e.tile, pix[i*n:(i+1)*n]...)
		e.tile = appendRun(e.tile, j-i-1)
		i = j
	}
	return e.tile
}

// Reuse conversion scratch for immutable banded snapshots: a requested
// row spanning an overlay may otherwise allocate a temporary on every read.
func (e *zrleEncoder) nativeRow(src frame.PixelReader, y, x, w int) []byte {
	if r, ok := src.(frame.ScratchPixelReader); ok {
		return r.RowWithScratch(y, x, w, e.row[:w*4])
	}
	return src.Row(y, x, w)
}

func (e *zrleEncoder) solidTile(src frame.PixelReader, r image.Rectangle) ([4]byte, bool) {
	if rows, ok := src.(frame.ScratchPixelReader); ok {
		pixel, solid := rectplan.Solid(func(y, x, w, lane int) []byte {
			scratch := e.row[:w*4]
			if lane != 0 {
				scratch = e.rowAlt[:w*4]
			}
			return rows.RowWithScratch(y, x, w, scratch)
		}, r)
		return nativePixelBytes(pixel), solid
	}
	return solidNative(src, r)
}

func nativeRGB(p []byte) uint32 { return binary.LittleEndian.Uint32(p) & 0xffffff }

// nativeSmallPalette represents up to 16 exact wire colors directly from
// BGRA bytes; zero means fall back to the general conversion/palette path.
func (e *zrleEncoder) nativeSmallPalette(src frame.PixelReader, r image.Rectangle) int {
	w, h := r.Dx(), r.Dy()
	if w < 2 {
		return 0
	}
	probe := false
	for _, y := range [...]int{r.Min.Y, r.Min.Y + h/2} {
		row := e.nativeRow(src, y, r.Min.X, w)
		for _, x := range [...]int{0, (w - 2) / 2, w - 2} {
			if nativeRGB(row[x*4:]) == nativeRGB(row[(x+1)*4:]) {
				probe = true
				break
			}
		}
		if probe {
			break
		}
	}
	if !probe {
		return 0
	}
	var lookup [32]uint8
	var keys [16]uint32
	colors, j, lastIndex := 0, 0, 0
	var last uint32
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := e.nativeRow(src, y, r.Min.X, w)
		for x := 0; x < w; x++ {
			key := nativeRGB(row[x*4:])
			if j > 0 && key == last {
				e.indexes[j] = byte(lastIndex)
				j++
				continue
			}
			slot := int((key * 0x9e3779b1) >> 27)
			idx := 0
			for lookup[slot] != 0 {
				idx = int(lookup[slot]) - 1
				if keys[idx] == key {
					break
				}
				slot = (slot + 1) & 31
			}
			if lookup[slot] == 0 {
				if colors == 16 {
					return 0
				}
				idx = colors
				colors++
				keys[idx] = key
				binary.LittleEndian.PutUint32(e.palette[idx][:], key)
				lookup[slot] = uint8(idx + 1)
			}
			e.indexes[j] = byte(idx)
			last, lastIndex = key, idx
			j++
		}
	}
	return colors
}

// paletteTile chooses the same standard ZRLE packed-palette or palette-RLE
// representation as the general encoder. A packed palette that already
// beats the accumulated run bytes can stop the RLE cost scan early.
func (e *zrleEncoder) paletteTile(colors, n, w, h int) []byte {
	e.tile = e.tile[:0]
	count := w * h
	if colors == 1 {
		e.tile = append(e.tile, 1)
		e.tile = append(e.tile, e.palette[0][:n]...)
		return e.tile
	}
	best, mode := 1+count*n, byte(0)
	if colors <= 16 {
		bits := paletteBits(colors)
		size := 1 + colors*n + h*((w*bits+7)/8)
		if size < best {
			best, mode = size, byte(colors)
		}
	}
	sz := 1 + colors*n
	for i := 0; i < count && sz < best; {
		j := i + 1
		for j < count && e.indexes[j] == e.indexes[i] {
			j++
		}
		sz++
		if j-i > 1 {
			sz += 1 + (j-i-1)/255
		}
		i = j
	}
	if sz < best {
		mode = byte(128 + colors)
	}
	if mode == 0 {
		return nil
	}
	e.tile = append(e.tile, mode)
	for i := 0; i < colors; i++ {
		e.tile = append(e.tile, e.palette[i][:n]...)
	}
	if mode >= 130 {
		for i := 0; i < count; {
			j := i + 1
			for j < count && e.indexes[j] == e.indexes[i] {
				j++
			}
			index := e.indexes[i]
			if j-i == 1 {
				e.tile = append(e.tile, index)
			} else {
				e.tile = append(e.tile, index|128)
				e.tile = appendRun(e.tile, j-i-1)
			}
			i = j
		}
		return e.tile
	}
	bits := paletteBits(colors)
	for y := 0; y < h; y++ {
		var out byte
		shift := 8
		for x := 0; x < w; x++ {
			shift -= bits
			out |= e.indexes[y*w+x] << shift
			if shift == 0 {
				e.tile = append(e.tile, out)
				out = 0
				shift = 8
			}
		}
		if shift != 8 {
			e.tile = append(e.tile, out)
		}
	}
	return e.tile
}

func appendRun(dst []byte, rest int) []byte {
	for rest >= 255 {
		dst = append(dst, 255)
		rest -= 255
	}
	return append(dst, byte(rest))
}
func cpixelKey(p []byte) uint32 {
	switch len(p) {
	case 1:
		return uint32(p[0])
	case 2:
		return uint32(binary.LittleEndian.Uint16(p))
	case 3:
		return uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16
	default:
		return binary.LittleEndian.Uint32(p)
	}
}
func rleLikely(pix []byte, n, count int) bool {
	step := max(1, count/128)
	runs, probes := 0, 0
	for i := 1; i < count; i += step {
		if cpixelKey(pix[i*n:(i+1)*n]) == cpixelKey(pix[(i-1)*n:i*n]) {
			runs++
		}
		probes++
	}
	return runs*(n+1) > probes
}

func paletteBits(n int) int {
	if n <= 2 {
		return 1
	}
	if n <= 4 {
		return 2
	}
	return 4
}

// Decode a byte-aligned, sync-flushed ZRLE segment using the trailing 32KiB
// of the preceding decompressed segments as DEFLATE history. We append a
// local empty final block, not a new zlib header. This avoids blocking on an
// invalid short rectangle while keeping the connection's dictionary intact.
// RFC 6143 guarantees a byte boundary after each rectangle. A missing flush,
// bad header, excessive data, bad palette index or incomplete tile is fatal.
type deflateSegments struct {
	started    bool
	dict       []byte
	compressed []byte
	raw        bytes.Buffer
	inflater   io.ReadCloser
}

type zrleDecoder struct{ stream deflateSegments }

func (d *zrleDecoder) decode(rd io.Reader, b *frame.Buffer, r image.Rectangle, p PixelFormat) error {
	var h [4]byte
	if err := wire.Read(rd, h[:]); err != nil {
		return err
	}
	n64 := uint64(wire.U32(h[:]))
	_, n := p.cpixel()
	tiles := ((r.Dx() + 63) / 64) * ((r.Dy() + 63) / 64)
	// Even adversarial RLE (each run length 1) plus largest palette has this
	// upper bound. A generous compressed limit also covers DEFLATE overhead.
	limit := int64(r.Dx())*int64(r.Dy())*int64(n+1) + int64(tiles)*513
	if n64 < 5 || n64 > uint64(limit+limit/8+65536) {
		return fmt.Errorf("rfb: invalid ZRLE compressed length %d", n64)
	}
	decoded, err := d.stream.read(rd, int(n64), limit)
	if err != nil {
		return err
	}
	tr := bytes.NewReader(decoded)
	for y := r.Min.Y; y < r.Max.Y; y += 64 {
		for x := r.Min.X; x < r.Max.X; x += 64 {
			if err := decodeZRLETile(tr, b, image.Rect(x, y, min(x+64, r.Max.X), min(y+64, r.Max.Y)), p); err != nil {
				return err
			}
		}
	}
	if tr.Len() != 0 {
		return fmt.Errorf("rfb: excess ZRLE tile data")
	}
	return nil
}
func (d *deflateSegments) reset() { d.started = false; d.dict = d.dict[:0] }
func (d *deflateSegments) read(rd io.Reader, size int, limit int64) ([]byte, error) {
	if size < 5 || int64(size) > limit+limit/8+65536 {
		return nil, fmt.Errorf("rfb: invalid compressed segment length %d", size)
	}

	if cap(d.compressed) < size+5 {
		d.compressed = make([]byte, size+5)
	} else {
		d.compressed = d.compressed[:size+5]
	}
	if err := wire.Read(rd, d.compressed[:size]); err != nil {
		return nil, err
	}
	data := d.compressed[:size]
	if !bytes.HasSuffix(data, []byte{0, 0, 255, 255}) {
		return nil, fmt.Errorf("rfb: compressed stream missing sync flush")
	}
	if !d.started {
		if len(data) < 7 || data[0]&15 != 8 || data[0]>>4 > 7 || data[1]&32 != 0 || binary.BigEndian.Uint16(data[:2])%31 != 0 {
			return nil, fmt.Errorf("rfb: invalid compressed stream zlib header")
		}
		data = data[2:]
		d.started = true
	}
	data = append(data, 1, 0, 0, 255, 255) // local empty BFINAL stored block
	source := bytes.NewReader(data)
	if d.inflater == nil {
		d.inflater = flate.NewReaderDict(source, d.dict)
	} else if err := d.inflater.(flate.Resetter).Reset(source, d.dict); err != nil {
		return nil, err
	}
	d.raw.Reset()
	_, err := d.raw.ReadFrom(io.LimitReader(d.inflater, limit+1))
	if err != nil {
		return nil, fmt.Errorf("rfb: compressed stream inflate: %w", err)
	}
	if int64(d.raw.Len()) > limit || source.Len() != 0 {
		return nil, fmt.Errorf("rfb: compressed stream inflated data limit or premature end")
	}
	decoded := d.raw.Bytes()
	if len(decoded) >= 32768 {
		d.dict = append(d.dict[:0], decoded[len(decoded)-32768:]...)
	} else {
		if len(d.dict)+len(decoded) > 32768 {
			keep := 32768 - len(decoded)
			copy(d.dict, d.dict[len(d.dict)-keep:])
			d.dict = d.dict[:keep]
		}
		d.dict = append(d.dict, decoded...)
	}
	return decoded, nil
}
func decodeZRLETile(rd *bytes.Reader, b *frame.Buffer, r image.Rectangle, p PixelFormat) error {
	sub, e := rd.ReadByte()
	if e != nil {
		return e
	}
	off, n := p.cpixel()
	step := p.bytes()
	w, h := r.Dx(), r.Dy()
	count := w * h
	readPixel := func() (v [4]byte, err error) {
		var wirep [4]byte
		_, err = io.ReadFull(rd, wirep[off:off+n])
		if err == nil {
			p.decode(v[:], wirep[:step])
		}
		return
	}
	var palette [127][4]byte
	pc := int(sub & 127)
	if sub == 129 || (sub >= 17 && sub <= 127) {
		return fmt.Errorf("rfb: invalid ZRLE tile subencoding %d", sub)
	}
	for i := 0; i < pc; i++ {
		v, e := readPixel()
		if e != nil {
			return e
		}
		palette[i] = v
	}
	pos := 0
	put := func(v [4]byte, run int) error {
		if run <= 0 || run > count-pos {
			return fmt.Errorf("rfb: ZRLE run outside tile")
		}
		for run > 0 {
			take := min(run, w-pos%w)
			row := b.Row(r.Min.Y+pos/w, r.Min.X+pos%w, take)
			for i := 0; i < len(row); i += 4 {
				copy(row[i:i+4], v[:])
			}
			pos += take
			run -= take
		}
		return nil
	}
	readRun := func() (int, error) {
		run := 1
		for {
			v, e := rd.ReadByte()
			if e != nil {
				return 0, e
			}
			run += int(v)
			if run > count-pos {
				return 0, fmt.Errorf("rfb: ZRLE run overflow")
			}
			if v != 255 {
				return run, nil
			}
		}
	}
	switch {
	case sub == 0:
		// Fast raw tiles: consume a whole row and expand CPIXEL to PIXEL.
		var unpack [64 * 4]byte
		var packed [64 * 4]byte
		for y := r.Min.Y; y < r.Max.Y; y++ {
			if _, e := io.ReadFull(rd, packed[:w*n]); e != nil {
				return e
			}
			dst := b.Row(y, r.Min.X, w)
			if p == DefaultPixelFormat() {
				for x := 0; x < w; x++ {
					i, j := x*3, x*4
					dst[j], dst[j+1], dst[j+2], dst[j+3] = packed[i], packed[i+1], packed[i+2], 255
				}
			} else {
				clear(unpack[:w*step])
				for x := 0; x < w; x++ {
					copy(unpack[x*step+off:x*step+off+n], packed[x*n:x*n+n])
				}
				p.decode(dst, unpack[:w*step])
			}
		}
		return nil
	case sub == 1:
		return put(palette[0], count)
	case sub <= 16:
		bits := paletteBits(pc)
		for y := 0; y < h; y++ {
			var v byte
			left := 0
			for x := 0; x < w; x++ {
				if left == 0 {
					v, e = rd.ReadByte()
					if e != nil {
						return e
					}
					left = 8
				}
				left -= bits
				i := int(v>>left) & ((1 << bits) - 1)
				if i >= pc {
					return fmt.Errorf("rfb: invalid ZRLE palette index")
				}
				if e = put(palette[i], 1); e != nil {
					return e
				}
			}
		}
		return nil
	case sub == 128:
		for pos < count {
			v, e := readPixel()
			if e != nil {
				return e
			}
			run, e := readRun()
			if e != nil {
				return e
			}
			if e = put(v, run); e != nil {
				return e
			}
		}
	default:
		for pos < count {
			i, e := rd.ReadByte()
			if e != nil {
				return e
			}
			idx := int(i & 127)
			if idx >= pc {
				return fmt.Errorf("rfb: invalid ZRLE RLE palette index")
			}
			run := 1
			if i&128 != 0 {
				run, e = readRun()
				if e != nil {
					return e
				}
			}
			if e = put(palette[idx], run); e != nil {
				return e
			}
		}
	}
	return nil
}

func solidNative(src frame.PixelReader, r image.Rectangle) ([4]byte, bool) {
	row := src.Row(r.Min.Y, r.Min.X, r.Dx())
	var v [4]byte
	copy(v[:], row)
	first := binary.LittleEndian.Uint32(row)
	for i := 4; i < len(row); i += 4 {
		if binary.LittleEndian.Uint32(row[i:]) != first {
			return v, false
		}
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		if !bytes.Equal(row, src.Row(y, r.Min.X, r.Dx())) {
			return v, false
		}
	}
	return v, true
}
