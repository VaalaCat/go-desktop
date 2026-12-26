package lossless

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"math/bits"

	"github.com/VaalaCat/go-desktop/frame"
)

// SelectSecondaryMotionReference tests whether another proven motion
// vector explains a material fraction of the first source's mismatches.
// Like the primary selection, this is only a bounded nomination.
func SelectSecondaryMotionReference(previous, current frame.PixelReader, r image.Rectangle, primary image.Point, vectors []image.Point) (image.Point, bool) {
	if previous == nil || current == nil || r.Empty() || !r.In(current.Bounds()) || previous.Bounds() != current.Bounds() {
		return image.Point{}, false
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 4096 || area > MaxMotionMaskPixels {
		return image.Point{}, false
	}
	valid, off, ok := motionReferenceRegion(previous.Bounds(), r, primary)
	if !ok {
		return image.Point{}, false
	}
	type sample struct {
		p     image.Point
		value [4]byte
	}
	var misses [144]sample
	count, total, first := 0, 0, 0
	n := int(area)
	step := max(1, n/128) | 1
	for i := 0; i < n && total < len(misses); i += step {
		p := image.Pt(r.Min.X+i%r.Dx(), r.Min.Y+i/r.Dx())
		row := current.Row(p.Y, p.X, 1)
		if len(row) != 4 {
			return image.Point{}, false
		}
		total++
		if p.In(valid) && bytes.Equal(row, previous.Row(p.Y+off.Y, p.X+off.X, 1)) {
			first++
			continue
		}
		misses[count].p = p
		copy(misses[count].value[:], row)
		count++
	}
	if count == 0 || total == 0 {
		return image.Point{}, false
	}
	best := 0
	var source image.Point
	for _, v := range vectors {
		if v == off {
			continue
		}
		bounds := previous.Bounds()
		if v.X <= -bounds.Dx() || v.X >= bounds.Dx() || v.Y <= -bounds.Dy() || v.Y >= bounds.Dy() {
			continue
		}
		valid, _, ok := motionReferenceRegion(bounds, r, r.Min.Add(v))
		if !ok {
			continue
		}
		hit := 0
		for _, p := range misses[:count] {
			if p.p.In(valid) && bytes.Equal(p.value[:], previous.Row(p.p.Y+v.Y, p.p.X+v.X, 1)) {
				hit++
			}
		}
		if hit > best {
			best, source = hit, r.Min.Add(v)
		}
	}
	return source, best*100 >= total*12 && (first+best)*100 >= total*65
}

// spreadMask converts eight mask bits to the low bits of eight two-bit
// selectors. Combining two exact mismatch masks identifies either
// reference or the literal case without a branch per pixel.
var spreadMask = func() (table [256]uint16) {
	for i := range table {
		for k := 0; k < 8; k++ {
			table[i] |= uint16(i>>k&1) << uint(k*2)
		}
	}
	return
}()

// referenceMismatch marks every pixel that differs from the translated
// reference, including those outside reference geometry. Padding is zero.
func referenceMismatch(mask, b, a []byte, left, right, width int) {
	clear(mask)
	for x := 0; x < left; x++ {
		mask[x>>3] |= 1 << uint(x&7)
	}
	for x := right; x < width; x++ {
		mask[x>>3] |= 1 << uint(x&7)
	}
	begin, end := (left+7)&^7, right&^7
	if begin < end {
		sparseRowMask(mask[begin/8:end/8], a[(begin-left)*4:(end-left)*4], b[begin*4:end*4])
	} else {
		begin, end = right, right
	}
	compare := func(from, to int) {
		for x := from; x < to; x++ {
			if binary.LittleEndian.Uint32(b[x*4:]) != binary.LittleEndian.Uint32(a[(x-left)*4:]) {
				mask[x>>3] |= 1 << uint(x&7)
			}
		}
	}
	compare(left, begin)
	compare(end, right)
}
func translatedRow(previous frame.PixelReader, valid image.Rectangle, r image.Rectangle, off image.Point, y int) ([]byte, int, int, error) {
	if y < valid.Min.Y || y >= valid.Max.Y {
		return nil, 0, 0, nil
	}
	left, right := valid.Min.X-r.Min.X, valid.Max.X-r.Min.X
	row := previous.Row(y+off.Y, valid.Min.X+off.X, right-left)
	if len(row) != (right-left)*4 {
		return nil, 0, 0, errors.New("lossless: invalid selector reference row")
	}
	return row, left, right, nil
}

// EncodeMotionSelectors uses two exact translated references and literal
// pixels. Return storage belongs to the worker until its next mask/selector
// call; each source is independent of the other and of the destination.
func (w *RectWorkspace) EncodeMotionSelectors(previous, current frame.PixelReader, r image.Rectangle, first, second image.Point) ([]byte, error) {
	w.motion.Reset()
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) || first == second {
		return nil, nil
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 4096 || area > MaxMotionMaskPixels {
		return nil, nil
	}
	n, width := int(area), r.Dx()
	valid1, off1, ok1 := motionReferenceRegion(previous.Bounds(), r, first)
	valid2, off2, ok2 := motionReferenceRegion(previous.Bounds(), r, second)
	if !ok1 || !ok2 {
		return nil, nil
	}
	// Keep the selector stream and row-major literals in one bounded
	// worker arena. Appending literals may grow it; selector offsets
	// remain valid without a second copy or separate allocation.
	maskSize := (n + 3) / 4
	block := acquireBytes(maskSize)
	raw := block.data
	clear(raw)
	defer func() { block.data = raw; releaseBytes(block) }()
	rowLen := (width + 7) / 8
	rowScratch := acquireBytes(2 * rowLen)
	defer releaseBytes(rowScratch)
	m1, m2 := rowScratch.data[:rowLen], rowScratch.data[rowLen:]
	bpp := 4
	if Opaque(current, r) {
		bpp = 3
	}
	literals := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		b := current.Row(y, r.Min.X, width)
		if len(b) != width*4 {
			return nil, errors.New("lossless: invalid selector row")
		}
		a1, l1, r1, err := translatedRow(previous, valid1, r, off1, y)
		if err != nil {
			return nil, err
		}
		a2, l2, r2, err := translatedRow(previous, valid2, r, off2, y)
		if err != nil {
			return nil, err
		}
		referenceMismatch(m1, b, a1, l1, r1, width)
		referenceMismatch(m2, b, a2, l2, r2, width)
		base := (y - r.Min.Y) * width
		if width%8 == 0 {
			for k, a := range m1 {
				if a == 0 {
					continue
				}
				c := m2[k]
				literal := a & c
				value := spreadMask[a&^c] | spreadMask[literal]<<1
				i := base/4 + k*2
				binary.LittleEndian.PutUint16(raw[i:i+2], value)
				literals += bits.OnesCount8(literal)
				if literals > n*3/4 {
					return nil, nil
				}
				if literal == 255 {
					at := k * 32
					if bpp == 4 {
						raw = append(raw, b[at:at+32]...)
					} else {
						i := len(raw)
						raw = append(raw, make([]byte, 24)...)
						PackBGR24(raw[i:i+24], b[at:at+32])
					}
				} else {
					for literal != 0 {
						j := (k*8 + bits.TrailingZeros8(literal)) * 4
						raw = append(raw, b[j:j+bpp]...)
						literal &= literal - 1
					}
				}
			}
		} else {
			for x := 0; x < width; x++ {
				if m1[x>>3]&(1<<uint(x&7)) == 0 {
					continue
				}
				code := byte(1)
				if m2[x>>3]&(1<<uint(x&7)) != 0 {
					code = 2
					literals++
					if literals > n*3/4 {
						return nil, nil
					}
					raw = append(raw, b[x*4:x*4+bpp]...)
				}
				k := base + x
				raw[k>>2] |= code << uint(2*(k&3))
			}
		}
	}
	encodeMotionBlock(&w.motion, bpp, raw)
	if w.motion.Len() >= n*4 {
		return nil, nil
	}
	return w.motion.Bytes(), nil
}

