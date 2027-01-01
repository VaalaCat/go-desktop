// A pixel reader is a CPU snapshot that does not require contiguous storage.
package frame

import (
	"image"
	"time"
)

// PixelReader exposes immutable, opaque BGRA8 rows, with zero-based coordinates.
// A reader and any row returned by it may be retained until the caller no
// longer needs the snapshot. It must not reuse or modify published bytes. Row
// slices are read-only by contract; callers needing writable data must copy.
type PixelReader interface {
	Bounds() image.Rectangle
	Row(y, x, width int) []byte
	Validate(maxPixels int) error
}

// PixelWriter exposes writable BGRA8 rows within Bounds, which may be a
// nonzero-origin subregion of a larger canvas. The writer owns the bytes;
// a decoder may write all requested pixels before reporting an error.
type PixelWriter interface {
	Bounds() image.Rectangle
	Row(y, x, width int) []byte
}

// ScratchPixelReader optionally avoids allocations when a requested span
// crosses persistent storage boundaries. A returned row may alias scratch;
// the caller must consume it before reusing scratch. If the span is already
// contiguous, implementations can return their immutable storage directly.
type ScratchPixelReader interface {
	PixelReader
	RowWithScratch(y, x, width int, scratch []byte) []byte
}

// SharedPixelReader can prove that a rectangle uses the same immutable
// backing storage in another snapshot. True means all bytes are identical;
// false means unknown (not different). This avoids scans of unchanged
// persistent bands and never relies on hashes or OS damage hints.
type SharedPixelReader interface {
	PixelReader
	SharesRegion(other PixelReader, rect image.Rectangle) bool
}

// VerticalCopyProposer is an optional heuristic for immutable readers with
// intrinsic motion hints. Its offset is only a search candidate; the planner
// still scores the samples and proves every emitted copy.
type VerticalCopyProposer interface {
	PixelReader
	VerticalCopyHint(previous PixelReader, region image.Rectangle) (int, bool)
}

// TranslatedRowsProver optionally proves a prefix of the destination rect
// uses identical immutable storage at the specified previous source point.
// A result of zero means unknown, not different. As with SharedPixelReader,
// a positive result is a byte-identity proof, never an OS damage hint.
type TranslatedRowsProver interface {
	PixelReader
	ProvenTranslatedRows(previous PixelReader, dest image.Rectangle, source image.Point) int
}

// SharesRegion is an optional exact identity fast path. Readers that cannot
// prove immutable identity always fall back to pixel comparisons.
func SharesRegion(a, b PixelReader, r image.Rectangle) bool {
	if a == nil || b == nil || r.Empty() || !r.In(a.Bounds()) || !r.In(b.Bounds()) {
		return false
	}
	if s, ok := a.(SharedPixelReader); ok {
		return s.SharesRegion(b, r)
	}
	return false
}

type rowPair struct {
	a, b               PixelReader
	aScratch, bScratch []byte
}

func newRowPair(a, b PixelReader, width int) rowPair {
	p := rowPair{a: a, b: b}
	if _, ok := a.(ScratchPixelReader); ok {
		p.aScratch = make([]byte, width*4)
	}
	if _, ok := b.(ScratchPixelReader); ok {
		p.bScratch = make([]byte, width*4)
	}
	return p
}
func scratchRow(r PixelReader, y, x, w int, scratch []byte) []byte {
	if s, ok := r.(ScratchPixelReader); ok && len(scratch) >= w*4 {
		return s.RowWithScratch(y, x, w, scratch[:w*4])
	}
	return r.Row(y, x, w)
}
func (p rowPair) rows(ay, by, x, w int) ([]byte, []byte) {
	return scratchRow(p.a, ay, x, w, p.aScratch), scratchRow(p.b, by, x, w, p.bScratch)
}

// PixelFrame is equivalent to Frame without requiring materialized contiguous
// pixels. Its sequence and damage hints belong to the same source as Frame.
type PixelFrame struct {
	Buffer   PixelReader
	Sequence uint64
	// Generation identifies an explicit source replacement by an engine. Zero
	// is valid for a provider whose Source lifetime has a fixed identity.
	Generation uint64
	// InputGeneration identifies a scalable view's native input geometry.
	// Unlike Generation, it stays unchanged when only presentation size changes.
	InputGeneration uint64
	Time            time.Time
	DamageBase      uint64
	Damage          []image.Rectangle
	// Optional bounded damage metadata for readers that skipped snapshots.
	// No historical pixel storage is retained by the trail.
	DamageTrail []DamageSpan
	Motion      MotionHints
}

// AsPixelFrame adapts a legacy immutable contiguous snapshot without copying.
func AsPixelFrame(f Frame) PixelFrame {
	return PixelFrame{Buffer: f.Buffer, Sequence: f.Sequence, Time: f.Time, DamageBase: f.DamageBase, Damage: f.Damage, Motion: f.Motion}
}

// Materialize returns the same immutable image in contiguous CPU memory. A
// reader can cache that representation. Consumers must not mutate it.
func (f PixelFrame) Materialize() Frame {
	var b *Buffer
	switch v := f.Buffer.(type) {
	case *Buffer:
		b = v
	case interface{ Materialize() *Buffer }:
		b = v.Materialize()
	default:
		if f.Buffer != nil {
			b = ClonePixels(f.Buffer)
		}
	}
	return Frame{Buffer: b, Sequence: f.Sequence, Time: f.Time, DamageBase: f.DamageBase, Damage: f.Damage, Motion: f.Motion}
}

// ClonePixels makes an independent writable copy of a validated reader.
func ClonePixels(src PixelReader) *Buffer {
	if b, ok := src.(*Buffer); ok {
		return b.Clone()
	}
	sz := src.Bounds().Size()
	b, err := New(sz.X, sz.Y, sz.X*sz.Y)
	if err != nil {
		panic(err)
	}
	if src, ok := src.(ScratchPixelReader); ok {
		for y := 0; y < sz.Y; y++ {
			dst := b.Row(y, 0, sz.X)
			// A noncontiguous span can stitch directly into its final output
			// row rather than allocate and copy a temporary full-width span.
			// Other spans may return immutable storage, which we still copy.
			copy(dst, src.RowWithScratch(y, 0, sz.X, dst[:len(dst):len(dst)]))
		}
		return b
	}
	for y := 0; y < sz.Y; y++ {
		copy(b.Row(y, 0, sz.X), src.Row(y, 0, sz.X))
	}
	return b
}

// ConcurrentPixelReader explicitly permits independent Row calls from
// concurrent encoding workers. Third-party reader implementations that do
// not promise this capability remain on the serial encoding path.
type ConcurrentPixelReader interface {
	PixelReader
	ConcurrentRows() bool
}

// CanReadConcurrently is conservative: absence of the optional capability is
// not a promise. A nil optional prior image need not be read.
func CanReadConcurrently(p PixelReader) bool {
	if p == nil {
		return true
	}
	c, ok := p.(ConcurrentPixelReader)
	return ok && c.ConcurrentRows()
}
