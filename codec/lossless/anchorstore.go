package lossless

import (
	"bytes"
	"errors"
	"hash/crc32"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

// compactAnchorRows retains unique complete scanlines. Row lookup is an
// immutable, allocation-free slice access: there is no decompression cache,
// mutable scratch, or probabilistic equality on the decoding path.
type compactAnchorRows struct {
	bounds image.Rectangle
	stride int
	index  []uint32
	pixels []byte
}

func (a *compactAnchorRows) Bounds() image.Rectangle { return a.bounds }
func (a *compactAnchorRows) Validate(maxPixels int) error {
	if maxPixels <= 0 {
		maxPixels = frame.DefaultMaxPixels
	}
	if int64(a.bounds.Dx())*int64(a.bounds.Dy()) > int64(maxPixels) {
		return errInvalidAnchorStore
	}
	return nil
}
func (a *compactAnchorRows) Row(y, x, width int) []byte {
	i := int(a.index[y])*a.stride + x*4
	return a.pixels[i : i+width*4 : i+width*4]
}
func (*compactAnchorRows) ConcurrentRows() bool { return true }

var errInvalidAnchorStore = errors.New("lossless: invalid anchor store bounds")
var anchorRowCRC = crc32.MakeTable(crc32.Castagnoli)

// CompactAnchorRows returns an independent exact seed only when duplicate
// rows save a material fraction of the full BGRA reference. A bounded sample
// avoids scanning/copying incompressible full frames. Hash tables nominate
// rows; a full byte comparison confirms every identity, including collisions.
// A nil result asks the caller to keep its ordinary immutable reference.
func CompactAnchorRows(src frame.PixelReader) frame.PixelReader {
	if src == nil || src.Validate(MaxAnchorPixels) != nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if b.Min != (image.Point{}) || w < 32 || h < 32 || int64(w)*int64(h) < 1<<18 {
		return nil
	}
	// Probe neighboring rows at several widely separated vertical positions.
	// Only the nomination is sampled; all deduplication below is exact.
	probe := make(map[uint32]int, 64)
	duplicates, samples := 0, 0
	step := max(1, (h-8)/7)
	for group := 0; group < 8; group++ {
		y0 := min(group*step, h-8)
		for y := y0; y < y0+8; y++ {
			row := src.Row(y, 0, w)
			if len(row) != w*4 {
				return nil
			}
			key := crc32.Checksum(row, anchorRowCRC)
			if old, ok := probe[key]; ok && old != y && bytes.Equal(row, src.Row(old, 0, w)) {
				duplicates++
			}
			probe[key] = y
			samples++
		}
	}
	if duplicates*8 < samples {
		return nil
	}
	index := make([]uint32, h)
	links := make([]int, h)
	first := make(map[uint32]int, h)
	unique := make([]int, 0, h)
	for y := 0; y < h; y++ {
		row := src.Row(y, 0, w)
		if len(row) != w*4 {
			return nil
		}
		key := crc32.Checksum(row, anchorRowCRC)
		match := -1
		for k := first[key]; k != 0; k = links[k-1] {
			old := k - 1
			if bytes.Equal(row, src.Row(old, 0, w)) {
				match = old
				break
			}
		}
		if match >= 0 {
			index[y] = index[match]
			continue
		}
		index[y] = uint32(len(unique))
		unique = append(unique, y)
		links[y] = first[key]
		first[key] = y + 1
	}
	stride := w * 4
	fullBytes := int64(stride) * int64(h)
	compactBytes := int64(stride)*int64(len(unique)) + int64(h)*4
	if compactBytes*100 > fullBytes*82 {
		return nil
	}
	pixels := make([]byte, stride*len(unique))
	for i, y := range unique {
		copy(pixels[i*stride:(i+1)*stride], src.Row(y, 0, w))
	}
	return &compactAnchorRows{bounds: b, stride: stride, index: index, pixels: pixels}
}

// AnchorStorageBytes accounts for the backing byte and row-index allocations
// of an exact seed; used in resource diagnostics. Distinct references must
// be counted only once by the caller.
func AnchorStorageBytes(src frame.PixelReader) int {
	switch a := src.(type) {
	case *compactAnchorRows:
		if a != nil {
			return cap(a.pixels) + 4*cap(a.index)
		}
	case *frame.Buffer:
		if a != nil {
			return cap(a.Pix)
		}
	}
	return 0
}

// Known concrete framebuffer aliases must not be decoded in place.
// Other PixelReader implementations have the immutable-source contract.
func aliasesFramebuffer(dst frame.PixelWriter, src frame.PixelReader) bool {
	b, ok := src.(*frame.Buffer)
	return ok && dst == b
}
