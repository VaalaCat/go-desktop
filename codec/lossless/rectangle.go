package lossless

import (
	"bytes"
	"compress/zlib"
	"errors"
	"image"
	"io"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
)

// RectMode identifies a lossless rectangle encoding independent of protocol
// framing and feature-bit assignments.
type RectMode uint8

const (
	RectRaw RectMode = iota
	RectDeflate
	RectGradient
	RectSolid
	RectSparse
	RectPalette
	RectRankPalette
	RectTextAtlas
	RectResidualANS
	RectTemporalANS
	RectSparseRuns
	RectBGR24        // packed opaque BGR literal; alpha is reconstructed as 255
	RectBGR24Deflate // deflated opaque BGR, reconstructed alpha 255
)

func (m RectMode) String() string {
	switch m {
	case RectRaw:
		return "raw"
	case RectBGR24:
		return "opaque-bgr"
	case RectBGR24Deflate:
		return "opaque-bgr-zlib"
	case RectDeflate:
		return "zlib"
	case RectGradient:
		return "gradient"
	case RectSolid:
		return "fill"
	case RectSparse:
		return "sparse"
	case RectSparseRuns:
		return "sparse-runs"
	case RectPalette:
		return "palette"
	case RectRankPalette:
		return "rank-palette"
	case RectTextAtlas:
		return "text-atlas"
	case RectResidualANS:
		return "residual-ans"
	case RectTemporalANS:
		return "temporal-ans"
	default:
		return "unknown"
	}
}

type RectOptions struct {
	Gradient, Solid, Sparse, Palette, RankPalette, TextAtlas, ResidualANS, TemporalANS bool
	PackedBGR                                                                          bool // permits packed BGR representations after exact opacity verification
	SparseRuns                                                                         bool // optionally prefer compact runs on broad sparse updates
}
type RectEncoding struct {
	Mode RectMode
	// Data is valid until the workspace is encoded again or closed. Raw and packed BGR modes
	// intentionally carry no Data; adapters can write immutable source rows.
	Data              []byte
	Bytes             int
	GradientCandidate bool
}

var rectDenseZlib = sync.Pool{New: func() any { z, _ := zlib.NewWriterLevel(io.Discard, DefaultDenseGradientLevel()); return z }}

// RectWorkspace owns reusable encoding scratch, never source pixels or
// protocol state. It is confined to one worker. Close returns compressors.
type RectWorkspace struct {
	compressed, gradient, motion bytes.Buffer
	residual, packed, ans        []byte
	anchorSpans                  anchorSpanWorkspace
	fill                         [4]byte
	zw, dense                    *zlib.Writer
}

var rectWorkspaces = sync.Pool{New: func() any { return new(RectWorkspace) }}

// AcquireRectWorkspace borrows private codec scratch for one worker. Pair
// with ReleaseRectWorkspace; callers must not retain the returned data after
// release. Size-bounded pooled scratch amortizes small per-update allocations without
// retaining a per-connection large image.
func AcquireRectWorkspace() *RectWorkspace { return rectWorkspaces.Get().(*RectWorkspace) }

// ReleaseRectWorkspace returns size-bounded scratch to the reusable pool.
func ReleaseRectWorkspace(w *RectWorkspace) {
	if w == nil {
		return
	}
	w.Close()
	const maxRetained = 1 << 20
	if w.compressed.Cap() > maxRetained {
		w.compressed = bytes.Buffer{}
	} else {
		w.compressed.Reset()
	}
	if w.gradient.Cap() > maxRetained {
		w.gradient = bytes.Buffer{}
	} else {
		w.gradient.Reset()
	}
	if w.motion.Cap() > 256<<10 {
		w.motion = bytes.Buffer{}
	} else {
		w.motion.Reset()
	}
	if cap(w.residual) > maxRetained {
		w.residual = nil
	} else {
		w.residual = w.residual[:0]
	}
	if cap(w.packed) > maxRetained {
		w.packed = nil
	} else {
		w.packed = w.packed[:0]
	}
	w.anchorSpans.reset()
	if cap(w.ans) > maxRetained {
		w.ans = nil
	} else {
		w.ans = w.ans[:0]
	}
	rectWorkspaces.Put(w)
}

