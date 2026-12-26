package lossless

import (
	"encoding/binary"
	"errors"
	"image"
	"math/bits"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
)

// ResidualANSMaxBytes bounds both the expanded RGB residual and its encoded
// packet. The minimum is 2048 bytes (rounded up to a whole RGB triplet).
const ResidualANSMaxBytes = 1 << 20

const (
	resANSScale = 12
	resANSTotal = 1 << resANSScale
	resANSBase  = 1 << 15
	resANSUpper = resANSBase << 16
)

var errResidualANS = errors.New("lossless: invalid residual ANS packet")

type ansEncoderSymbol struct {
	start, limit, mul uint32
	complement        uint16
	shift             uint8
}

// New residual transform is a modular channel prediction, not an RGB color
// conversion or a distinct spatial predictor. R/G residuals are signed
// for B's predicted average; subtraction/addition remain modulo 256.
func residualAverage(r, g byte) byte {
	return byte((int16(int8(r)) + int16(int8(g))) >> 1)
}

// ResidualANSLikely is a bounded correlation probe for an already-computed
// RGB gradient residual. It conservatively identifies smoother correlated
// residuals where channel prediction improves their distribution, independent
// of DenseResidual (which targets DEFLATE and zero-dominated residuals).
func ResidualANSLikely(residual []byte) bool {
	if len(residual) < 2048 || len(residual) > ResidualANSMaxBytes || len(residual)%3 != 0 {
		return false
	}
	n := len(residual) / 3
	step := max(1, n/96) | 1
	var count, near, sheared, nonzero int
	for i := 0; i < n && count < 96; i += step {
		r, g, b := residual[i*3], residual[i*3+1], residual[i*3+2]
		dr, db := r-g, b-residualAverage(r, g)
		near += ansNear(r) + ansNear(g) + ansNear(b)
		sheared += ansNear(g) + ansNear(dr) + ansNear(db)
		if r != 0 {
			nonzero++
		}
		if g != 0 {
			nonzero++
		}
		if b != 0 {
			nonzero++
		}
		count++
	}
	// Reward correlation, not just long zero runs that DEFLATE can encode
	// using a single match. This probe may reject profitable residuals.
	total := 3 * count
	return total > 0 && nonzero*100 >= total*40 && sheared*100 >= total*60 &&
		(sheared-near)*100 >= total*8
}

func ansNear(b byte) int {
	if b <= 1 || b == 255 {
		return 1
	}
	return 0
}

// Scratch is never returned or retained by callers and every byte used by
// the coder is overwritten. Reusing it avoids an allocation/zero pass per
// plane on continuous video, while sync.Pool lets the runtime evict buffers.
type residualANSScratch struct{ planes, words []byte }

var residualANSPool = sync.Pool{New: func() any { return new(residualANSScratch) }}

func getANSScratch(n int, words bool) *residualANSScratch {
	s := residualANSPool.Get().(*residualANSScratch)
	if cap(s.planes) < n {
		s.planes = make([]byte, n)
	} else {
		s.planes = s.planes[:n]
	}
	if words {
		wn := 2 * (n / 3)
		if cap(s.words) < wn {
			s.words = make([]byte, wn)
		} else {
			s.words = s.words[:wn]
		}
	}
	return s
}

// EncodeResidualANS compresses the existing exact interleaved RGB gradient
// residual, preserving every byte. It uses 3 separately modeled reversible
// channel planes (G, R-G, B-avgSigned(R,G)), and four rANS lanes per plane.
// Returns nil when the packet would not be smaller than the uncompressed
// residual or the input geometry is outside its bounded domain.
func EncodeResidualANS(residual []byte) ([]byte, error) {
	return EncodeResidualANSInto(nil, residual)
}

