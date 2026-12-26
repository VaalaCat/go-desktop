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

// Sparse delta codec: a zlib stream of the exact one-bit pixel mask (row
// major, low bit first), followed by BGRA bytes for every set bit in order.
// A clear bit copies the matching previous immutable pixel. This bitstream
// is independent of session message framing. No color prediction/alpha loss.

const sparseMinPixels = 512

// EncodeSparse attempts the mask codec when at most 1/4 of the rectangle
// differs. Returning nil is a policy miss, not a codec failure.
func EncodeSparse(previous, current frame.PixelReader, r image.Rectangle) (packet []byte, changed int, err error) {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) {
		return nil, 0, nil
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < sparseMinPixels || area > frame.DefaultMaxPixels {
		return nil, 0, nil
	}
	n := int(area)
	// The encoded mask can be big, so sample first. A miss is safe and
	// never elides pixels. Dense inputs exit early, avoiding allocations.
	var hits, seen int
	step := max(1, n/128) | 1
	for i := 0; i < n; i += step {
		x, y := r.Min.X+i%r.Dx(), r.Min.Y+i/r.Dx()
		seen++
		if !bytes.Equal(previous.Row(y, x, 1), current.Row(y, x, 1)) {
			hits++
		}
	}
	if hits*3 > seen {
		return nil, 0, nil
	}
	ws := acquireMask(n)
	mask, values := ws.mask, ws.values
	if cap(values) < min(n, 4096) {
		values = make([]byte, 0, min(n, 4096))
	}
	defer func() { ws.values = values; releaseMask(ws) }()
	maxChanged := n / 4
	// A broad candidate can be a density miss even after sampling.
	// Count the vectorized exact mask first, avoiding megabytes of
	// speculative literals on a rejected region. A successful mask
	// has a known exact literal length and no append growth.
	if sparseMaskFast && r.Dx()%8 == 0 && n >= 256*1024 {
		stride := r.Dx() / 8
		for y := r.Min.Y; y < r.Max.Y; y++ {
			a, b := previous.Row(y, r.Min.X, r.Dx()), current.Row(y, r.Min.X, r.Dx())
			if len(a) != r.Dx()*4 || len(b) != len(a) {
				return nil, 0, errors.New("lossless: invalid sparse row")
			}
			if bytes.Equal(a, b) {
				continue
			}
			i := (y - r.Min.Y) * stride
			rowMask := mask[i : i+stride]
			sparseRowMask(rowMask, a, b)
			changed += countMaskPixels(rowMask)
			if changed > maxChanged {
				return nil, 0, nil
			}
		}
		if changed == 0 {
			return nil, 0, nil
		}
		size := changed * 4
		if cap(values) < size {
			values = make([]byte, size)
		} else {
			values = values[:size]
		}
		at := 0
		for y := r.Min.Y; y < r.Max.Y; y++ {
			i := (y - r.Min.Y) * stride
			rowMask := mask[i : i+stride]
			var b []byte
			for block, m := range rowMask {
				if m == 0 {
					continue
				}
				if b == nil {
					b = current.Row(y, r.Min.X, r.Dx())
				}
				if m == 255 {
					j := block * 32
					copy(values[at:at+32], b[j:j+32])
					at += 32
					continue
				}
				for m != 0 {
					j := (block*8 + bits.TrailingZeros8(m)) * 4
					copy(values[at:at+4], b[j:j+4])
					at += 4
					m &= m - 1
				}
			}
		}
	} else {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			a, b := previous.Row(y, r.Min.X, r.Dx()), current.Row(y, r.Min.X, r.Dx())
			if len(a) != r.Dx()*4 || len(b) != len(a) {
				return nil, 0, errors.New("lossless: invalid sparse row")
			}
			if bytes.Equal(a, b) {
				continue
			}
			base := (y - r.Min.Y) * r.Dx()
			if sparseMaskFast && r.Dx()&7 == 0 {
				rowMask := mask[base/8 : base/8+r.Dx()/8]
				sparseRowMask(rowMask, a, b)
				for block, m := range rowMask {
					for m != 0 {
						j := (block*8 + bits.TrailingZeros8(m)) * 4
						values = append(values, b[j:j+4]...)
						changed++
						if changed > maxChanged {
							return nil, 0, nil
						}
						m &= m - 1
					}
				}
				continue
			}
			// Compare eight BGRA pixels at once; scan only blocks containing
			// changed bytes. Check exact 32-bit pixels before setting each bit.
			for block := 0; block < r.Dx(); block += 64 {
				bend := min(block+64, r.Dx())
				if bytes.Equal(a[block*4:bend*4], b[block*4:bend*4]) {
					continue
				}
				for x := block; x < bend; x += 8 {
					end := min(x+8, bend)
					if bytes.Equal(a[x*4:end*4], b[x*4:end*4]) {
						continue
					}
					for i := x; i < end; i++ {
						j := i * 4
						if binary.LittleEndian.Uint32(a[j:j+4]) == binary.LittleEndian.Uint32(b[j:j+4]) {
							continue
						}
						k := base + i
						mask[k>>3] |= 1 << uint(k&7)
						values = append(values, b[j:j+4]...)
						changed++
						if changed > maxChanged {
							return nil, 0, nil
						}
					}
				}
			}
		}
	}
	if changed == 0 {
		return nil, 0, nil
	}
	var out bytes.Buffer
	z := fastZlibWriters.Get().(*zlib.Writer)
	defer func() { z.Reset(io.Discard); fastZlibWriters.Put(z) }()
	z.Reset(&out)
	if _, err = z.Write(mask); err != nil {
		return nil, 0, err
	}
	if _, err = z.Write(values); err != nil {
		return nil, 0, err
	}
	if err = z.Close(); err != nil {
		return nil, 0, err
	}
	return out.Bytes(), changed, nil
}