func (w *RectWorkspace) Close() {
	if w.zw != nil {
		w.zw.Reset(io.Discard)
		fastZlibWriters.Put(w.zw)
		w.zw = nil
	}
	if w.dense != nil {
		w.dense.Reset(io.Discard)
		rectDenseZlib.Put(w.dense)
		w.dense = nil
	}
}
func (w *RectWorkspace) fast() *zlib.Writer {
	if w.zw == nil {
		w.zw = fastZlibWriters.Get().(*zlib.Writer)
	}
	return w.zw
}
func (w *RectWorkspace) Encode(source, previous frame.PixelReader, r image.Rectangle, o RectOptions, prefetchedSparse []byte) (RectEncoding, error) {
	return w.EncodeWithSparseCandidate(source, previous, r, o, RectEncoding{Mode: RectSparse, Data: prefetchedSparse, Bytes: len(prefetchedSparse)})
}

// SparseCandidate chooses a single bounded exact representation. Compact
// runs are useful for large sparse areas; the original mask remains the
// default for smaller changes or non-negotiating peers.
func SparseCandidate(previous, current frame.PixelReader, r image.Rectangle, allowRuns bool) (RectEncoding, error) {
	if allowRuns && int64(r.Dx())*int64(r.Dy()) >= 512*1024 {
		p, _, err := EncodeSparseRuns(previous, current, r)
		if err != nil || len(p) > 0 {
			return RectEncoding{Mode: RectSparseRuns, Data: p, Bytes: len(p)}, err
		}
	}
	p, _, err := EncodeSparse(previous, current, r)
	return RectEncoding{Mode: RectSparse, Data: p, Bytes: len(p)}, err
}