// EncodeResidualANSInto reuses caller-owned packet storage. A returned
// payload remains valid until that storage is reused. The output storage
// must not alias the immutable residual input.
func EncodeResidualANSInto(out, residual []byte) ([]byte, error) {
	if len(residual) < 2048 || len(residual) > ResidualANSMaxBytes || len(residual)%3 != 0 {
		return nil, nil
	}
	n := len(residual) / 3
	ws := getANSScratch(len(residual), true)
	defer residualANSPool.Put(ws)
	planes := ws.planes
	gp, rp, bp := planes[:n], planes[n:2*n], planes[2*n:]
	var hist [3][256]uint32
	for i, j := 0, 0; i < n; i, j = i+1, j+3 {
		r, g, b := residual[j], residual[j+1], residual[j+2]
		dr, db := r-g, b-residualAverage(r, g)
		gp[i], rp[i], bp[i] = g, dr, db
		hist[0][g]++
		hist[1][dr]++
		hist[2][db]++
	}
	// All 3 planes use the same scratch. A symbol needs at most one
	// 16-bit renormalization word, thus 2*n is a hard scratch bound.
	scratch := ws.words
	if cap(out) < 12 {
		out = make([]byte, 12, min(len(residual), n))
	} else {
		out = out[:12]
		clear(out)
	}
	for c := 0; c < 3; c++ {
		start := len(out)
		out = encodeANSPlane(out, planes[c*n:(c+1)*n], &hist[c], scratch)
		binary.LittleEndian.PutUint32(out[c*4:], uint32(len(out)-start))
		if len(out) >= len(residual) {
			return nil, nil
		}
	}
	return out, nil
}

func encodeANSPlane(out, plane []byte, hist *[256]uint32, scratch []byte) []byte {
	used := 0
	peak := 0
	for i, count := range hist {
		if count != 0 {
			used++
		}
		if count > hist[peak] {
			peak = i
		}
	}
	out = binary.LittleEndian.AppendUint16(out, uint16(used))
	if used == 1 {
		return append(out, byte(peak))
	}
	// Normalize nonzero probabilities to 4096 integer slots. The
	// remaining rounding slots accrue to the most common symbol.
	var freqs [256]uint32
	tot := uint32(0)
	for i, n := range hist {
		if n != 0 {
			f := 1 + uint32((uint64(n)*uint64(resANSTotal-used))/uint64(len(plane)))
			freqs[i] = f
			tot += f
		}
	}
	freqs[peak] += resANSTotal - tot
	// Exact reciprocal for division of a state < 2^31 by a constant
	// frequency: ceil(2^(31+ceil(log2(freq)))/freq).
	var table [256]ansEncoderSymbol
	var start uint32
	for i, f := range freqs {
		if f == 0 {
			continue
		}
		out = append(out, byte(i))
		out = binary.LittleEndian.AppendUint16(out, uint16(f))
		shift := uint(31 + bits.Len32(f-1))
		mul := uint32(((uint64(1) << shift) + uint64(f) - 1) / uint64(f))
		table[i] = ansEncoderSymbol{start: start, complement: uint16(resANSTotal - f), limit: f << 19, mul: mul, shift: uint8(shift)}
		start += f
	}
	// Encode in reverse symbol order; each lane starts at the same
	// normalization base. The reverse word buffer is in decode order.
	var states [4]uint32
	pos, nativeUsed := encodeANSLanesNative(plane, scratch, &table, &states)
	if !nativeUsed {
		pos, states = encodeANSLanesPortable(plane, scratch, &table)
	}
	for _, state := range states {
		out = binary.LittleEndian.AppendUint32(out, state)
	}
	return append(out, scratch[pos:]...)
}

func encodeANSLanesPortable(plane, scratch []byte, table *[256]ansEncoderSymbol) (int, [4]uint32) {
	pos := len(scratch)
	a, b, c, d := uint32(resANSBase), uint32(resANSBase), uint32(resANSBase), uint32(resANSBase)
	end := len(plane) &^ 3
	for i := len(plane) - 1; i >= end; i-- {
		switch i & 3 {
		case 0:
			a, pos = ansPut(a, &table[plane[i]], scratch, pos)
		case 1:
			b, pos = ansPut(b, &table[plane[i]], scratch, pos)
		case 2:
			c, pos = ansPut(c, &table[plane[i]], scratch, pos)
		case 3:
			d, pos = ansPut(d, &table[plane[i]], scratch, pos)
		}
	}
	for i := end; i > 0; i -= 4 {
		d, pos = ansPut(d, &table[plane[i-1]], scratch, pos)
		c, pos = ansPut(c, &table[plane[i-2]], scratch, pos)
		b, pos = ansPut(b, &table[plane[i-3]], scratch, pos)
		a, pos = ansPut(a, &table[plane[i-4]], scratch, pos)
	}
	return pos, [4]uint32{a, b, c, d}
}

