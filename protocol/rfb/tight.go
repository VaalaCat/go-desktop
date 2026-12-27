package rfb

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"image"
	"image/jpeg"
	"io"

	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// Tight 7.6.7: 24-bit true-color TPIXEL is always RGB, unlike ZRLE CPIXEL.
func (p PixelFormat) tightRGB() bool {
	return p.BitsPerPixel == 32 && p.Depth == 24 && p.RedMax == 255 && p.GreenMax == 255 && p.BlueMax == 255
}
func (p PixelFormat) tbytes() int {
	if p.tightRGB() {
		return 3
	}
	return p.bytes()
}
func (p PixelFormat) tencode(dst, src []byte) {
	if !p.tightRGB() {
		p.encode(dst, src)
		return
	}
	packRGB24(dst, src)
}
func (p PixelFormat) tdecode(dst, src []byte) {
	if !p.tightRGB() {
		p.decode(dst, src)
		return
	}
	for i, j := 0, 0; i < len(src); i, j = i+3, j+4 {
		dst[j], dst[j+1], dst[j+2], dst[j+3] = src[i+2], src[i+1], src[i], 255
	}
}
func compactWrite(w io.Writer, n int) error {
	if n < 0 || n > 0x3fffff {
		return fmt.Errorf("rfb: Tight payload too large")
	}
	b := [3]byte{byte(n & 127), byte(n >> 7 & 127), byte(n >> 14)}
	k := 1
	if n >= 128 {
		b[0] |= 128
		k = 2
	}
	if n >= 16384 {
		b[1] |= 128
		k = 3
	}
	return wire.Write(w, b[:k])
}
func compactRead(r *bufio.Reader) (int, error) {
	b, e := r.ReadByte()
	if e != nil {
		return 0, e
	}
	v := int(b & 127)
	if b&128 == 0 {
		return v, nil
	}
	b, e = r.ReadByte()
	if e != nil {
		return 0, e
	}
	v |= int(b&127) << 7
	if b&128 == 0 {
		return v, nil
	}
	b, e = r.ReadByte()
	return v | int(b)<<14, e
}

type tightEncoder struct {
	raw              []byte
	indexes          []byte
	packed           []byte
	gradientResidual []byte
	compressed       bytes.Buffer
	z                *zlib.Writer
	gradientZ        *zlib.Writer
	paletteZ         *zlib.Writer
	denseGradientZ   *zlib.Writer
	denseLevel       int // zero uses the measured default; unit/benchmark override
}

func writeTightSolid(w *bufio.Writer, v [4]byte, p PixelFormat) error {
	var wirep [4]byte
	n := p.tbytes()
	p.tencode(wirep[:n], v[:])
	if err := w.WriteByte(0x80); err != nil {
		return err
	}
	return wire.Write(w, wirep[:n])
}

