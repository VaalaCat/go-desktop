package lossless

import (
	"encoding/binary"
	"errors"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
)

// TemporalANSLikely samples the second spatial difference of the modular
// current-minus-previous color difference. It is a bounded policy hint,
// never a permission to omit any changed pixels.
func TemporalANSLikely(previous, current frame.PixelReader, r image.Rectangle) bool {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) || r.Dx() < 8 || r.Dy() < 8 || int64(r.Dx())*int64(r.Dy())*3 < 2048 {
		return false
	}
	sx, sy := max(1, r.Dx()/12)|1, max(1, r.Dy()/12)
	n, near, changed := 0, 0, 0
	for index, y := 0, r.Min.Y+1; y < r.Max.Y; index, y = index+1, y+sy {
		for x := r.Min.X + 1 + index%sx; x < r.Max.X; x += sx {
			a, b := current.Row(y, x-1, 2), previous.Row(y, x-1, 2)
			u, v := current.Row(y-1, x-1, 2), previous.Row(y-1, x-1, 2)
			if len(a) != 8 || len(b) != 8 || len(u) != 8 || len(v) != 8 {
				return false
			}
			for k := 0; k < 3; k++ {
				d := a[4+k] - b[4+k]
				q := d - (a[k] - b[k]) - (u[4+k] - v[4+k]) + (u[k] - v[k])
				if q <= 3 || q >= 253 {
					near++
				}
				if d != 0 {
					changed++
				}
				n++
			}
		}
	}
	return n > 0 && near*100 >= n*72 && changed*100 >= n*20
}

type temporalScratch struct{ data []byte }

var temporalPool = sync.Pool{New: func() any { return new(temporalScratch) }}

func getTemporal(n int) *temporalScratch {
	s := temporalPool.Get().(*temporalScratch)
	if cap(s.data) < n {
		s.data = make([]byte, n)
	} else {
		s.data = s.data[:n]
	}
	return s
}

// EncodeTemporalANS compresses an opaque rectangle using its immutable
// same-position previous-frame pixels. It codes modular RGB temporal
// differences after a reversible left+up-upperLeft spatial filter. Alpha
// is accepted only if every current pixel is opaque. A miss is nil, nil.
func EncodeTemporalANS(previous, current frame.PixelReader, r image.Rectangle) ([]byte, error) {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) {
		return nil, nil
	}
	n64 := int64(r.Dx()) * int64(r.Dy()) * 3
	if n64 < 2048 || n64 > ResidualANSMaxBytes {
		return nil, nil
	}
	n := int(n64)
	s := getTemporal(n)
	defer temporalPool.Put(s)
	stride := r.Dx() * 3
	var upCurrent, upPrevious []byte
	for y := r.Min.Y; y < r.Max.Y; y++ {
		cur, prev := current.Row(y, r.Min.X, r.Dx()), previous.Row(y, r.Min.X, r.Dx())
		if len(cur) != r.Dx()*4 || len(prev) != len(cur) {
			return nil, errors.New("lossless: invalid temporal source row")
		}
		out := s.data[(y-r.Min.Y)*stride:][:stride]
		var lb, lg, lr, ulb, ulg, ulr byte
		if upCurrent == nil {
			for i, j := 0, 0; i < len(cur); i, j = i+4, j+3 {
				_ = prev[i+3]
				_ = out[j+2]
				if cur[i+3] != 255 {
					return nil, nil
				}
				b, g, r := cur[i]-prev[i], cur[i+1]-prev[i+1], cur[i+2]-prev[i+2]
				out[j], out[j+1], out[j+2] = r-lr, g-lg, b-lb
				lb, lg, lr = b, g, r
			}
		} else {
			for i, j := 0, 0; i < len(cur); i, j = i+4, j+3 {
				_ = prev[i+3]
				_ = upCurrent[i+3]
				_ = upPrevious[i+3]
				_ = out[j+2]
				if cur[i+3] != 255 {
					return nil, nil
				}
				b, g, r := cur[i]-prev[i], cur[i+1]-prev[i+1], cur[i+2]-prev[i+2]
				ub, ug, ur := upCurrent[i]-upPrevious[i], upCurrent[i+1]-upPrevious[i+1], upCurrent[i+2]-upPrevious[i+2]
				out[j], out[j+1], out[j+2] = r-lr-ur+ulr, g-lg-ug+ulg, b-lb-ub+ulb
				lb, lg, lr = b, g, r
				ulb, ulg, ulr = ub, ug, ur
			}
		}

		upCurrent, upPrevious = cur, prev
	}
	// A near-constant temporal difference often leaves isolated nonzero
	// second derivatives. An explicit zero-run variant avoids converting
	// millions of zeros into entropy symbol planes. Fall back to ANS on
	// non-sparse residuals; both share the same reversible predictor.
	if runs := encodeTemporalRuns(s.data); runs != nil {
		return runs, nil
	}
	ans, err := EncodeResidualANS(s.data)
	if err != nil || len(ans) == 0 || len(ans)+1 >= len(s.data) {
		return nil, err
	}
	return append([]byte{0}, ans...), nil
}

