package lossless

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"math/bits"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/zlibpool"
)

// MaxSparseRunPixels limits decoded work and temporary memory to one 4K frame.
const MaxSparseRunPixels = 8 << 20

var sparseRunWriters = sync.Pool{New: func() any { z, _ := zlib.NewWriterLevel(io.Discard, 3); return z }}

// EncodeSparseRuns codes changed positions using unsigned gap/run lengths
// and exact BGRA literals. It is intended for sparse changes across a large
// area, where the full bitmask costs extra memory bandwidth and deflate work.
func EncodeSparseRuns(previous, current frame.PixelReader, r image.Rectangle) ([]byte, int, error) {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) {
		return nil, 0, nil
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < sparseMinPixels || area > MaxSparseRunPixels {
		return nil, 0, nil
	}
	n := int(area)
	hits, seen := 0, 0
	step := max(1, n/128) | 1
	for i := 0; i < n; i += step {
		x, y := r.Min.X+i%r.Dx(), r.Min.Y+i/r.Dx()
		seen++
		if !bytes.Equal(previous.Row(y, x, 1), current.Row(y, x, 1)) {
			hits++
		}
	}
	if hits*16 > seen {
		return nil, 0, nil
	}
	rs, vs := acquireBytes(min(n, 4096)), acquireBytes(min(n, 4096))
	runs, values := rs.data[:0], vs.data[:0]
	defer func() { rs.data = runs; vs.data = values; releaseBytes(rs); releaseBytes(vs) }()
	rowMask := make([]byte, r.Dx()/8)
	next, start, end, changed := 0, -1, 0, 0
	flush := func() {
		if start < 0 {
			return
		}
		length := end - start
		code := uint64(start-next) << 1
		if length > 1 {
			code |= 1
		}
		runs = binary.AppendUvarint(runs, code)
		if length > 1 {
			runs = binary.AppendUvarint(runs, uint64(length-2))
		}
		next = end
		start = -1
	}
	add := func(pos int, p []byte) bool {
		if start < 0 || pos != end {
			flush()
			start = pos
		}
		end = pos + 1
		values = append(values, p...)
		changed++
		return changed <= n/16
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		a, b := previous.Row(y, r.Min.X, r.Dx()), current.Row(y, r.Min.X, r.Dx())
		if len(a) != r.Dx()*4 || len(b) != len(a) {
			return nil, 0, errors.New("lossless: invalid sparse run row")
		}
		if bytes.Equal(a, b) {
			continue
		}
		base := (y - r.Min.Y) * r.Dx()
		sparseRowMask(rowMask, a, b)
		for i, m := range rowMask {
			for m != 0 {
				x := i*8 + bits.TrailingZeros8(m)
				if !add(base+x, b[x*4:x*4+4]) {
					return nil, 0, nil
				}
				m &= m - 1
			}
		}
		for x := len(rowMask) * 8; x < r.Dx(); x++ {
			j := x * 4
			if !bytes.Equal(a[j:j+4], b[j:j+4]) && !add(base+x, b[j:j+4]) {
				return nil, 0, nil
			}
		}
	}
	flush()
	if changed == 0 {
		return nil, 0, nil
	}
	var out bytes.Buffer
	z := sparseRunWriters.Get().(*zlib.Writer)
	defer func() { z.Reset(io.Discard); sparseRunWriters.Put(z) }()
	z.Reset(&out)
	var h [8]byte
	binary.LittleEndian.PutUint32(h[:4], uint32(len(runs)))
	binary.LittleEndian.PutUint32(h[4:], uint32(changed))
	for _, part := range [][]byte{h[:], runs, values} {
		if _, err := z.Write(part); err != nil {
			return nil, 0, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, 0, err
	}
	return out.Bytes(), changed, nil
}

// DecodeSparseRuns validates the exact represented pixel count and bounded
// run ranges before publishing the private destination. The previous image
// remains immutable, including on malformed packets.
func DecodeSparseRuns(dst, previous *frame.Buffer, r image.Rectangle, packet []byte) error {
	return decodeSparseRuns(dst, previous, r, packet, false)
}

// ApplySparseRunsInPlace fully validates the compressed stream and each
// run before touching an exclusively owned mutable canvas.
func ApplySparseRunsInPlace(canvas *frame.Buffer, r image.Rectangle, packet []byte) error {
	if err := validateMutableSparseCanvas(canvas); err != nil {
		return err
	}
	return decodeSparseRuns(canvas, canvas, r, packet, true)
}
func decodeSparseRuns(dst, previous *frame.Buffer, r image.Rectangle, packet []byte, inPlace bool) error {
	fail := func() error { return errors.New("lossless: invalid sparse run packet") }
	if dst == nil || previous == nil || (!inPlace && dst == previous) || dst.Bounds() != previous.Bounds() || r.Empty() || !r.In(dst.Bounds()) {
		return fail()
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < sparseMinPixels || area > MaxSparseRunPixels || len(packet) == 0 || int64(len(packet)) >= area*4 {
		return fail()
	}
	raw := bytes.NewReader(packet)
	z, err := zlibpool.Acquire(raw)
	if err != nil {
		return err
	}
	defer z.Close()
	var h [8]byte
	if _, err = io.ReadFull(z, h[:]); err != nil {
		return err
	}
	runLen, count := uint64(binary.LittleEndian.Uint32(h[:4])), uint64(binary.LittleEndian.Uint32(h[4:]))
	if count == 0 || count > uint64(area)/16 || runLen == 0 || runLen > count*5 {
		return fail()
	}
	rs, vs := acquireBytes(int(runLen)), acquireBytes(int(count)*4)
	defer releaseBytes(rs)
	defer releaseBytes(vs)
	runs, values := rs.data, vs.data
	if _, err = io.ReadFull(z, runs); err != nil {
		return err
	}
	if _, err = io.ReadFull(z, values); err != nil {
		return err
	}
	var tail [1]byte
	if n, e := z.Read(tail[:]); n != 0 || e != io.EOF || raw.Len() != 0 {
		return fail()
	}
	if !walkSparseRuns(runs, count, uint64(area), nil) {
		return fail()
	}
	if !inPlace {
		if r.Min.X == 0 && r.Dx() == dst.Width && dst.Stride == r.Dx()*4 && previous.Stride == dst.Stride {
			copy(dst.Pix[r.Min.Y*dst.Stride:r.Max.Y*dst.Stride], previous.Pix[r.Min.Y*dst.Stride:r.Max.Y*dst.Stride])
		} else {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				copy(dst.Row(y, r.Min.X, r.Dx()), previous.Row(y, r.Min.X, r.Dx()))
			}
		}
	}
	walkSparseRuns(runs, count, uint64(area), func(pos, used, length uint64) {
		for length > 0 {
			x, y := int(pos)%r.Dx(), int(pos)/r.Dx()
			take := min(length, uint64(r.Dx()-x))
			copy(dst.Row(r.Min.Y+y, r.Min.X+x, int(take)), values[int(used)*4:int(used+take)*4])
			pos += take
			used += take
			length -= take
		}
	})
	return nil
}

// walkSparseRuns validates lengths before any destination mutation. Reusing
// the parser for the apply pass avoids per-run allocation and guarantees
// identical validation/application interpretation.
func walkSparseRuns(runs []byte, count, area uint64, apply func(pos, used, length uint64)) bool {
	pos, used := uint64(0), uint64(0)
	for len(runs) > 0 {
		code, k := binary.Uvarint(runs)
		if k <= 0 {
			return false
		}
		runs = runs[k:]
		gap, length := code>>1, uint64(1)
		if code&1 != 0 {
			v, k := binary.Uvarint(runs)
			if k <= 0 || v > count {
				return false
			}
			runs = runs[k:]
			length = v + 2
		}
		if gap > area-pos || length > area-pos-gap || length > count-used {
			return false
		}
		pos += gap
		if apply != nil {
			apply(pos, used, length)
		}
		pos += length
		used += length
	}
	return used == count
}