func (e *tightEncoder) encode(w *bufio.Writer, src frame.PixelReader, r image.Rectangle, p PixelFormat) error {
	n := p.tbytes()
	width, height := r.Dx(), r.Dy()
	size := width * height * n
	if v, ok := solidNative(src, r); ok {
		return writeTightSolid(w, v, p)
	}
	// If a bounded source probe finds both a rich palette and a useful
	// spatial predictor, generate the lossless RGB gradient directly from
	// BGRA rows. Avoid a full intermediate RGB conversion and index buffer.
	if p.tightRGB() && gradientLikelyPixels(src, r) && richColors(src, r) {
		if cap(e.gradientResidual) < size {
			e.gradientResidual = make([]byte, size)
		} else {
			e.gradientResidual = e.gradientResidual[:size]
		}
		tightGradientBGRA(e.gradientResidual, src, r)
		mode := gradientMode(e.gradientResidual)
		if err := wire.Write(w, []byte{0x40 | byte(mode)<<4, 2}); err != nil {
			return err
		}
		return e.writeData(w, e.gradientResidual, mode)
	}
	if cap(e.raw) < size {
		e.raw = make([]byte, size)
	} else {
		e.raw = e.raw[:size]
	}
	for y := 0; y < height; y++ {
		p.tencode(e.raw[y*width*n:(y+1)*width*n], src.Row(r.Min.Y+y, r.Min.X, width))
	}
	// Tight supports up to 256 palette colors. Use a bounded hash table
	// instead of a linear lookup on each desktop pixel. Stop on the first
	// 257th distinct color, so noisy rectangles never build a large map.
	// With 8-bit wire pixels only a two-color packed palette can be
	// smaller than raw.
	count := width * height
	if cap(e.indexes) < count {
		e.indexes = make([]byte, count)
	} else {
		e.indexes = e.indexes[:count]
	}
	var colors [256][4]byte
	var lookup [512]uint16 // index+1; 0 is empty, supports palette index 255
	nc, limit := 0, 256
	var lastKey uint32
	lastIndex := 0
	if n == 1 {
		limit = 2
	}
	for i := 0; i < count; i++ {
		var v [4]byte
		copy(v[:], e.raw[i*n:(i+1)*n])
		key := binary.LittleEndian.Uint32(v[:])
		// Long same-color runs are common in UI/text rectangles. Reuse the
		// preceding index instead of hashing every pixel along a flat span.
		if i > 0 && key == lastKey {
			e.indexes[i] = byte(lastIndex)
			continue
		}
		h := int((key * 0x9e3779b1) >> 23)
		k := 0
		for lookup[h] != 0 {
			k = int(lookup[h]) - 1
			if colors[k] == v {
				break
			}
			h = (h + 1) & 511
		}
		if lookup[h] == 0 {
			if nc == limit {
				nc = 257
				break
			}
			k = nc
			colors[nc] = v
			nc++
			lookup[h] = uint16(k + 1)
		}
		e.indexes[i] = byte(k)
		lastKey, lastIndex = key, k
	}
	if nc == 1 {
		if err := w.WriteByte(0x80); err != nil {
			return err
		}
		return wire.Write(w, colors[0][:n])
	}
	data := e.raw
	stream := tightRawStream
	if nc <= 256 && ((nc == 2 && (width+7)/8*height+nc*n < size) || nc > 2 && count+nc*n < size) {
		if err := wire.Write(w, []byte{0x60, 1, byte(nc - 1)}); err != nil {
			return err
		}
		// Keep palette indices on standard stream 2, away from raw
		// pixels and gradient residuals, preserving useful dictionaries
		// when desktop content alternates.
		stream = tightPaletteStream
		for i := 0; i < nc; i++ {
			if err := wire.Write(w, colors[i][:n]); err != nil {
				return err
			}
		}
		if nc == 2 {
			stride := (width + 7) / 8
			sz := stride * height
			if cap(e.packed) < sz {
				e.packed = make([]byte, sz)
			} else {
				e.packed = e.packed[:sz]
				clear(e.packed)
			}
			for y := 0; y < height; y++ {
				for x := 0; x < width; x++ {
					e.packed[y*stride+x/8] |= e.indexes[y*width+x] << uint(7-x%8)
				}
			}
			data = e.packed
		} else {
			data = e.indexes
		}
	} else if p.tightRGB() && gradientWorth(e.raw, width, height) {
		if cap(e.gradientResidual) < size {
			e.gradientResidual = make([]byte, size)
		} else {
			e.gradientResidual = e.gradientResidual[:size]
		}
		tightGradient(e.gradientResidual, e.raw, width, height)
		data = e.gradientResidual
		stream = gradientMode(data)
		if err := wire.Write(w, []byte{0x40 | byte(stream)<<4, 2}); err != nil {
			return err
		}

	} else if err := w.WriteByte(0); err != nil {
		return err
	}
	return e.writeData(w, data, stream)
}

type tightStream uint8

const (
	tightRawStream tightStream = iota
	tightGradientStream
	tightPaletteStream
	tightDenseGradientStream
)

// Extremely predictable moderate-sized gradient residuals benefit from a
// stronger deflate search. Dedicated stream 3 retains its own dictionary;
// ordinary gradients keep fast stream 1, raw stream 0, palette stream 2.
// We explicitly exclude large or complex/noisy residuals to bound CPU cost.
func gradientMode(data []byte) tightStream {
	if lossless.DenseResidual(data) {
		return tightDenseGradientStream
	}
	return tightGradientStream
}

func (e *tightEncoder) writeData(w *bufio.Writer, data []byte, mode tightStream) error {
	if len(data) < 12 {
		return wire.Write(w, data)
	}
	e.compressed.Reset()
	stream := &e.z
	level := zlib.BestSpeed
	switch mode {
	case tightGradientStream:
		stream = &e.gradientZ
	case tightPaletteStream:
		stream = &e.paletteZ
	case tightDenseGradientStream:
		stream = &e.denseGradientZ
		level = e.denseLevel
		if level == 0 {
			level = defaultDenseGradientLevel()
		}
	}
	if *stream == nil {
		z, err := zlib.NewWriterLevel(&e.compressed, level)
		if err != nil {
			return err
		}
		*stream = z
	}
	if _, err := (*stream).Write(data); err != nil {
		return err
	}
	if err := (*stream).Flush(); err != nil {
		return err
	}
	if err := compactWrite(w, e.compressed.Len()); err != nil {
		return err
	}
	return wire.Write(w, e.compressed.Bytes())
}

type tightDecoder struct {
	decodedJPEG bool
	streams     [4]deflateSegments
	scratch     []byte
	gradient    []uint32
}

