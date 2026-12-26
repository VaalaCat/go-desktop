package lossless

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"math/bits"

	"github.com/VaalaCat/go-desktop/frame"
)

// MaxMotionMaskPixels bounds expansion and scratch used by exact motion
// repairs. These are region codecs; whole-screen motion remains CopyRegion.
const MaxMotionMaskPixels = 256 * 1024

// motionReferenceRegion rejects inaccessible and extreme source
// coordinates before performing any int-sized translation arithmetic.
func motionReferenceRegion(bounds, r image.Rectangle, source image.Point) (image.Rectangle, image.Point, bool) {
	if r.Empty() || bounds.Empty() || int64(source.X) < int64(bounds.Min.X)-int64(r.Dx())+1 || int64(source.X) >= int64(bounds.Max.X) ||
		int64(source.Y) < int64(bounds.Min.Y)-int64(r.Dy())+1 || int64(source.Y) >= int64(bounds.Max.Y) {
		return image.Rectangle{}, image.Point{}, false
	}
	off := source.Sub(r.Min)
	valid := r.Intersect(bounds.Sub(off))
	return valid, off, !valid.Empty()
}

// SelectMotionReference scores the already verified frame-copy vectors on
// distributed exact pixel samples. It returns a candidate, not a proof;
// EncodeMotionMask compares every pixel to the selected reference.
func SelectMotionReference(previous, current frame.PixelReader, r image.Rectangle, vectors []image.Point) (image.Point, bool) {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || !r.In(current.Bounds()) || r.Empty() {
		return image.Point{}, false
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 4096 || area > MaxMotionMaskPixels {
		return image.Point{}, false
	}
	n := int(area)
	best, seenBest := 0, 0
	var source image.Point
	for _, v := range vectors {
		bounds := previous.Bounds()
		if v.X <= -bounds.Dx() || v.X >= bounds.Dx() || v.Y <= -bounds.Dy() || v.Y >= bounds.Dy() {
			continue
		}
		valid, _, ok := motionReferenceRegion(bounds, r, r.Min.Add(v))
		if !ok {
			continue
		}
		hit, seen := 0, 0
		step := max(1, n/128) | 1
		for i := 0; i < n; i += step {
			x, y := r.Min.X+i%r.Dx(), r.Min.Y+i/r.Dx()
			if image.Pt(x, y).In(valid) && bytes.Equal(current.Row(y, x, 1), previous.Row(y+v.Y, x+v.X, 1)) {
				hit++
			}
			seen++
		}
		if hit > best {
			best, seenBest, source = hit, seen, r.Min.Add(v)
		}
	}
	return source, seenBest > 0 && best*100 >= seenBest*45
}

// EncodeMotionMask encodes a translated reference with a denser literal
// repair than the original sparse codec permits. Its self-describing
// literal format is 0 BGRA, 1 BGR24 (every changed alpha verified opaque).
// All mask-clear pixels are exact copies from source. A nil packet is
// simply an unprofitable candidate, never permission to omit pixels.
func EncodeMotionMask(previous, current frame.PixelReader, r image.Rectangle, source image.Point) ([]byte, error) {
	var out bytes.Buffer
	return encodeMotionMaskInto(&out, previous, current, r, source)
}

// EncodeMotionMask reuses the worker's private compressed output area. The
// returned bytes are valid until the next motion-mask encode or Release.
func (w *RectWorkspace) EncodeMotionMask(previous, current frame.PixelReader, r image.Rectangle, source image.Point) ([]byte, error) {
	return encodeMotionMaskInto(&w.motion, previous, current, r, source)
}

func encodeMotionMaskInto(out *bytes.Buffer, previous, current frame.PixelReader, r image.Rectangle, source image.Point) ([]byte, error) {
	out.Reset()
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) {
		return nil, nil
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 4096 || area > MaxMotionMaskPixels {
		return nil, nil
	}
	n := int(area)
	valid, off, ok := motionReferenceRegion(previous.Bounds(), r, source)
	if !ok {
		return nil, nil
	}
	maskSize := (n + 7) / 8
	block := acquireBytes(maskSize)
	raw := block.data
	clear(raw)
	defer func() { block.data = raw; releaseBytes(block) }()
	bpp := 4
	if Opaque(current, r) {
		bpp = 3
	}
	changed := 0
	for y := 0; y < r.Dy(); y++ {
		cy := r.Min.Y + y
		b := current.Row(cy, r.Min.X, r.Dx())
		if len(b) != r.Dx()*4 {
			return nil, errors.New("lossless: invalid motion mask row")
		}
		left, right := 0, 0
		var a []byte
		if cy >= valid.Min.Y && cy < valid.Max.Y {
			left, right = valid.Min.X-r.Min.X, valid.Max.X-r.Min.X
			a = previous.Row(cy+off.Y, valid.Min.X+off.X, right-left)
			if len(a) != (right-left)*4 {
				return nil, errors.New("lossless: invalid motion mask reference row")
			}
		}
		if left == 0 && right == r.Dx() && bytes.Equal(a, b) {
			continue
		}
		base := y * r.Dx()
		if sparseMaskFast && left == 0 && right == r.Dx() && r.Dx()%8 == 0 {
			mask := raw[base/8 : base/8+r.Dx()/8]
			sparseRowMask(mask, a, b)
			for k, m := range mask {
				if m == 0 {
					continue
				}
				changed += bits.OnesCount8(m)
				if changed > n*3/4 {
					return nil, nil
				}
				if m == 255 {
					at := k * 32
					if bpp == 4 {
						raw = append(raw, b[at:at+32]...)
					} else {
						i := len(raw)
						raw = append(raw, make([]byte, 24)...)
						PackBGR24(raw[i:i+24], b[at:at+32])
					}
					continue
				}
				for m != 0 {
					j := (k*8 + bits.TrailingZeros8(m)) * 4
					raw = append(raw, b[j:j+bpp]...)
					m &= m - 1
				}
			}
		} else {
			for x := 0; x < r.Dx(); x++ {
				j := x * 4
				if x >= left && x < right && binary.LittleEndian.Uint32(a[(x-left)*4:]) == binary.LittleEndian.Uint32(b[j:]) {
					continue
				}
				k := base + x
				raw[k>>3] |= 1 << uint(k&7)
				changed++
				if changed > n*3/4 {
					return nil, nil
				}
				raw = append(raw, b[j:j+bpp]...)
			}
		}
	}
	if changed == 0 {
		return nil, nil
	}
	encodeMotionBlock(out, bpp, raw)
	if out.Len() >= n*4 {
		return nil, nil
	}
	return out.Bytes(), nil
}

// DecodeMotionMaskTo validates lengths, padding, source bounds, literal
// count and complete compressed stream before writing a private candidate.
// The destination must not alias the immutable baseline.
func DecodeMotionMaskTo(dst frame.PixelWriter, previous *frame.Buffer, r image.Rectangle, source image.Point, packet []byte) error {
	fail := func() error { return errors.New("lossless: invalid motion mask") }
	if dst == nil || previous == nil || dst == previous || r.Empty() || !r.In(dst.Bounds()) {
		return fail()
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 4096 || area > MaxMotionMaskPixels {
		return fail()
	}
	n := int(area)
	if len(packet) < 2 || len(packet) >= n*4 || packet[0] > 1 {
		return fail()
	}
	valid, off, ok := motionReferenceRegion(previous.Bounds(), r, source)
	if !ok {
		return fail()
	}
	bpp := 4 - int(packet[0])
	maskSize := (n + 7) / 8
	work, data, err := decodeMotionBlock(packet[1:], maskSize+n*3/4*bpp)
	if err != nil || len(data) < maskSize {
		if work != nil {
			releaseBytes(work)
		}
		return fail()
	}
	defer releaseBytes(work)
	mask, values := data[:maskSize], data[maskSize:]
	if rem := n & 7; rem != 0 && mask[len(mask)-1]>>uint(rem) != 0 {
		return fail()
	}
	count := countMaskPixels(mask)
	if count == 0 || count > n*3/4 {
		return fail()
	}
	// A partial source must never escape the literal-mask validation.
	if !checkOutsideReference(r, valid, func(start, end int) bool { return literalMaskRange(mask, start, end) }) {
		return fail()
	}
	size := count * bpp
	if len(values) != size {
		return fail()
	}
	at := 0
	for y := 0; y < r.Dy(); y++ {
		b := dst.Row(r.Min.Y+y, r.Min.X, r.Dx())
		cy := r.Min.Y + y
		if cy >= valid.Min.Y && cy < valid.Max.Y {
			left, right := (valid.Min.X-r.Min.X)*4, (valid.Max.X-r.Min.X)*4
			copy(b[left:right], previous.Row(cy+off.Y, valid.Min.X+off.X, valid.Dx()))
		}
		base := y * r.Dx()
		for x := 0; x < r.Dx(); {
			k := base + x
			if k&7 == 0 && x+8 <= r.Dx() {
				m := mask[k>>3]
				if m == 255 {
					size := 8 * bpp
					if bpp == 4 {
						copy(b[x*4:(x+8)*4], values[at:at+size])
					} else {
						ExpandBGR24(b[x*4:(x+8)*4], values[at:at+size])
					}
					at += size
				} else {
					for m != 0 {
						j := (x + bits.TrailingZeros8(m)) * 4
						writeMotionLiteral(b, j, values, at, bpp)
						at += bpp
						m &= m - 1
					}
				}
				x += 8
			} else {
				if mask[k>>3]&(1<<uint(k&7)) != 0 {
					j := x * 4
					writeMotionLiteral(b, j, values, at, bpp)
					at += bpp
				}
				x++
			}
		}
	}
	return nil
}