// EncodeWithSparseCandidate reuses the typed candidate from the caller's
// lossless policy probe without recomputing the mask or run stream.
func (w *RectWorkspace) EncodeWithSparseCandidate(source, previous frame.PixelReader, r image.Rectangle, o RectOptions, prefetched RectEncoding) (RectEncoding, error) {
	if source == nil || r.Empty() || !r.In(source.Bounds()) {
		return RectEncoding{}, errors.New("lossless: invalid rect")
	}
	n64 := int64(r.Dx()) * int64(r.Dy()) * 4
	if n64 > int64(^uint(0)>>1) || n64 > int64(^uint32(0)) {
		return RectEncoding{}, errors.New("lossless: rectangle too large")
	}
	n := int(n64)
	opaqueKnown, opaque := false, false
	isOpaque := func() bool {
		if !opaqueKnown {
			opaque = Opaque(source, r)
			opaqueKnown = true
		}
		return opaque
	}
	result := RectEncoding{Mode: RectRaw, Bytes: n}
	if o.Solid && n > 4 {
		if color, ok := frame.SolidBGRA(source, r); ok {
			w.fill = color
			return RectEncoding{Mode: RectSolid, Data: w.fill[:], Bytes: 4}, nil
		}
	}
	if o.PackedBGR && len(prefetched.Data) == 0 && PackedBGRLikely(source, previous, r) && (!o.TemporalANS || !TemporalANSLikely(previous, source, r)) && isOpaque() {
		return RectEncoding{Mode: RectBGR24, Bytes: n / 4 * 3}, nil
	}
	if o.TextAtlas {
		atlas, err := EncodeTextAtlas(source, r)
		if err != nil {
			return RectEncoding{}, err
		}
		if len(atlas) > 0 && len(atlas) < result.Bytes {
			result.Mode, result.Data, result.Bytes = RectTextAtlas, atlas, len(atlas)
			// Wide repeat-rich text strips are the measured fast candidate.
			// Avoid duplicate encoder work on exceptionally compact output.
			if result.Bytes < n/8 {
				return result, nil
			}
		}
	}
	if o.Sparse && previous != nil && previous.Bounds() == source.Bounds() {
		sparse := prefetched
		if len(sparse.Data) == 0 || sparse.Mode != RectSparse && !(o.SparseRuns && sparse.Mode == RectSparseRuns) {
			var err error
			sparse, err = SparseCandidate(previous, source, r, o.SparseRuns)
			if err != nil {
				return RectEncoding{}, err
			}
		}
		if len(sparse.Data) > 0 && len(sparse.Data) < result.Bytes {
			result.Mode, result.Data, result.Bytes = sparse.Mode, sparse.Data, len(sparse.Data)
		}
	}
	if o.Palette && ((result.Mode != RectSparse && result.Mode != RectSparseRuns) || result.Bytes >= n/64) {
		pal, err := EncodePalette(source, r)
		if err != nil {
			return RectEncoding{}, err
		}
		if len(pal) > 0 && len(pal) < result.Bytes {
			result.Mode, result.Data, result.Bytes = RectPalette, pal, len(pal)
		}
	}
	if o.RankPalette && (result.Mode == RectRaw || result.Bytes >= n/12) {
		pal, err := EncodeRankPalette(source, r)
		if err != nil {
			return RectEncoding{}, err
		}
		if len(pal) > 0 && len(pal) < result.Bytes {
			result.Mode, result.Data, result.Bytes = RectRankPalette, pal, len(pal)
		}
	}
	if o.TemporalANS && result.Bytes >= n/64 && TemporalANSLikely(previous, source, r) && !(o.Gradient && o.ResidualANS && GradientLikelyStaggered(source, r) && RichColors(source, r) && spatialClearlyBetter(previous, source, r)) {
		temporal, err := EncodeTemporalANS(previous, source, r)
		if err != nil {
			return RectEncoding{}, err
		}
		if len(temporal) > 0 && len(temporal) < result.Bytes {
			result.Mode, result.Data, result.Bytes = RectTemporalANS, temporal, len(temporal)
			// A strongly correlated opaque update is already tiny. Avoid
			// repeated spatial compression on high-entropy source pixels.
			if result.Bytes < n/64 {
				return result, nil
			}
		}
	}
	cheapSparse := (result.Mode == RectSparse || result.Mode == RectSparseRuns) && result.Bytes < n/64
	cheapRank := result.Mode == RectRankPalette && result.Bytes < n/12
	result.GradientCandidate = !cheapSparse && !cheapRank && o.Gradient && GradientLikelyStaggered(source, r) && RichColors(source, r) && isOpaque()
	if result.GradientCandidate {
		size := n / 4 * 3
		if cap(w.residual) < size {
			w.residual = make([]byte, size)
		} else {
			w.residual = w.residual[:size]
		}
		EncodeGradient(w.residual, source, r)
		if o.ResidualANS && ResidualANSLikely(w.residual) {
			ans, err := EncodeResidualANSInto(w.ans, w.residual)
			if err != nil {
				return RectEncoding{}, err
			}
			if len(ans) > 0 {
				w.ans = ans
			}
			if len(ans) > 0 && len(ans) < size && len(ans) < result.Bytes {
				result.Mode, result.Data, result.Bytes = RectResidualANS, ans, len(ans)
				// Correlated residuals with compact entropy output: do not
				// compress a second time on the hot path.
				if len(ans) < n/3 {
					return result, nil
				}
			}
		}
		w.gradient.Reset()
		z := w.fast()
		if DenseResidual(w.residual) && DefaultDenseGradientLevel() > 1 {
			if w.dense == nil {
				w.dense = rectDenseZlib.Get().(*zlib.Writer)
			}
			z = w.dense
		}
		z.Reset(&w.gradient)
		if _, err := z.Write(w.residual); err != nil {
			return RectEncoding{}, err
		}
		if err := z.Close(); err != nil {
			return RectEncoding{}, err
		}
		if w.gradient.Len() < size && w.gradient.Len() < result.Bytes {
			result.Mode, result.Data, result.Bytes = RectGradient, w.gradient.Bytes(), w.gradient.Len()
		}
	}
	if !cheapSparse && !cheapRank && n >= 64 && (result.Mode != RectGradient || result.Bytes >= n/8) {
		w.compressed.Reset()
		z := w.fast()
		z.Reset(&w.compressed)
		mode := RectDeflate
		limit := n
		packed := o.PackedBGR && n >= 8192 && isOpaque()
		if packed {
			mode, limit = RectBGR24Deflate, n/4*3
			stride := r.Dx() * 3
			if cap(w.packed) < stride {
				w.packed = make([]byte, stride)
			} else {
				w.packed = w.packed[:stride]
			}
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := source.Row(y, r.Min.X, r.Dx())
			if len(row) != r.Dx()*4 {
				return RectEncoding{}, errors.New("lossless: invalid source row")
			}
			if packed {
				PackBGR24(w.packed, row)
				row = w.packed
			}
			if _, err := z.Write(row); err != nil {
				return RectEncoding{}, err
			}
		}
		if err := z.Close(); err != nil {
			return RectEncoding{}, err
		}
		if w.compressed.Len() < limit && w.compressed.Len() < result.Bytes {
			result.Mode, result.Data, result.Bytes = mode, w.compressed.Bytes(), w.compressed.Len()
		}
	}
	// Opacity is always established over the complete rectangle.
	// Small literals stay in the original raw representation to avoid
	// conversion overhead; large ones can avoid transferring alpha.
	if o.PackedBGR && n >= 8192 && result.Bytes > n/4*3 && isOpaque() {
		return RectEncoding{Mode: RectBGR24, Bytes: n / 4 * 3}, nil
	}
	return result, nil
}