func (d *tightDecoder) decode(rd *bufio.Reader, b *frame.Buffer, r image.Rectangle, p PixelFormat) error {
	d.decodedJPEG = false
	ctl, e := rd.ReadByte()
	if e != nil {
		return e
	}
	for i := 0; i < 4; i++ {
		if ctl&(1<<i) != 0 {
			d.streams[i].reset()
		}
	}
	mode := ctl >> 4
	n := p.tbytes()
	w, h := r.Dx(), r.Dy()
	if w > 2048 {
		return fmt.Errorf("rfb: Tight rectangle width > 2048")
	}
	switch mode {
	case 8:
		var tp, bgra [4]byte
		if e = wire.Read(rd, tp[:n]); e != nil {
			return e
		}
		p.tdecode(bgra[:], tp[:n])
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := b.Row(y, r.Min.X, w)
			for i := 0; i < len(row); i += 4 {
				copy(row[i:i+4], bgra[:])
			}
		}
		return nil
	case 9:
		// JPEG dimensions are checked before allocating a decoded image; full
		// lossy encoding is never sent by our default lossless server.
		sz, e := compactRead(rd)
		if e != nil {
			return e
		}
		if sz < 1 || sz > w*h*4+65536 {
			return fmt.Errorf("rfb: Tight JPEG size limit")
		}
		data := make([]byte, sz)
		if e = wire.Read(rd, data); e != nil {
			return e
		}
		cfg, e := jpeg.DecodeConfig(bytes.NewReader(data))
		if e != nil {
			return e
		}
		if cfg.Width != w || cfg.Height != h {
			return fmt.Errorf("rfb: Tight JPEG dimensions mismatch")
		}
		im, e := jpeg.Decode(bytes.NewReader(data))
		if e != nil {
			return e
		}
		for y := 0; y < h; y++ {
			row := b.Row(r.Min.Y+y, r.Min.X, w)
			for x := 0; x < w; x++ {
				rr, g, bl, _ := im.At(x+im.Bounds().Min.X, y+im.Bounds().Min.Y).RGBA()
				i := x * 4
				row[i], row[i+1], row[i+2], row[i+3] = byte(bl>>8), byte(g>>8), byte(rr>>8), 255
			}
		}
		d.decodedJPEG = true
		return nil
	}
	// We never advertise the optional WithoutZlib pseudo-encoding.
	if mode > 7 {
		return fmt.Errorf("rfb: unsupported Tight compression mode %d", mode)
	}
	filter := byte(0)
	if mode&4 != 0 {
		filter, e = rd.ReadByte()
		if e != nil {
			return e
		}
	}
	stride := w * n
	size := stride * h
	var palette [256][4]byte
	nc := 0
	switch filter {
	case 0:
	case 1:
		c, e := rd.ReadByte()
		if e != nil {
			return e
		}
		nc = int(c) + 1
		if nc < 2 {
			return fmt.Errorf("rfb: invalid Tight palette")
		}
		for i := 0; i < nc; i++ {
			var px [4]byte
			if e = wire.Read(rd, px[:n]); e != nil {
				return e
			}
			p.tdecode(palette[i][:], px[:n])
		}
		stride = w
		if nc == 2 {
			stride = (w + 7) / 8
		}
		size = stride * h
	case 2:
		if p.BitsPerPixel == 8 {
			return fmt.Errorf("rfb: Tight gradient with 8 bit pixels")
		}
	default:
		return fmt.Errorf("rfb: unsupported Tight filter %d", filter)
	}
	var data []byte
	if size < 12 {
		if cap(d.scratch) < size {
			d.scratch = make([]byte, size)
		}
		data = d.scratch[:size]
		if e = wire.Read(rd, data); e != nil {
			return e
		}
	} else {
		sz, e := compactRead(rd)
		if e != nil {
			return e
		}
		data, e = d.streams[mode&3].read(rd, sz, int64(size))
		if e != nil {
			return e
		}
		if len(data) != size {
			return fmt.Errorf("rfb: Tight filtered size mismatch")
		}
	}
	switch filter {
	case 0:
		for y := 0; y < h; y++ {
			p.tdecode(b.Row(r.Min.Y+y, r.Min.X, w), data[y*stride:(y+1)*stride])
		}
	case 1:
		for y := 0; y < h; y++ {
			dst := b.Row(r.Min.Y+y, r.Min.X, w)
			row := data[y*stride : (y+1)*stride]
			for x := 0; x < w; x++ {
				var idx int
				if nc == 2 {
					idx = int(row[x/8] >> uint(7-x%8) & 1)
				} else {
					idx = int(row[x])
				}
				if idx >= nc {
					return fmt.Errorf("rfb: Tight palette index out of bounds")
				}
				copy(dst[x*4:x*4+4], palette[idx][:])
			}
		}
	case 2:
		return d.decodeGradient(b, r, p, data)
	}
	return nil
}
func (d *tightDecoder) decodeGradient(b *frame.Buffer, r image.Rectangle, p PixelFormat, data []byte) error {
	w, h, n := r.Dx(), r.Dy(), p.tbytes()
	if p.tightRGB() {
		decodeTightRGBGradient(b, r, data)
		return nil
	}
	sz := w * 3
	if cap(d.gradient) < sz {
		d.gradient = make([]uint32, sz)
	} else {
		d.gradient = d.gradient[:sz]
		clear(d.gradient)
	}
	// Components are stored in negotiated precision, then scaled to BGRA.
	maxs := [3]uint16{p.RedMax, p.GreenMax, p.BlueMax}
	shifts := [3]uint8{p.RedShift, p.GreenShift, p.BlueShift}
	// >8-bit channel precisions are supported by the RFB format but rare;
	// use uint32 scratch to retain each component exactly across rows.
	prev := d.gradient
	for y := 0; y < h; y++ {
		var left, ul [3]uint32
		dst := b.Row(r.Min.Y+y, r.Min.X, w)
		for x := 0; x < w; x++ {
			off := (y*w + x) * n
			var delta [3]uint32
			if p.tightRGB() {
				delta = [3]uint32{uint32(data[off]), uint32(data[off+1]), uint32(data[off+2])}
			} else {
				var v uint32
				for k := 0; k < n; k++ {
					i := k
					if p.BigEndian {
						i = n - 1 - k
					}
					v |= uint32(data[off+i]) << uint(k*8)
				}
				for k := 0; k < 3; k++ {
					delta[k] = (v >> shifts[k]) & uint32(maxs[k])
				}
			}
			var value [3]uint32
			for k := 0; k < 3; k++ {
				up := prev[x*3+k]
				pred := max(0, min(int(maxs[k]), int(left[k])+int(up)-int(ul[k])))
				value[k] = (delta[k] + uint32(pred)) & uint32(maxs[k])
				prev[x*3+k] = value[k]
				ul[k] = up
				left[k] = value[k]
			}
			i := x * 4
			dst[i], dst[i+1], dst[i+2], dst[i+3] = scaleFrom(value[2], p.BlueMax), scaleFrom(value[1], p.GreenMax), scaleFrom(value[0], p.RedMax), 255
		}
	}
	return nil
}