// DecodeMotionSelectorsTo validates both sources, selector stream, literal
// count, checksum and end-of-input before writing a private candidate.
func DecodeMotionSelectorsTo(dst frame.PixelWriter, previous *frame.Buffer, r image.Rectangle, first, second image.Point, packet []byte) error {
	fail := func() error { return errors.New("lossless: invalid motion selectors") }
	if dst == nil || previous == nil || dst == previous || r.Empty() || !r.In(dst.Bounds()) || first == second {
		return fail()
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 4096 || area > MaxMotionMaskPixels {
		return fail()
	}
	n, width := int(area), r.Dx()
	if len(packet) < 2 || len(packet) >= n*4 || packet[0] > 1 {
		return fail()
	}
	bpp := 4 - int(packet[0])
	valid1, off1, ok1 := motionReferenceRegion(previous.Bounds(), r, first)
	valid2, off2, ok2 := motionReferenceRegion(previous.Bounds(), r, second)
	if !ok1 || !ok2 {
		return fail()
	}
	maskSize := (n + 3) / 4
	work, data, err := decodeMotionBlock(packet[1:], maskSize+n*3/4*bpp)
	if err != nil || len(data) < maskSize {
		if work != nil {
			releaseBytes(work)
		}
		return fail()
	}
	defer releaseBytes(work)
	mask, unpacked := data[:maskSize], data[maskSize:]
	if remain := n % 4; remain != 0 && mask[len(mask)-1]>>uint(remain*2) != 0 {
		return fail()
	}
	literals, ok := countSelectors(mask)
	if !ok || literals > n*3/4 {
		return fail()
	}
	// Check only the excluded source spans, using complete packed
	// selector words for wide interiors and scalar edge bits.
	if !checkOutsideReference(r, valid1, func(start, end int) bool { return selectorRangeExcludes(mask, start, end, 0) }) ||
		!checkOutsideReference(r, valid2, func(start, end int) bool { return selectorRangeExcludes(mask, start, end, 1) }) {
		return fail()
	}
	size := literals * bpp
	if len(unpacked) != size {
		return fail()
	}
	at := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		b := dst.Row(y, r.Min.X, width)
		a1, l1, r1, _ := translatedRow(previous, valid1, r, off1, y)
		a2, l2, r2, _ := translatedRow(previous, valid2, r, off2, y)
		base := (y - r.Min.Y) * width
		if base&3 == 0 && width&3 == 0 && l1 == 0 && r1 == width && l2 == 0 && r2 == width {
			if used, ok := applyFullSelectorRow(b, a1, a2, mask[base/4:(base+width)/4], unpacked[at:], bpp); ok {
				at += used
				continue
			}
		}
		copy(b[l1*4:r1*4], a1)
		for x := 0; x < width; {
			k := base + x
			if k&3 == 0 && x+4 <= width {
				m := mask[k>>2]
				switch m {
				case 0:
					x += 4
					continue
				case 0x55:
					copy(b[x*4:(x+4)*4], a2[(x-l2)*4:(x-l2+4)*4])
					x += 4
					continue
				case 0xaa:
					size := 4 * bpp
					if bpp == 4 {
						copy(b[x*4:(x+4)*4], unpacked[at:at+size])
					} else {
						ExpandBGR24(b[x*4:(x+4)*4], unpacked[at:at+size])
					}
					at += size
					x += 4
					continue
				}
			}
			code := mask[k>>2] >> uint(2*(k&3)) & 3
			switch code {
			case 1:
				copy(b[x*4:x*4+4], a2[(x-l2)*4:(x-l2)*4+4])
			case 2:
				writeMotionLiteral(b, x*4, unpacked, at, bpp)
				at += bpp
			}
			x++
		}
	}
	return nil
}