func ansPut(state uint32, s *ansEncoderSymbol, buf []byte, pos int) (uint32, int) {
	if state >= s.limit {
		pos -= 2
		binary.LittleEndian.PutUint16(buf[pos:], uint16(state))
		state >>= 16
	}
	q := uint32((uint64(state) * uint64(s.mul)) >> (s.shift & 63))
	// q*4096 + (state-q*freq) + start, avoiding a second multiply.
	return state + s.start + q*uint32(s.complement), pos
}

// DecodeResidualANS validates all plane lengths, model probabilities, initial
// states, renormalization words and terminal state/consumption before reverse
// transforming into dst. On error dst is unchanged. This is an entropy
// format, not authentication or a checksum for a maliciously changed valid
// packet; the surrounding protocol retains its ordinary integrity checks.
func DecodeResidualANS(dst, packet []byte) error {
	if !validResidualANSPacket(len(dst), len(packet)) {
		return errResidualANS
	}
	n := len(dst) / 3
	ws := getANSScratch(len(dst), false)
	defer residualANSPool.Put(ws)
	planes := ws.planes
	if err := decodeResidualPlanes(planes, packet); err != nil {
		return err
	}
	restoreResidualRow(dst, planes[:n], planes[n:2*n], planes[2*n:])
	return nil
}

// DecodeResidualANSRect reconstructs an exact gradient rectangle in a
// private candidate. Validate every entropy plane before writing pixels.
// Only one interleaved RGB row is staged, rather than a full second
// residual rectangle; the pooled planar data remains immutable.
func DecodeResidualANSRect(dst frame.PixelWriter, r image.Rectangle, packet []byte) error {
	if dst == nil || r.Empty() || !r.In(dst.Bounds()) {
		return errResidualANS
	}
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 || w > ResidualANSMaxBytes/3 || h > ResidualANSMaxBytes/(3*w) {
		return errResidualANS
	}
	size := w * h * 3
	if !validResidualANSPacket(size, len(packet)) {
		return errResidualANS
	}
	n := size / 3
	ws := getANSScratch(size, false)
	defer residualANSPool.Put(ws)
	planes := ws.planes
	if err := decodeResidualPlanes(planes, packet); err != nil {
		return err
	}
	s := acquireBytes(w * 3)
	defer releaseBytes(s)
	var prev []byte
	for y := r.Min.Y; y < r.Max.Y; y++ {
		off := (y - r.Min.Y) * w
		restoreResidualRow(s.data, planes[off:off+w], planes[n+off:n+off+w], planes[2*n+off:2*n+off+w])
		row := dst.Row(y, r.Min.X, w)
		if len(row) != w*4 {
			return errResidualANS
		}
		DecodeGradientRow(row, prev, s.data)
		prev = row
	}
	return nil
}

func validResidualANSPacket(size, packet int) bool {
	return size >= 2048 && size <= ResidualANSMaxBytes && size%3 == 0 && packet >= 21 && packet < size
}

func decodeResidualPlanes(planes, packet []byte) error {
	n := len(planes) / 3
	data := packet[12:]
	for c := 0; c < 3; c++ {
		l := binary.LittleEndian.Uint32(packet[c*4:])
		if l < 3 || uint64(l) > uint64(len(data)) {
			return errResidualANS
		}
		if err := decodeANSPlane(planes[c*n:(c+1)*n], data[:l]); err != nil {
			return err
		}
		data = data[l:]
	}
	if len(data) != 0 {
		return errResidualANS
	}
	return nil
}

func restoreResidualRow(dst, gp, rp, bp []byte) {
	n := restoreResidualNative(dst, gp, rp, bp)
	for i, j := n, n*3; i < len(gp); i, j = i+1, j+3 {
		g := gp[i]
		r := rp[i] + g
		b := bp[i] + residualAverage(r, g)
		dst[j], dst[j+1], dst[j+2] = r, g, b
	}
}