// DecodeSparse reconstructs into a private candidate using a distinct
// immutable baseline. It validates mask size, reserved trailing bits, exact
// number of literal bytes, zlib checksum and absence of trailing bytes.
func DecodeSparse(dst *frame.Buffer, previous frame.PixelReader, r image.Rectangle, packet []byte) error {
	if dst == nil || previous == nil || dst == previous || dst.Bounds() != previous.Bounds() {
		return errors.New("lossless: invalid sparse baseline")
	}
	return DecodeSparseTo(dst, previous, r, packet)
}

// DecodeSparseTo reconstructs an exact rectangle in a private row writer.
// The writer may cover only the destination rectangle and must not alias
// the immutable reference. It can be discarded on validation failure.
func DecodeSparseTo(dst frame.PixelWriter, previous frame.PixelReader, r image.Rectangle, packet []byte) error {
	return decodeSparse(dst, previous, r, packet, false)
}

// ApplySparseInPlace validates the complete bounded packet before applying
// literal pixels to an exclusively owned mutable canvas. Unchanged pixels
// need no copy. On any invalid packet the canvas is unchanged.
func ApplySparseInPlace(canvas *frame.Buffer, r image.Rectangle, packet []byte) error {
	if err := validateMutableSparseCanvas(canvas); err != nil {
		return err
	}
	return decodeSparse(canvas, canvas, r, packet, true)
}

func validateMutableSparseCanvas(canvas *frame.Buffer) error {
	if canvas == nil {
		return errors.New("lossless: nil sparse canvas")
	}
	n := int64(canvas.Width) * int64(canvas.Height)
	if n <= 0 || n > int64(^uint(0)>>1) {
		return errors.New("lossless: invalid sparse canvas")
	}
	return canvas.Validate(int(n))
}

func decodeSparse(dst frame.PixelWriter, previous frame.PixelReader, r image.Rectangle, packet []byte, inPlace bool) error {
	if dst == nil || previous == nil || (!inPlace && aliasesFramebuffer(dst, previous)) || r.Empty() || !r.In(dst.Bounds()) || !r.In(previous.Bounds()) {
		return errors.New("lossless: invalid sparse baseline")
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < sparseMinPixels || area > frame.DefaultMaxPixels || len(packet) == 0 || int64(len(packet)) >= area*4 {
		return errors.New("lossless: invalid sparse length")
	}
	n := int(area)
	raw := bytes.NewReader(packet)
	z, err := zlibpool.Acquire(raw)
	if err != nil {
		return err
	}
	defer z.Close()
	ws := acquireMask(n)
	defer releaseMask(ws)
	mask := ws.mask
	if _, err = io.ReadFull(z, mask); err != nil {
		return err
	}
	if rem := n & 7; rem != 0 && mask[len(mask)-1]>>uint(rem) != 0 {
		return errors.New("lossless: invalid sparse mask padding")
	}
	count := 0
	for _, v := range mask {
		count += bits.OnesCount8(v)
	}
	// This bound is part of the v1 sparse codec, preventing enormous
	// expansion for a malformed packet.
	if count == 0 || count > n/4 {
		return errors.New("lossless: invalid sparse count")
	}
	if cap(ws.values) < count*4 {
		ws.values = make([]byte, count*4)
	} else {
		ws.values = ws.values[:count*4]
	}
	values := ws.values
	if _, err = io.ReadFull(z, values); err != nil {
		return err
	}
	var tail [1]byte
	if m, e := z.Read(tail[:]); m != 0 || e != io.EOF || raw.Len() != 0 {
		return errors.New("lossless: invalid sparse stream end")
	}
	at := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		b := dst.Row(y, r.Min.X, r.Dx())
		if len(b) != r.Dx()*4 {
			return errors.New("lossless: invalid sparse output row")
		}
		if !inPlace {
			ref := previous.Row(y, r.Min.X, r.Dx())
			if len(ref) != len(b) {
				return errors.New("lossless: invalid sparse reference row")
			}
			copy(b, ref)
		}
		base := (y - r.Min.Y) * r.Dx()
		for x := 0; x < r.Dx(); {
			k := base + x
			if k&7 == 0 && x+8 <= r.Dx() {
				m := mask[k>>3]
				for m != 0 {
					i := bits.TrailingZeros8(m)
					copy(b[(x+i)*4:(x+i+1)*4], values[at:at+4])
					at += 4
					m &= m - 1
				}
				x += 8
			} else {
				if mask[k>>3]&(1<<uint(k&7)) != 0 {
					copy(b[x*4:(x+1)*4], values[at:at+4])
					at += 4
				}
				x++
			}
		}
	}
	if at != len(values) {
		return errors.New("lossless: sparse literals mismatch")
	}
	return nil
}

// countMaskPixels counts complete and trailing mask bytes exactly.
func countMaskPixels(mask []byte) int {
	n := 0
	for len(mask) >= 8 {
		n += bits.OnesCount64(binary.LittleEndian.Uint64(mask))
		mask = mask[8:]
	}
	for _, m := range mask {
		n += bits.OnesCount8(m)
	}
	return n
}
