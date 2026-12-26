// Package lossless implements protocol-neutral, byte-exact RGB prediction
// and packing kernels for immutable BGRA rows.
package lossless

import (
	"encoding/binary"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
)

// ClampPredictor implements Tight's exact clipped left+up-upperLeft predictor.
func ClampPredictor(left, up, ul byte) byte {
	return byte(max(0, min(255, int(left)+int(up)-int(ul))))
}

// Convert and filter BGRA directly, with the previous input row retained once
// per scanline. The filter remains lossless and compatible with Tight peers.
func EncodeGradient(dst []byte, src frame.PixelReader, r image.Rectangle) {
	w, h := r.Dx(), r.Dy()
	stride := w * 3
	row := src.Row(r.Min.Y, r.Min.X, w)
	out := dst[:stride]
	out[0], out[1], out[2] = row[2], row[1], row[0]
	for x := 1; x < w; x++ {
		i, j := x*4, x*3
		out[j], out[j+1], out[j+2] = row[i+2]-row[i-2], row[i+1]-row[i-3], row[i]-row[i-4]
	}
	for y := 1; y < h; y++ {
		prev := row
		row = src.Row(r.Min.Y+y, r.Min.X, w)
		out = dst[y*stride : (y+1)*stride]
		out[0], out[1], out[2] = row[2]-prev[2], row[1]-prev[1], row[0]-prev[0]
		GradientRGBRow(out, row, prev)
	}
}

// DecodeGradientRow reconstructs a row of RGB residuals into opaque BGRA.
// A nil previous row denotes the first row of a rectangle. The caller must
// provide one complete RGB row and sufficient BGRA destination/previous bytes.
func DecodeGradientRow(row, prev, in []byte) {
	w := len(row) / 4
	if w == 0 {
		return
	}
	row, in = row[:w*4], in[:w*3]
	if prev == nil {
		b, g, r := in[2], in[1], in[0]
		row[0], row[1], row[2], row[3] = b, g, r, 255
		for i, j := 4, 3; i < len(row); i, j = i+4, j+3 {
			_ = row[i+3]
			_ = in[j+2]
			b += in[j+2]
			g += in[j+1]
			r += in[j]
			row[i], row[i+1], row[i+2], row[i+3] = b, g, r, 255
		}
		return
	}
	prev = prev[:w*4]
	ub, ug, ur := prev[0], prev[1], prev[2]
	b, g, r := in[2]+ub, in[1]+ug, in[0]+ur
	row[0], row[1], row[2], row[3] = b, g, r, 255
	// A native inverse may handle the interior without changing the exact
	// clipping predictor. Go handles the tail with the original row state.
	start := decodeGradientNative(row, prev, in)
	if start > 1 {
		i := (start - 1) * 4
		b, g, r = row[i], row[i+1], row[i+2]
		ub, ug, ur = prev[i], prev[i+1], prev[i+2]
	}
	for i, j := start*4, start*3; i < len(row); i, j = i+4, j+3 {
		_ = row[i+3]
		_ = in[j+2]
		_ = prev[i+2]
		nb, ng, nr := prev[i], prev[i+1], prev[i+2]
		b = in[j+2] + ClampPredictor(b, nb, ub)
		g = in[j+1] + ClampPredictor(g, ng, ug)
		r = in[j] + ClampPredictor(r, nr, ur)
		row[i], row[i+1], row[i+2], row[i+3] = b, g, r, 255
		ub, ug, ur = nb, ng, nr
	}
}

// DecodeGradient reconstructs a complete rectangle using the same predictor.
func DecodeGradient(b *frame.Buffer, r image.Rectangle, data []byte) {
	w, h := r.Dx(), r.Dy()
	stride := w * 3
	var prev []byte
	for y := 0; y < h; y++ {
		row := b.Row(r.Min.Y+y, r.Min.X, w)
		DecodeGradientRow(row, prev, data[y*stride:(y+1)*stride])
		prev = row
	}
}