func decodeANSPlane(dst, data []byte) error {
	if len(data) < 3 {
		return errResidualANS
	}
	k := int(binary.LittleEndian.Uint16(data))
	data = data[2:]
	if k < 1 || k > 256 {
		return errResidualANS
	}
	if k == 1 {
		if len(data) != 1 {
			return errResidualANS
		}
		for i := range dst {
			dst[i] = data[0]
		}
		return nil
	}
	if len(data) < k*3+16 {
		return errResidualANS
	}
	var table [resANSTotal]uint32
	at, last := uint32(0), -1
	for i := 0; i < k; i++ {
		v := data[i*3]
		f := uint32(binary.LittleEndian.Uint16(data[i*3+1:]))
		if int(v) <= last || f == 0 || f >= resANSTotal || f > resANSTotal-at {
			return errResidualANS
		}
		last = int(v)
		// Packed slot: symbol 8 bits, frequency 12 bits, offset 12 bits.
		base := uint32(v)<<24 | f<<resANSScale
		for j := uint32(0); j < f; j++ {
			table[at+j] = base | j
		}
		at += f
	}
	if at != resANSTotal {
		return errResidualANS
	}
	data = data[k*3:]
	states := [4]uint32{
		binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint32(data[4:]),
		binary.LittleEndian.Uint32(data[8:]), binary.LittleEndian.Uint32(data[12:]),
	}
	for _, s := range states {
		if s < resANSBase || s >= resANSUpper {
			return errResidualANS
		}
	}
	data = data[16:]
	if len(data)&1 != 0 {
		return errResidualANS
	}
	if valid, used := decodeANSLanesNative(dst, data, &table, &states); used {
		if !valid {
			return errResidualANS
		}
		return nil
	}
	return decodeANSLanesPortable(dst, data, &table, states)
}

func decodeANSLanesPortable(dst, data []byte, table *[resANSTotal]uint32, states [4]uint32) error {
	pos := 0
	a, b, c, d := states[0], states[1], states[2], states[3]
	// Advance four independent entropy lanes before consuming their
	// renormalization words in wire order. Local states stay in registers.
	end := len(dst) &^ 3
	for i := 0; i < end; i += 4 {
		_ = dst[i+3]
		a, dst[i] = ansStep(a, table)
		b, dst[i+1] = ansStep(b, table)
		c, dst[i+2] = ansStep(c, table)
		d, dst[i+3] = ansStep(d, table)
		var ok bool
		if a < resANSBase {
			a, pos, ok = ansRenorm(a, data, pos)
			if !ok {
				return errResidualANS
			}
		}
		if b < resANSBase {
			b, pos, ok = ansRenorm(b, data, pos)
			if !ok {
				return errResidualANS
			}
		}
		if c < resANSBase {
			c, pos, ok = ansRenorm(c, data, pos)
			if !ok {
				return errResidualANS
			}
		}
		if d < resANSBase {
			d, pos, ok = ansRenorm(d, data, pos)
			if !ok {
				return errResidualANS
			}
		}
	}
	states = [4]uint32{a, b, c, d}
	for i := end; i < len(dst); i++ {
		x, v := ansStep(states[i&3], table)
		dst[i] = v
		if x < resANSBase {
			var ok bool
			x, pos, ok = ansRenorm(x, data, pos)
			if !ok {
				return errResidualANS
			}
		}
		states[i&3] = x
	}
	if pos != len(data) || states != ([4]uint32{resANSBase, resANSBase, resANSBase, resANSBase}) {
		return errResidualANS
	}
	return nil
}

func ansStep(x uint32, table *[resANSTotal]uint32) (uint32, byte) {
	slot := table[x&(resANSTotal-1)]
	return (x>>resANSScale)*((slot>>resANSScale)&(resANSTotal-1)) + (slot & (resANSTotal - 1)), byte(slot >> 24)
}
func ansRenorm(x uint32, data []byte, pos int) (uint32, int, bool) {
	if pos+2 > len(data) {
		return 0, pos, false
	}
	x = (x << 16) | uint32(binary.LittleEndian.Uint16(data[pos:]))
	return x, pos + 2, x >= resANSBase
}