// DecodeTemporalANS reconstructs a rectangle from the immutable previous
// image. After the entropy packet validates, the in-place inverse filter
// reconstructs the temporal RGB deltas and adds them to previous pixels.
// The caller must supply a private destination, not the baseline itself.
func DecodeTemporalANS(dst *frame.Buffer, previous frame.PixelReader, r image.Rectangle, packet []byte) error {
	if dst == nil || previous == nil || previous == dst || dst.Bounds() != previous.Bounds() || r.Empty() || !r.In(dst.Bounds()) {
		return errors.New("lossless: invalid temporal destination")
	}
	n64 := int64(r.Dx()) * int64(r.Dy()) * 3
	if n64 < 2048 || n64 > ResidualANSMaxBytes {
		return errors.New("lossless: temporal residual limit")
	}
	s := getTemporal(int(n64))
	defer temporalPool.Put(s)
	if len(packet) < 2 || int64(len(packet)) >= n64 {
		return errors.New("lossless: temporal entropy packet")
	}
	switch packet[0] {
	case 0:
		if err := DecodeResidualANS(s.data, packet[1:]); err != nil {
			return err
		}
	case 1:
		if err := decodeTemporalRuns(s.data, packet[1:]); err != nil {
			return err
		}
	default:
		return errors.New("lossless: unknown temporal entropy format")
	}
	stride := r.Dx() * 3
	var up []byte
	for y := r.Min.Y; y < r.Max.Y; y++ {
		previousRow, row := previous.Row(y, r.Min.X, r.Dx()), dst.Row(y, r.Min.X, r.Dx())
		if len(previousRow) != r.Dx()*4 || len(row) != len(previousRow) {
			return errors.New("lossless: invalid temporal destination row")
		}
		in := s.data[(y-r.Min.Y)*stride:][:stride]
		var lb, lg, lr, ulb, ulg, ulr byte
		if up == nil {
			for i, j := 0, 0; i < len(row); i, j = i+4, j+3 {
				_ = row[i+3]
				_ = previousRow[i+3]
				_ = in[j+2]
				lr += in[j]
				lg += in[j+1]
				lb += in[j+2]
				in[j], in[j+1], in[j+2] = lr, lg, lb
				row[i], row[i+1], row[i+2], row[i+3] = previousRow[i]+lb, previousRow[i+1]+lg, previousRow[i+2]+lr, 255
			}
		} else {
			for i, j := 0, 0; i < len(row); i, j = i+4, j+3 {
				_ = row[i+3]
				_ = previousRow[i+3]
				_ = in[j+2]
				_ = up[j+2]
				ur, ug, ub := up[j], up[j+1], up[j+2]
				lr += in[j] + ur - ulr
				lg += in[j+1] + ug - ulg
				lb += in[j+2] + ub - ulb
				ulr, ulg, ulb = ur, ug, ub
				in[j], in[j+1], in[j+2] = lr, lg, lb
				row[i], row[i+1], row[i+2], row[i+3] = previousRow[i]+lb, previousRow[i+1]+lg, previousRow[i+2]+lr, 255
			}
		}

		up = in
	}
	return nil
}

// encodeTemporalRuns uses pairs of unsigned LEB128 lengths (zero run,
// literal run) followed by the literal bytes. The final pair may have no
// literals, but must consume pixels. The format is bounded and independent
// of machine endianness. Only return it when very compact.
func encodeTemporalRuns(data []byte) []byte {
	var zeros, samples int
	for i := 0; i < len(data); i += max(1, len(data)/128) | 1 {
		samples++
		if data[i] == 0 {
			zeros++
		}
	}
	if zeros*100 < samples*97 {
		return nil
	}
	out := make([]byte, 1, 256)
	out[0] = 1
	for i := 0; i < len(data); {
		start := i
		for i+8 <= len(data) && binary.LittleEndian.Uint64(data[i:]) == 0 {
			i += 8
		}
		for i < len(data) && data[i] == 0 {
			i++
		}
		out = binary.AppendUvarint(out, uint64(i-start))
		start = i
		for i < len(data) && data[i] != 0 {
			i++
		}
		out = binary.AppendUvarint(out, uint64(i-start))
		out = append(out, data[start:i]...)
		if len(out) >= len(data)/64 {
			return nil
		}
	}
	return out
}

func decodeTemporalRuns(dst, packet []byte) error {
	for pos := 0; pos < len(dst); {
		z, n := binary.Uvarint(packet)
		if n <= 0 || z > uint64(len(dst)-pos) {
			return errors.New("lossless: invalid temporal zero run")
		}
		packet = packet[n:]
		l, n := binary.Uvarint(packet)
		if n <= 0 || l > uint64(len(dst)-pos)-z || z+l == 0 {
			return errors.New("lossless: invalid temporal literal run")
		}
		packet = packet[n:]
		if l > uint64(len(packet)) || l == 0 && z != uint64(len(dst)-pos) {
			return errors.New("lossless: truncated temporal literals")
		}
		clear(dst[pos : pos+int(z)])
		pos += int(z)
		copy(dst[pos:pos+int(l)], packet[:int(l)])
		pos += int(l)
		packet = packet[int(l):]
	}
	if len(packet) != 0 {
		return errors.New("lossless: trailing temporal literals")
	}
	return nil
}