// Sample a bounded grid before paying for the filter. Select only where a
// majority of predicted residuals are near zero and raw adjacent pixels are
// not already mostly identical (already compressible via DEFLATE).
func gradientWorth(raw []byte, w, h int) bool {
	if w < 8 || h < 8 || w*h < 512 {
		return false
	}
	stride := w * 3
	step := max(1, (w*h)/256)
	n, near, equal := 0, 0, 0
	for pos := 0; pos < w*h; pos += step {
		x, y := pos%w, pos/w
		if x == 0 || y == 0 {
			continue
		}
		i := y*stride + x*3
		for k := 0; k < 3; k++ {
			j := i + k
			pred := max(0, min(255, int(raw[j-3])+int(raw[j-stride])-int(raw[j-stride-3])))
			d := byte(int(raw[j]) - pred)
			if d <= 4 || d >= 252 {
				near++
			}
			if raw[j] == raw[j-3] {
				equal++
			}
			n++
		}
	}
	return n > 0 && near*100 >= n*55 && equal*100 < n*65
}
func tightGradient(dst, raw []byte, w, h int) {
	stride := w * 3
	// First row: no up/upper-left component. First column: up only.
	copy(dst[:3], raw[:3])
	for i := 3; i < stride; i++ {
		dst[i] = raw[i] - raw[i-3]
	}
	for y := 1; y < h; y++ {
		a := y * stride
		for k := 0; k < 3; k++ {
			dst[a+k] = raw[a+k] - raw[a-stride+k]
		}
		for i := a + 3; i < a+stride; i++ {
			p := max(0, min(255, int(raw[i-3])+int(raw[i-stride])-int(raw[i-stride-3])))
			dst[i] = raw[i] - byte(p)
		}
	}
}

// Protocol-independent packed RGB predictor and decoder are shared with Session.
func tightGradientBGRA(dst []byte, src frame.PixelReader, r image.Rectangle) {
	lossless.EncodeGradient(dst, src, r)
}
func decodeTightRGBGradient(b *frame.Buffer, r image.Rectangle, data []byte) {
	lossless.DecodeGradient(b, r, data)
}
func richColors(src frame.PixelReader, r image.Rectangle) bool { return lossless.RichColors(src, r) }
func gradientLikelyPixels(src frame.PixelReader, r image.Rectangle) bool {
	return lossless.GradientLikely(src, r)
}