// Cheap guard: don't replace a palette-efficient rectangle with gradient.
func RichColors(src frame.PixelReader, r image.Rectangle) bool {
	var found [16][3]byte
	n := 0
	step := max(1, r.Dx()*r.Dy()/64)
	for k := 0; k < r.Dx()*r.Dy(); k += step {
		p := src.Row(r.Min.Y+k/r.Dx(), r.Min.X+k%r.Dx(), 1)
		v := [3]byte{p[0], p[1], p[2]}
		i := 0
		for i < n && found[i] != v {
			i++
		}
		if i == n {
			if n == len(found) {
				return true
			}
			found[n] = v
			n++
		}
	}
	return false
}

// Source-side sample for codec selection before converting a full rectangle.
func GradientLikely(src frame.PixelReader, r image.Rectangle) bool {
	return gradientLikely(src, r, false)
}

// GradientLikelyStaggered avoids sampling the same pixel parity or repeated
// grid phase in thin desktop rectangles. Keep the original selection predicate
// available to legacy wire adapters with existing tuned codec decisions.
func GradientLikelyStaggered(src frame.PixelReader, r image.Rectangle) bool {
	return gradientLikely(src, r, true)
}

func gradientLikely(src frame.PixelReader, r image.Rectangle, stagger bool) bool {
	w, h := r.Dx(), r.Dy()
	if w < 8 || h < 8 || w*h < 512 || w > 2048 || w*h > 1<<19 {
		return false
	}
	sx, sy := max(1, w/12), max(1, h/12)
	n, near, equal := 0, 0, 0
	if stagger {
		sx |= 1
	}
	for row, y := 0, r.Min.Y+1; y < r.Max.Y; row, y = row+1, y+sy {
		x0 := r.Min.X + 1
		if stagger {
			x0 += row % sx
		}
		for x := x0; x < r.Max.X; x += sx {
			row, prev := src.Row(y, x-1, 2), src.Row(y-1, x-1, 2)
			for k := 0; k < 3; k++ {
				pred := max(0, min(255, int(row[k])+int(prev[4+k])-int(prev[k])))
				d := row[4+k] - byte(pred)
				if d <= 4 || d >= 252 {
					near++
				}
				if row[k] == row[4+k] {
					equal++
				}
				n++
			}
		}
	}
	return n > 0 && near*100 >= n*55 && equal*100 < n*65
}

// DenseResidual identifies the narrow residual distribution for which stronger
// DEFLATE search gave a measured bandwidth benefit at moderate pixel sizes.
func DenseResidual(data []byte) bool {
	if len(data) < 2048 || len(data) > 1<<20 {
		return false
	}
	step := max(1, len(data)/1024) | 1
	if step%3 == 0 {
		step += 2
	}
	n, zero, near := 0, 0, 0
	for i := 0; i < len(data); i += step {
		v := data[i]
		n++
		if v == 0 {
			zero++
		}
		if v <= 2 || v >= 254 {
			near++
		}
	}
	return zero*100 >= n*60 && near*100 >= n*95
}

// Opaque verifies every alpha byte (not a sample). RGB-only wires must never
// reconstruct alpha=255 unless the original rectangle is actually opaque.
func Opaque(src frame.PixelReader, r image.Rectangle) bool {
	if opaque, ok := opaqueFlatNative(src, r); ok {
		return opaque
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := src.Row(y, r.Min.X, r.Dx())
		if len(row) != r.Dx()*4 {
			return false
		}
		const alphaMask = uint64(0xff000000ff000000)
		i := 0
		for ; i+32 <= len(row); i += 32 {
			_ = row[i+31]
			combined := binary.LittleEndian.Uint64(row[i:]) & binary.LittleEndian.Uint64(row[i+8:]) &
				binary.LittleEndian.Uint64(row[i+16:]) & binary.LittleEndian.Uint64(row[i+24:])
			if combined&alphaMask != alphaMask {
				return false
			}
		}
		for i += 3; i < len(row); i += 4 {
			if row[i] != 255 {
				return false
			}
		}
	}
	return true
}
