package session

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"io"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/zlibpool"
)

// The frame payload is independent of message framing, streams and UI.
// Version 1: canonical compact geometry and codec headers, wire bytes and
// CRC32C trailer. Pixels are BGRA8 in top-left coordinates.
const (
	framePayloadVersion    = 1
	frameChecksumSize      = 4
	frameFullFlag          = 1
	frameRegionRepairFlag  = 2
	frameReleaseAnchorFlag = 4
	frameRaw               = 0
	frameZlib              = 1
	frameGradient          = 2
	frameCopy              = 3
	frameFill              = 4
	frameSparse            = 5
	framePalette           = 6
	frameRankPalette       = 7
	frameAnchor            = 8
	frameTextAtlas         = 9
	frameResidualANS       = 10
	frameTemporalANS       = 11
	frameAnchorSpans       = 12
	frameSparseRuns        = 13
	frameBGR24             = 14
	frameMotionMask        = 15
	frameBGR24Zlib         = 16
	frameMotionSelectors   = 17
	maxAnchorSpanHeight    = 24
	maxFrameRects          = 256
	DefaultMaxFramePayload = frame.DefaultMaxPixels*4 + 8192
)

var (
	ErrFramePayload  = errors.New("session: malformed frame payload")
	ErrFrameBaseline = errors.New("session: frame baseline unavailable")
	ErrFrameStale    = errors.New("session: stale frame sequence")
	frameCRC         = crc32.MakeTable(crc32.Castagnoli)
)

// FrameEncoder encodes immutable CPU snapshots without requiring contiguous
// materialization. Zero limits choose bounded defaults. Encode is stateless;
// priorSeq is the sequence known to be installed at the receiver. Use zero
// for the first frame, after a resize/source reset or to force a full frame.
// DamageSince is trusted as a conservative same-source snapshot contract.
type FrameEncoder struct {
	MaxPixels, MaxPayload int
	// EnableGradient permits negotiated mode 2, opaque RGB residual + zlib.
	EnableGradient bool
	// EnableCopy permits negotiated exact previous-frame moves.
	EnableCopy        bool
	EnableFill        bool
	EnableSparse      bool
	EnableSparseRuns  bool
	EnablePalette     bool
	EnableRankPalette bool
	EnableTextAtlas   bool
	EnableResidualANS bool
	EnableTemporalANS bool
	EnableAnchorSpans bool
	// Workers caps independent rectangle encoding; zero uses up to four, one is serial.
	Workers int
	// OnStats is invoked only after a successful encode, synchronously.
	// Nil disables all instrumentation (including timing and allocation).
	OnStats func(FrameEncodeStats)
	// Single per-connection reference, installed only by nextFrame after
	// successful encoding and gated by the next client's exact ACK.
	anchor      frame.PixelFrame
	anchorSpans *lossless.AnchorSpanIndex
	anchorTried bool
	planner     lossless.DeltaPlanner
}

// FrameEncodeStats contains metadata, never pixel bytes or clipboard content.
type FrameEncodeStats struct {
	Sequence, Baseline uint64
	Full               bool
	PayloadBytes       int
	Elapsed            time.Duration
	Rects              []FrameRectStats
}
type FrameRectStats struct {
	Rect              image.Rectangle
	Mode              string
	Bytes             int
	GradientCandidate bool
	Elapsed           time.Duration
}

func frameLimits(pixels, payload int) (int, int) {
	if pixels <= 0 {
		pixels = frame.DefaultMaxPixels
	}
	if payload <= 0 {
		payload = DefaultMaxFramePayload
	}
	return pixels, payload
}

func (e FrameEncoder) Encode(f frame.PixelFrame, priorSeq uint64) ([]byte, error) {
	return e.EncodeInto(nil, f, priorSeq)
}

// EncodeInto replaces dst's contents with the exact packet, reusing its
// capacity when possible. The caller owns dst and the returned bytes; do
// not reuse them while another consumer is reading the result. On error
// the scratch may have been modified. Encode remains the allocating API.
func (e FrameEncoder) EncodeInto(dst []byte, f frame.PixelFrame, priorSeq uint64) ([]byte, error) {
	return e.encode(dst, f, priorSeq, nil, nil, false)
}

// EncodeAgainst only uses a move if previous is the receiver-acknowledged,
// immutable baseline. This is optional: Encode remains a stateless no-copy path.
func (e FrameEncoder) EncodeAgainst(f, previous frame.PixelFrame) ([]byte, error) {
	return e.EncodeAgainstInto(nil, f, previous)
}

// EncodeAgainstInto is EncodeAgainst with caller-owned destination
// storage and the same lifetime contract as EncodeInto.
func (e FrameEncoder) EncodeAgainstInto(dst []byte, f, previous frame.PixelFrame) ([]byte, error) {
	return e.encode(dst, f, previous.Sequence, previous.Buffer, nil, false)
}

type preparedMoves struct {
	copies  []frame.CopyRegion
	repairs []image.Rectangle
}

func (e FrameEncoder) encodePrepared(f, previous frame.PixelFrame, copies []frame.CopyRegion, repairs []image.Rectangle) ([]byte, error) {
	return e.encodePreparedInto(nil, f, previous, copies, repairs)
}
func (e FrameEncoder) encodePreparedInto(dst []byte, f, previous frame.PixelFrame, copies []frame.CopyRegion, repairs []image.Rectangle) ([]byte, error) {
	return e.encode(dst, f, previous.Sequence, previous.Buffer, &preparedMoves{copies, repairs}, false)
}

// commitAnchor installs only a complete exact full frame. The protocol
// worker only makes it available if the next request ACKs its latest frame.
// Encode itself remains stateless, so an encode error cannot mutate state.
func (e *FrameEncoder) commitAnchor(f frame.PixelFrame, payload []byte) {
	if len(payload) < 2 {
		return
	}
	flags := payload[1]
	if flags&frameRegionRepairFlag != 0 {
		return
	}
	if flags&frameFullFlag == 0 {
		if flags&frameReleaseAnchorFlag != 0 {
			e.anchor = frame.PixelFrame{}
			e.anchorSpans = nil
			e.anchorTried = false
		} else if e.anchor.Buffer != nil && !e.anchorTried {
			header, _, ok := readExactFrameHeader(payload)
			if !ok || header.count == 0 {
				return
			}
			// Only compact a seed after the first successful delta proves
			// it survived the retention policy. The search index contains
			// positions, not backing pixel ownership.
			e.anchorTried = true
			if compact := lossless.CompactAnchorRows(e.anchor.Buffer); compact != nil {
				e.anchor.Buffer = compact
			}
		}
		return
	}
	e.anchor = frame.PixelFrame{}
	e.anchorSpans = nil
	e.anchorTried = false
	if f.Buffer == nil {
		return
	}
	b := f.Buffer.Bounds()
	if int64(b.Dx())*int64(b.Dy()) > lossless.MaxAnchorPixels {
		return
	}
	flat, ok := f.Buffer.(*frame.Buffer)
	if !ok {
		if !lossless.TextAtlasLikely(f.Buffer, b) {
			return
		}
		flat = f.Materialize().Buffer
	}
	if flat == nil || len(flat.Pix) > lossless.MaxAnchorPixels*4 {
		return
	}
	e.anchor = frame.PixelFrame{Buffer: flat, Sequence: f.Sequence, Generation: f.Generation}
	if e.EnableAnchorSpans && lossless.TextAtlasLikely(flat, b) {
		e.anchorSpans = lossless.NewAnchorSpanIndex(flat)
	}
}

// Region repair may restore exact pixels at the same acquisition sequence.
// It is internal to the explicitly negotiated hybrid region transition.
func (e FrameEncoder) encodeRegionRepair(f frame.PixelFrame, priorSeq uint64) ([]byte, error) {
	e.EnableCopy = false
	return e.encode(nil, f, priorSeq, nil, nil, true)
}
func (e FrameEncoder) encode(dst []byte, f frame.PixelFrame, priorSeq uint64, previous frame.PixelReader, prepared *preparedMoves, regionRepair bool) ([]byte, error) {
	maxPixels, maxPayload := frameLimits(e.MaxPixels, e.MaxPayload)
	var start time.Time
	if e.OnStats != nil {
		start = time.Now()
	}
	if f.Buffer == nil {
		return nil, fmt.Errorf("%w: no pixel reader", ErrFramePayload)
	}
	if err := f.Buffer.Validate(maxPixels); err != nil {
		return nil, err
	}
	bounds := f.Buffer.Bounds()
	if bounds.Min != (image.Point{}) || bounds.Dx() <= 0 || bounds.Dy() <= 0 || bounds.Dx() > 65535 || bounds.Dy() > 65535 || int64(bounds.Dx())*int64(bounds.Dy()) > int64(maxPixels) {
		return nil, fmt.Errorf("%w: invalid bounds", ErrFramePayload)
	}
	if maxPayload < minFramePayload {
		return nil, fmt.Errorf("%w: payload limit", ErrFramePayload)
	}
	full := true
	textGeometry := false
	fullAreaCopy := false
	rects := []image.Rectangle{bounds}
	if priorSeq != 0 && (priorSeq < f.Sequence || regionRepair && priorSeq == f.Sequence) {
		damage, known := f.DamageSince(priorSeq)
		if regionRepair {
			damage, known = f.Damage, f.DamageBase == priorSeq && f.Damage != nil
		}
		if known && len(damage) <= maxFrameRects {
			// Overlapping conservative hints are safe, but never encode more
			// aggregate pixels than a full frame or accept out-of-range hints.
			var area int64
			valid := true
			for _, r := range damage {
				if r.Empty() || !r.In(bounds) {
					valid = false
					break
				}
				area += int64(r.Dx()) * int64(r.Dy())
			}
			total := int64(bounds.Dx()) * int64(bounds.Dy())
			// A full-area scroll can still be an extremely cheap exact copy
			// from the acknowledged immutable baseline. Try only when copy
			// was negotiated; if verification finds no move, keep full-frame
			// tiled compression just as before.
			fullAreaCopy = valid && area == total && (e.EnableCopy || e.EnableSparse || e.EnableTemporalANS) && previous != nil && previous.Bounds() == bounds
			if valid && (area < total || fullAreaCopy) {
				full = false
				rects = damage
			}
		}
	}
	if full {
		priorSeq = 0
		// Large full frames contain mixed text, flat desktop and textured
		// regions. Negotiated gradient permits a disjoint exact tile cover
		// so each region selects its own lossless codec.
		rects, textGeometry = e.fullGeometry(f.Buffer, bounds)
	}
	var copies []frame.CopyRegion
	if !full && e.EnableCopy && previous != nil && previous.Validate(maxPixels) == nil && previous.Bounds() == bounds {
		// Copy sources refer to the immutable baseline, so copies need no
		// in-place overlap ordering. Require disjoint damage for planning.
		disjoint := true
		for i, r := range rects {
			for _, p := range rects[:i] {
				if r.Overlaps(p) {
					disjoint = false
					break
				}
			}
			if !disjoint {
				break
			}
		}
		if disjoint {
			if prepared != nil {
				copies, rects = prepared.copies, prepared.repairs
			} else {
				copies, rects = frame.PlanVerticalCopies(previous, f.Buffer, rects, maxFrameRects)
			}
		}
	}
	var prefetchedSparse lossless.RectEncoding
	if fullAreaCopy && len(copies) == 0 && e.EnableSparse && !regionRepair {
		var err error
		prefetchedSparse, err = lossless.SparseCandidate(previous, f.Buffer, bounds, e.EnableSparseRuns)
		if err != nil {
			return nil, err
		}
		if prefetchedSparse.Bytes >= bounds.Dx()*bounds.Dy()*4/16 {
			prefetchedSparse = lossless.RectEncoding{}
		}
	}
	if fullAreaCopy && len(copies) == 0 && prefetchedSparse.Bytes == 0 {
		// Full-area correlated changes may be cheaply predicted from
		// the acknowledged frame. Retain that baseline only when the
		// negotiated predictor is plausible and tiles fit its hard limit.
		if e.EnableTemporalANS && !regionRepair && lossless.TemporalANSLikely(previous, f.Buffer, bounds) {
			tiles := splitFullFrame(bounds)
			if int64(tiles[0].Dx())*int64(tiles[0].Dy())*3 <= lossless.ResidualANSMaxBytes {
				rects = tiles
			} else {
				full = true
			}
		} else {
			full = true
		}
		if full {
			priorSeq = 0
			rects, textGeometry = e.fullGeometry(f.Buffer, bounds)
		}
	}
	useAnchor, shiftedAnchor := false, false
	if !full && !regionRepair && e.anchor.Buffer != nil && e.anchor.Sequence < f.Sequence && e.anchor.Generation == f.Generation && e.anchor.Buffer.Bounds() == bounds {
		var moved, area int64
		for _, c := range copies {
			moved += int64(c.Destination.Dx()) * int64(c.Destination.Dy())
		}
		for _, r := range rects {
			area += int64(r.Dx()) * int64(r.Dy())
		}
		// Avoid extra candidate scans on dense video or tiny edits.
		shiftedAnchor = moved >= 4096 && area >= 256 && area <= int64(bounds.Dx())*int64(bounds.Dy())/3
		// Small local edits frequently restore pixels from the exact seed
		// (e.g. a moved cursor or closed menu). Compare the same-position
		// reference without paying for a complete shifted search.
		useAnchor = shiftedAnchor || (len(copies) == 0 && len(rects) <= 16 && area >= 128 && area <= 16*1024)
	}
	// Cross-position queries scan reference rows and are deliberately
	// capped per update. Same-position anchor repairs remain available
	// independently on all eligible rectangles.
	var anchorQueries [4]image.Rectangle
	if useAnchor {
		for _, r := range rects {
			area := int64(r.Dx()) * int64(r.Dy())
			for i, q := range anchorQueries {
				if area > int64(q.Dx())*int64(q.Dy()) {
					copy(anchorQueries[i+1:], anchorQueries[i:len(anchorQueries)-1])
					anchorQueries[i] = r
					break
				}
			}
		}
	}
	// Motion repairs may refer to the same immutable frame as copy
	// operations. Reuse its verified vectors rather than scanning for
	// another global motion field. Include unchanged-position pixels.
	vectors := []image.Point{{}}
	if len(copies) >= 2 && e.EnableCopy && e.EnableSparse && previous != nil && !full && !regionRepair {
		for _, move := range copies {
			v := move.Source.Sub(move.Destination.Min)
			if !slices.Contains(vectors, v) && len(vectors) < 5 {
				vectors = append(vectors, v)
			}
		}
	}
	if len(vectors) == 2 && len(copies) >= 2 {
		repairHints, evaluated := e.planner.RepairMotionHints()
		if !evaluated {
			repairHints = frame.NominateRepairMotion(previous, f.Buffer, rects, vectors[1:])
		}
		for _, v := range repairHints {
			if !slices.Contains(vectors, v) && len(vectors) < 5 {
				vectors = append(vectors, v)
			}
		}
	}
	var stats FrameEncodeStats
	if e.OnStats != nil {
		stats = FrameEncodeStats{Sequence: f.Sequence, Baseline: priorSeq, Full: full, Rects: make([]FrameRectStats, 0, len(rects)+len(copies))}
	}
	var flags byte
	if full {
		flags = frameFullFlag
	} else if regionRepair {
		flags = frameRegionRepairFlag
	}
	if cap(dst) < 32 {
		dst = make([]byte, 0, 32)
	}
	out := appendExactFrameHeaderTo(dst[:0], exactFrameHeader{flags: flags, width: bounds.Dx(), height: bounds.Dy(), sequence: f.Sequence, base: priorSeq, count: len(rects) + len(copies)})
	for _, move := range copies {
		r := move.Destination
		var scratch, coords [32]byte
		data := appendMoveCoordinates(coords[:0], r, move.Source)
		h := appendExactRectHeader(scratch[:0], r, frameCopy, len(data))
		if len(h)+len(data)+frameChecksumSize > maxPayload-len(out) {
			return nil, fmt.Errorf("%w: payload limit", ErrFramePayload)
		}
		out = append(out, h...)
		out = append(out, data...)
		if e.OnStats != nil {
			stats.Rects = append(stats.Rects, FrameRectStats{Rect: r, Mode: "copy", Bytes: len(data)})
		}
	}
	opts := lossless.RectOptions{PackedBGR: true, Gradient: e.EnableGradient, Solid: e.EnableFill, Sparse: e.EnableSparse && !full && !regionRepair, SparseRuns: e.EnableSparseRuns && !full && !regionRepair, Palette: e.EnablePalette, RankPalette: e.EnableRankPalette && full, TextAtlas: e.EnableTextAtlas && full && textGeometry, ResidualANS: e.EnableResidualANS, TemporalANS: e.EnableTemporalANS && !full && !regionRepair}
	type encodedRect struct {
		enc             lossless.RectEncoding
		reference       []byte
		referenceMode   byte
		referenceSource image.Point
		referenceSecond image.Point
		anchorPatch     bool
		elapsed         time.Duration
		err             error
	}
	// Select a second source only if it explains many pixels that the
	// primary cannot. The compressed packet retains both exact coordinates.
	motionRepair := func(w *lossless.RectWorkspace, r image.Rectangle, src image.Point, dual bool) encodedRect {
		mode := byte(frameMotionMask)
		var second image.Point
		var payload []byte
		var err error
		if dual && len(vectors) >= 2 {
			if q, ok := lossless.SelectSecondaryMotionReference(previous, f.Buffer, r, src, vectors); ok {
				payload, err = w.EncodeMotionSelectors(previous, f.Buffer, r, src, q)
				if err != nil {
					return encodedRect{err: err}
				}
				if len(payload) > 0 {
					mode, second = frameMotionSelectors, q
				}
			}
		}
		if len(payload) == 0 {
			payload, err = w.EncodeMotionMask(previous, f.Buffer, r, src)
			if err != nil {
				return encodedRect{err: err}
			}
			if len(payload) == 0 {
				return encodedRect{}
			}
		}
		var coords [32]byte
		c := appendMoveCoordinates(coords[:0], r, src)
		if mode == frameMotionSelectors {
			c = appendMoveCoordinates(c, r, second)
		}
		return encodedRect{enc: lossless.RectEncoding{Bytes: len(payload) + len(c)}, reference: payload, referenceMode: mode, referenceSource: src, referenceSecond: second}
	}
	work := func(w *lossless.RectWorkspace, r image.Rectangle) encodedRect {
		var start time.Time
		if e.OnStats != nil {
			start = time.Now()
		}
		// Large rich-color regions revealed after a window jump often
		// exactly match the seed at the same position. Avoid compressing
		// them before discovering the 12-byte reference.
		localRestore := false
		if useAnchor && !shiftedAnchor && int64(r.Dx())*int64(r.Dy()) >= 128 && lossless.AnchorRegionEqual(e.anchor.Buffer, f.Buffer, r) {
			_, solid := frame.SolidBGRA(f.Buffer, r)
			localRestore = !solid
		}
		if localRestore || (useAnchor && int64(r.Dx())*int64(r.Dy()) >= 16*1024 &&
			lossless.RichColors(f.Buffer, r) && lossless.AnchorRegionEqual(e.anchor.Buffer, f.Buffer, r)) {
			data := appendAnchorReference(nil, e.anchor.Sequence, r, r.Min)
			var elapsed time.Duration
			if e.OnStats != nil {
				elapsed = time.Since(start)
			}
			return encodedRect{enc: lossless.RectEncoding{Bytes: len(data)}, reference: data, referenceMode: frameAnchor, elapsed: elapsed}
		}
		// A dense but reference-correlated region can use a motion mask
		// rather than repeating the text pixels in an independent zlib
		// rectangle. Strong candidates avoid redundant compression.
		var motion encodedRect
		// The retained anchor span index is purpose-built for thin
		// repairs and can yield references much smaller than masks.
		// Keep that decision path intact before considering dense masks.
		thinAnchor := useAnchor && e.EnableAnchorSpans && e.anchorSpans != nil && (r.Dx() <= 48 || r.Dy() <= maxAnchorSpanHeight)
		if !thinAnchor && len(vectors) > 1 && r.Dx()*r.Dy() >= 4096 {
			_, solid := frame.SolidBGRA(f.Buffer, r)
			if !solid {
				if src, ok := lossless.SelectMotionReference(previous, f.Buffer, r, vectors); ok {
					// A mask must not win an early return over an exact
					// same-position seed reference. Check the cheap
					// proof only when a real mask candidate exists.
					if useAnchor && lossless.AnchorRegionEqual(e.anchor.Buffer, f.Buffer, r) {
						data := appendAnchorReference(nil, e.anchor.Sequence, r, r.Min)
						var elapsed time.Duration
						if e.OnStats != nil {
							elapsed = time.Since(start)
						}
						return encodedRect{enc: lossless.RectEncoding{Bytes: len(data)}, reference: data, referenceMode: frameAnchor, elapsed: elapsed}
					}
					motion = motionRepair(w, r, src, true)
					if motion.err != nil {
						return motion
					}
					if len(motion.reference) > 0 && (motion.enc.Bytes < r.Dx()*r.Dy()*4/6 || motion.enc.Bytes < r.Dx()*r.Dy()*4/5 && lossless.RichColors(f.Buffer, r)) {
						if e.OnStats != nil {
							motion.elapsed = time.Since(start)
						}
						return motion
					}
				}
			}
		}
		// A verified shifted copy costs only 12 bytes (source sequence
		// and coordinates). The nonuniform seed rules out cheaper fills;
		// skip speculative compression on this narrow hot path.
		// Narrow or shallow repair bands are better served by the bounded
		// anchor index first. Full-image search is expensive on a miss.
		// A near-identical anchor patch may justify a deferred search.
		deferShift := shiftedAnchor && e.EnableAnchorSpans && e.anchorSpans != nil && (r.Dx() <= 48 || r.Dy() <= maxAnchorSpanHeight)
		if shiftedAnchor && !deferShift {
			for _, q := range anchorQueries {
				if q == r {
					if p, ok := lossless.FindAnchorCopy(e.anchor.Buffer, f.Buffer, r); ok {
						data := appendAnchorReference(nil, e.anchor.Sequence, r, p)
						var elapsed time.Duration
						if e.OnStats != nil {
							elapsed = time.Since(start)
						}
						return encodedRect{enc: lossless.RectEncoding{Bytes: len(data)}, reference: data, referenceMode: frameAnchor, elapsed: elapsed}
					}
					break
				}
			}
		}
		var pre lossless.RectEncoding
		if r == bounds {
			pre = prefetchedSparse
		}
		v, err := w.EncodeWithSparseCandidate(f.Buffer, previous, r, opts, pre)
		var referenceData []byte
		var referenceMode byte
		var referenceSource, referenceSecond image.Point
		var anchorPatch bool
		if err == nil && len(motion.reference) > 0 && motion.enc.Bytes < v.Bytes {
			referenceData, referenceMode, referenceSource, referenceSecond = motion.reference, motion.referenceMode, motion.referenceSource, motion.referenceSecond
			v = motion.enc
		}
		if err == nil && useAnchor && v.Bytes > 28 && int64(r.Dx())*int64(r.Dy()) >= 128 {
			same, patch, ae := lossless.EncodeAnchorRepair(e.anchor.Buffer, f.Buffer, r)
			if ae != nil {
				return encodedRect{err: ae}
			}
			if same || len(patch) > 0 {
				prefix := appendAnchorReference(nil, e.anchor.Sequence, r, r.Min)
				if len(prefix)+len(patch) < v.Bytes {
					referenceData = append(prefix, patch...)
					referenceMode = frameAnchor
					anchorPatch = len(patch) > 0
					v = lossless.RectEncoding{Bytes: len(referenceData)}
				}
			}
		}
		if err == nil && useAnchor && e.EnableAnchorSpans && e.anchorSpans != nil && v.Bytes >= 128 && (r.Dy() <= maxAnchorSpanHeight || r.Dx() <= 48) {
			for _, q := range anchorQueries {
				if q != r {
					continue
				}
				prefix := binary.AppendUvarint(nil, e.anchor.Sequence)
				packet, ae := w.EncodeAnchorSpans(e.anchorSpans, e.anchor.Buffer, previous, f.Buffer, r, v.Bytes-len(prefix))
				if ae != nil {
					return encodedRect{err: ae}
				}
				if len(packet) > 0 && len(packet)+len(prefix) < v.Bytes {
					referenceData = append(prefix, packet...)
					referenceMode = frameAnchorSpans
					anchorPatch = false
					v = lossless.RectEncoding{Bytes: len(referenceData)}
				}
				break
			}
		}
		// Small exact-reference repairs indicate strong similarity to the
		// anchor. Try a verified alternate location only in that case,
		// rather than search the entire anchor before compressing each band.
		if err == nil && deferShift && anchorPatch && int64(v.Bytes)*128 < int64(r.Dx())*int64(r.Dy())*4 {
			for _, q := range anchorQueries {
				if q != r {
					continue
				}
				if p, ok := lossless.FindAnchorCopy(e.anchor.Buffer, f.Buffer, r); ok {
					data := appendAnchorReference(nil, e.anchor.Sequence, r, p)
					if len(data) < v.Bytes {
						referenceData, referenceMode, anchorPatch = data, frameAnchor, false
						v = lossless.RectEncoding{Bytes: len(data)}
					}
				}
				break
			}
		}
		// For thin repairs, try a motion mask only after the specialized
		// anchor and ordinary codecs had their chance. Tiny exact spans
		// already have a compact representation; avoid a redundant trial.
		if err == nil && thinAnchor && len(vectors) > 1 && r.Dx()*r.Dy() >= 4096 && v.Bytes >= max(128, r.Dx()*r.Dy()/16) {
			if src, ok := lossless.SelectMotionReference(previous, f.Buffer, r, vectors); ok {
				payload, me := w.EncodeMotionMask(previous, f.Buffer, r, src)
				if me != nil {
					return encodedRect{err: me}
				}
				if len(payload) > 0 {
					var coords [16]byte
					size := len(payload) + len(appendMoveCoordinates(coords[:0], r, src))
					if size < v.Bytes {
						referenceData, referenceMode, referenceSource, anchorPatch = payload, frameMotionMask, src, false
						v = lossless.RectEncoding{Bytes: size}
					}
				}
			}
		}
		var elapsed time.Duration
		if e.OnStats != nil {
			elapsed = time.Since(start)
		}
		return encodedRect{enc: v, reference: referenceData, referenceMode: referenceMode, referenceSource: referenceSource, referenceSecond: referenceSecond, anchorPatch: anchorPatch, elapsed: elapsed, err: err}
	}
	var dualMotionArea, independentArea int64
	var anchorUsed bool
	appendRect := func(r image.Rectangle, v encodedRect) error {
		if v.err != nil {
			return fmt.Errorf("%w: %v", ErrFramePayload, v.err)
		}
		wireLen := v.enc.Bytes
		var mode byte
		if v.reference != nil {
			mode = v.referenceMode
		} else {
			switch v.enc.Mode {
			case lossless.RectRaw:
				mode = frameRaw
			case lossless.RectBGR24:
				mode = frameBGR24
			case lossless.RectDeflate:
				mode = frameZlib
			case lossless.RectBGR24Deflate:
				mode = frameBGR24Zlib
			case lossless.RectGradient:
				mode = frameGradient
			case lossless.RectSolid:
				mode = frameFill
			case lossless.RectSparse:
				mode = frameSparse
			case lossless.RectSparseRuns:
				mode = frameSparseRuns
			case lossless.RectPalette:
				mode = framePalette
			case lossless.RectRankPalette:
				mode = frameRankPalette
			case lossless.RectTextAtlas:
				mode = frameTextAtlas
			case lossless.RectResidualANS:
				mode = frameResidualANS
			case lossless.RectTemporalANS:
				mode = frameTemporalANS
			default:
				return fmt.Errorf("%w: unknown rectangle codec", ErrFramePayload)
			}
		}
		area := int64(r.Dx()) * int64(r.Dy())
		if mode == frameMotionSelectors {
			dualMotionArea += area
		}
		switch mode {
		case frameRaw, frameBGR24, frameZlib, frameBGR24Zlib, frameGradient, frameResidualANS:
			independentArea += area
		}
		if mode == frameAnchor || mode == frameAnchorSpans {
			anchorUsed = true
		}
		var scratch [32]byte
		h := appendExactRectHeader(scratch[:0], r, mode, wireLen)
		if wireLen > maxPayload-len(out)-len(h)-frameChecksumSize {
			return fmt.Errorf("%w: payload limit", ErrFramePayload)
		}
		out = append(out, h...)
		if mode == frameMotionMask || mode == frameMotionSelectors {
			out = appendMoveCoordinates(out, r, v.referenceSource)
			if mode == frameMotionSelectors {
				out = appendMoveCoordinates(out, r, v.referenceSecond)
			}
			out = append(out, v.reference...)
		} else if mode == frameAnchor || mode == frameAnchorSpans {
			out = append(out, v.reference...)
		} else if mode == frameBGR24 {
			stride := r.Dx() * 3
			start := len(out)
			out = slices.Grow(out, wireLen)[:start+wireLen]
			for y := r.Min.Y; y < r.Max.Y; y++ {
				row := f.Buffer.Row(y, r.Min.X, r.Dx())
				if len(row) != r.Dx()*4 {
					return fmt.Errorf("%w: invalid row", ErrFramePayload)
				}
				i := start + (y-r.Min.Y)*stride
				lossless.PackBGR24(out[i:i+stride], row)
			}
		} else if mode != frameRaw {
			out = append(out, v.enc.Data...)
		} else {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				row := f.Buffer.Row(y, r.Min.X, r.Dx())
				if len(row) != r.Dx()*4 {
					return fmt.Errorf("%w: invalid row", ErrFramePayload)
				}
				out = append(out, row...)
			}
		}
		if e.OnStats != nil {
			label := v.enc.Mode.String()
			if mode == frameAnchorSpans {
				label = "anchor-spans"
			}
			if mode == frameMotionMask {
				label = "motion-mask"
			}
			if mode == frameMotionSelectors {
				label = "motion-selectors"
			}
			if mode == frameAnchor {
				label = "anchor"
				if v.anchorPatch {
					label = "anchor-patch"
				}
			}
			stats.Rects = append(stats.Rects, FrameRectStats{Rect: r, Mode: label, Bytes: wireLen, GradientCandidate: v.enc.GradientCandidate, Elapsed: v.elapsed})
		}
		return nil
	}
	// Independent rectangles can be encoded concurrently; commit in original
	// order. Raw data is never duplicated into the worker result and every
	// encoded payload is bounded by its source rectangle.
	workers := e.Workers
	if workers <= 0 {
		workers = 4
	}
	workers = min(workers, runtime.GOMAXPROCS(0), len(rects), 8)
	var rectArea int64
	for _, r := range rects {
		rectArea += int64(r.Dx()) * int64(r.Dy())
	}
	if workers < 2 || len(rects) < 4 || rectArea < 256*1024 || !frame.CanReadConcurrently(f.Buffer) || !frame.CanReadConcurrently(previous) {
		w := lossless.AcquireRectWorkspace()
		defer lossless.ReleaseRectWorkspace(w)
		for _, r := range rects {
			if err := appendRect(r, work(w, r)); err != nil {
				return nil, err
			}
		}
	} else {
		// Retain at most one encoded result per worker. The serial
		// packet writer acknowledges each result only after consuming
		// its private workspace bytes, so neither codec output nor
		// motion packets need clone-and-accumulate ownership.
		type completion struct {
			index int
			value encodedRect
			ack   chan struct{}
		}
		var wg sync.WaitGroup
		jobs := make(chan int, len(rects))
		ready := make(chan completion, workers)
		stop := make(chan struct{})
		for i := range rects {
			jobs <- i
		}
		close(jobs)
		for j := 0; j < workers; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := lossless.AcquireRectWorkspace()
				defer lossless.ReleaseRectWorkspace(w)
				ack := make(chan struct{}, 1)
				for i := range jobs {
					v := work(w, rects[i])
					select {
					case ready <- completion{i, v, ack}:
					case <-stop:
						return
					}
					select {
					case <-ack:
					case <-stop:
						return
					}
				}
			}()
		}
		pending := make([]completion, len(rects))
		for next := 0; next < len(rects); {
			finished := <-ready
			pending[finished.index] = finished
			for next < len(rects) && pending[next].ack != nil {
				item := pending[next]
				pending[next] = completion{}
				if err := appendRect(rects[next], item.value); err != nil {
					close(stop)
					wg.Wait()
					return nil, err
				}
				item.ack <- struct{}{}
				next++
			}
		}
		wg.Wait()
	}
	// A pinned full seed is only an optional compression reference. If
	// the first delta already contains broad verified composited motion
	// or almost entirely new independently encoded pixels and no seed
	// reference, keeping a third full canvas is unlikely to pay for
	// itself. Explicitly retire the seed after the exact delta. Ordinary
	// text, one-vector scrolling and small edits retain it.
	screenArea := int64(bounds.Dx()) * int64(bounds.Dy())
	if !full && !regionRepair && e.anchor.Buffer != nil && e.anchor.Sequence == priorSeq &&
		!anchorUsed && (dualMotionArea >= screenArea/8 || independentArea >= screenArea*3/4) {
		out[1] |= frameReleaseAnchorFlag
	}
	var trailer [frameChecksumSize]byte
	binary.BigEndian.PutUint32(trailer[:], crc32.Checksum(out, frameCRC))
	out = append(out, trailer[:]...)
	if e.OnStats != nil {
		stats.PayloadBytes = len(out)
		stats.Elapsed = time.Since(start)
		e.OnStats(stats)
	}
	return out, nil
}

// fullGeometry selects wide bounded strips for text-dominant full images.
// Other images retain P18 square geometry. Probe is cheap and content-only;
// it cannot change exactness or the negotiated codec bounds.
func (e FrameEncoder) fullGeometry(src frame.PixelReader, bounds image.Rectangle) ([]image.Rectangle, bool) {
	// Independent high-entropy pixels do not need many tiny predictor
	// tiles. A single literal rectangle minimizes packet framing and
	// avoids unnecessary worker buffers. The codec still checks opacity
	// and can choose a different exact representation if needed.
	if lossless.PackedBGRLikely(src, nil, bounds) {
		return []image.Rectangle{bounds}, false
	}
	if e.EnableTextAtlas && int64(bounds.Dx())*int64(bounds.Dy()) > 1<<19 && lossless.TextAtlasLikely(src, bounds) {
		step := min(128, lossless.TextAtlasMaxPixels/bounds.Dx())
		if step >= 8 && (bounds.Dy()+step-1)/step <= maxFrameRects {
			rects := make([]image.Rectangle, 0, (bounds.Dy()+step-1)/step)
			for y := bounds.Min.Y; y < bounds.Max.Y; y += step {
				rects = append(rects, image.Rect(bounds.Min.X, y, bounds.Max.X, min(y+step, bounds.Max.Y)))
			}
			return rects, true
		}
	}
	if e.EnableGradient && int64(bounds.Dx())*int64(bounds.Dy()) > 1<<19 {
		return splitFullFrame(bounds), false
	}
	return []image.Rectangle{bounds}, false
}

// splitFullFrame returns a bounded, disjoint cover of the complete image.
func splitFullFrame(bounds image.Rectangle) []image.Rectangle {
	tile := 256
	for ((bounds.Dx()+tile-1)/tile)*((bounds.Dy()+tile-1)/tile) > maxFrameRects {
		tile *= 2
	}
	out := make([]image.Rectangle, 0, ((bounds.Dx()+tile-1)/tile)*((bounds.Dy()+tile-1)/tile))
	for y := 0; y < bounds.Dy(); y += tile {
		for x := 0; x < bounds.Dx(); x += tile {
			out = append(out, image.Rect(x, y, min(x+tile, bounds.Dx()), min(y+tile, bounds.Dy())))
		}
	}
	return out
}

// FrameDecoder owns one last immutable image. Returned frames may be safely
// retained; subsequent applies never mutate them or borrow packet buffers.
// Apply and Sequence are intended for one ordered receiver goroutine.
type FrameDecoder struct {
	MaxPixels, MaxPayload int
	// EnableGradient must match the negotiated peer feature.
	EnableGradient    bool
	EnableCopy        bool
	EnableFill        bool
	EnableSparse      bool
	EnableSparseRuns  bool
	EnablePalette     bool
	EnableRankPalette bool
	EnableAnchor      bool
	EnableTextAtlas   bool
	EnableResidualANS bool
	EnableTemporalANS bool
	EnableAnchorSpans bool
	Workers           int
	last              frame.Frame
	anchor            frame.PixelFrame
	anchorTried       bool
	borrowed          bool
	spare             *frame.Buffer
	reserve           *frame.Buffer // released seed, reused across keyframe generations
	// A reusable previous-generation buffer differs from the committed
	// frame only inside these private, verified destination rectangles.
	// Invalidate before writing any candidate, including failed packets.
	spareKnown bool
	spareDirty []image.Rectangle
}

// BorrowedFrameDecoder is the explicit fast path for synchronous rendering.
// Apply returns read-only pixels valid until the next Apply; callers that
// retain a picture must Clone it first. It reuses at most two candidate
// buffers, while a malformed packet never mutates the committed picture.
// FrameDecoder itself remains immutable and retains safe across-frame semantics.
type BorrowedFrameDecoder struct{ decoder FrameDecoder }

func NewBorrowedFrameDecoder(options FrameDecoder) *BorrowedFrameDecoder {
	options.last = frame.Frame{}
	options.anchor = frame.PixelFrame{}
	options.anchorTried = false
	options.spare = nil
	options.reserve = nil
	options.spareKnown = false
	options.spareDirty = nil
	options.borrowed = true
	return &BorrowedFrameDecoder{decoder: options}
}
func (d *BorrowedFrameDecoder) Apply(payload []byte) (frame.Frame, error) {
	return d.decoder.Apply(payload)
}
func (d *BorrowedFrameDecoder) Sequence() (uint64, bool) { return d.decoder.Sequence() }

func (d *FrameDecoder) Sequence() (uint64, bool) { return d.last.Sequence, d.last.Buffer != nil }

type frameRect struct {
	r      image.Rectangle
	mode   byte
	data   []byte
	source image.Point // parsed exact copy source; anchor data excludes its prefix
	second image.Point // optional second motion reference
}

func (d *FrameDecoder) Apply(payload []byte) (frame.Frame, error) {
	return d.apply(payload, image.Rectangle{})
}
func (d *FrameDecoder) apply(payload []byte, repairROI image.Rectangle) (frame.Frame, error) {
	maxPixels, maxPayload := frameLimits(d.MaxPixels, d.MaxPayload)
	fail := func(msg string) (frame.Frame, error) {
		return frame.Frame{}, fmt.Errorf("%w: %s", ErrFramePayload, msg)
	}
	if len(payload) < minFramePayload || len(payload) > maxPayload {
		return fail("payload size")
	}
	body := payload[:len(payload)-frameChecksumSize]
	if crc32.Checksum(body, frameCRC) != binary.BigEndian.Uint32(payload[len(body):]) {
		return fail("checksum")
	}
	hdr, rest, ok := readExactFrameHeader(body)
	if !ok {
		return fail("version, flags or header")
	}
	repair := hdr.flags&frameRegionRepairFlag != 0
	full := hdr.flags&frameFullFlag != 0
	releaseAnchor := hdr.flags&frameReleaseAnchorFlag != 0
	if releaseAnchor && (full || repair || !d.EnableAnchor || d.anchor.Buffer == nil) {
		return fail("unexpected anchor release")
	}
	if repair != !repairROI.Empty() || repair && full {
		return fail("unexpected region repair")
	}
	w, h, seq, base, count := hdr.width, hdr.height, hdr.sequence, hdr.base, hdr.count
	body = rest
	if w <= 0 || h <= 0 || int64(w)*int64(h) > int64(maxPixels) || int64(w)*int64(h)*4 > int64(^uint(0)>>1) || count > maxFrameRects {
		return fail("frame dimensions or rect count")
	}
	bounds := image.Rect(0, 0, w, h)
	if d.last.Buffer != nil && (seq < d.last.Sequence || seq == d.last.Sequence && !repair) {
		return frame.Frame{}, ErrFrameStale
	}
	if full {
		if base != 0 || count == 0 || (count != 1 && !d.EnableGradient && !d.EnableTextAtlas) {
			return fail("full frame shape")
		}
	} else {
		if base == 0 || seq < base || seq == base && !repair || d.last.Buffer == nil || d.last.Sequence != base || d.last.Buffer.Bounds() != bounds {
			return frame.Frame{}, ErrFrameBaseline
		}
	}
	// Validate all structural lengths, rectangles, aggregate decoded pixel
	// area and codecs before allocating candidate pixel storage.
	parts := make([]frameRect, 0, count)
	var area, repairArea int64
	for i := 0; i < count; i++ {
		r, mode, n, rest, ok := readExactRectHeader(body)
		if !ok {
			return fail("truncated rectangle header")
		}
		rw, rh := r.Dx(), r.Dy()
		body = rest
		if r.Empty() || !r.In(bounds) || mode > frameMotionSelectors || ((mode == frameMotionMask || mode == frameMotionSelectors) && (!d.EnableCopy || !d.EnableSparse || full || repair)) || (mode == frameSparseRuns && (!d.EnableSparseRuns || !d.EnableSparse || full || repair)) || (mode == frameAnchorSpans && (!d.EnableAnchorSpans || !d.EnableAnchor || full || repair || d.anchor.Buffer == nil || d.anchor.Buffer.Bounds() != bounds)) || (mode == frameTemporalANS && (!d.EnableTemporalANS || full || repair)) || (mode == frameResidualANS && (!d.EnableResidualANS || !d.EnableGradient)) || (mode == frameTextAtlas && (!d.EnableTextAtlas || !full)) || (mode == frameAnchor && (!d.EnableAnchor || full || repair || d.anchor.Buffer == nil || d.anchor.Buffer.Bounds() != bounds)) || (mode == frameRankPalette && !d.EnableRankPalette) || (mode == framePalette && !d.EnablePalette) || (mode == frameSparse && (!d.EnableSparse || full || repair)) || (mode == frameGradient && !d.EnableGradient) || (mode == frameCopy && (!d.EnableCopy || full)) || (mode == frameFill && !d.EnableFill) {
			return fail("invalid rectangle")
		}
		if full || repair {
			for _, prev := range parts {
				if r.Overlaps(prev.r) {
					return fail("overlapping full frame rectangles")
				}
			}
		}
		area += int64(rw) * int64(rh)
		if repair {
			if mode == frameCopy {
				return fail("copy in exact ROI repair")
			}
			q := r.Intersect(repairROI)
			repairArea += int64(q.Dx()) * int64(q.Dy())
		}
		decoded := uint64(rw) * uint64(rh) * 4
		if area > int64(w)*int64(h) || n > uint64(len(body)) || n == 0 || (mode == frameRaw && n != decoded) || (mode == frameBGR24 && n != decoded/4*3) || (mode == frameZlib && n >= decoded) || (mode == frameBGR24Zlib && n >= decoded/4*3) || ((mode == frameGradient || mode == frameResidualANS || mode == frameTemporalANS) && n >= decoded/4*3) || ((mode == frameResidualANS || mode == frameTemporalANS) && (decoded/4*3 > lossless.ResidualANSMaxBytes || decoded/4*3 < 2048)) || (mode == frameAnchorSpans && (n >= decoded || decoded/4 > lossless.MaxAnchorSpanPixels || decoded/4 < 128)) || (mode == frameFill && (n != 4 || decoded <= 4)) || ((mode == frameSparse || mode == frameSparseRuns) && n >= decoded) || (mode == frameSparseRuns && (decoded/4 < 512 || decoded/4 > lossless.MaxSparseRunPixels)) || ((mode == framePalette || mode == frameRankPalette || mode == frameTextAtlas) && n >= decoded) {
			return fail("rectangle length")
		}
		part := frameRect{r: r, mode: mode, data: body[:int(n)]}
		if mode == frameAnchor || mode == frameAnchorSpans {
			anchorSeq, good := takeVar(&part.data, ^uint64(0))
			if !good {
				return fail("anchor sequence")
			}
			if anchorSeq != d.anchor.Sequence {
				return fail("anchor sequence")
			}
		}
		if mode == frameAnchorSpans && len(part.data) < 2 {
			return fail("anchor span length")
		}
		if mode == frameCopy || mode == frameAnchor || mode == frameMotionMask || mode == frameMotionSelectors {
			var good bool
			part.source, part.data, good = readMoveCoordinates(part.data, r)
			sourceRect := image.Rectangle{Min: part.source, Max: part.source.Add(r.Size())}
			motion := mode == frameMotionMask || mode == frameMotionSelectors
			if !good || !motion && !sourceRect.In(bounds) || motion && !sourceRect.Overlaps(bounds) {
				return fail("copy source bounds")
			}
			if mode == frameMotionSelectors {
				part.second, part.data, good = readMoveCoordinates(part.data, r)
				s := image.Rectangle{Min: part.second, Max: part.second.Add(r.Size())}
				if !good || part.second == part.source || !s.Overlaps(bounds) {
					return fail("secondary motion source bounds")
				}
			}
			if mode == frameCopy && len(part.data) != 0 {
				return fail("copy length")
			}
			if motion && (len(part.data) < 2 || uint64(len(part.data)) >= decoded || decoded/4 < 4096 || decoded/4 > lossless.MaxMotionMaskPixels) {
				return fail("motion mask length")
			}
			if mode == frameAnchor && len(part.data) > 0 && (uint64(len(part.data)) >= decoded || decoded < 512*4 || part.source != r.Min) {
				return fail("anchor patch coordinates/length")
			}
		}
		parts = append(parts, part)
		body = body[int(n):]
	}
	if repair && (!repairROI.In(bounds) || repairArea != int64(repairROI.Dx())*int64(repairROI.Dy())) {
		return fail("incomplete exact ROI repair")
	}
	if full && area != int64(w)*int64(h) {
		return fail("incomplete full frame")
	}
	if len(body) != 0 {
		return fail("trailing bytes")
	}
	// Structural validation done. The private candidate can be written
	// incrementally and discarded on any decompression error; the visible
	// framebuffer only changes at the final commit.
	var dst *frame.Buffer
	var err error
	old := d.last.Buffer
	oldAnchor := d.anchor.Buffer
	// Prepare an independent compact seed before selecting a candidate
	// canvas, but commit its ownership only after the delta succeeds.
	// This can make the very first borrowed move safely in-place while
	// leaving both visible canvas and original seed intact on failure.
	// Skip empty deltas and seeds explicitly retired by this packet.
	effectiveAnchor := oldAnchor
	compactAttempt := !full && !repair && !releaseAnchor && count > 0 && oldAnchor != nil && !d.anchorTried
	if compactAttempt {
		if compact := lossless.CompactAnchorRows(oldAnchor); compact != nil {
			effectiveAnchor = compact
		}
	}
	// Only non-fallible, fully validated, reference-independent writes
	// may update a borrowed canvas in place. The retained anchor must
	// never be overwritten, and immutable decoding remains unchanged.
	direct := d.borrowed && !full && !repair && count > 0 && old != nil && old != effectiveAnchor
	// A single sparse patch is also transactional: its codec validates
	// the entire compressed stream and all positions before the first
	// write. It then updates only literals on the borrowed current canvas.
	directSparse := direct && count == 1 && (parts[0].mode == frameSparse || parts[0].mode == frameSparseRuns)
	if direct && !directSparse {
		for _, part := range parts {
			switch part.mode {
			case frameRaw, frameFill, frameBGR24:
			case frameAnchor:
				if len(part.data) != 0 {
					direct = false
				}
			default:
				direct = false
			}
			if !direct {
				break
			}
		}
	}
	// Compact repairs, optionally with moves, can be validated transactionally
	// before mutating the borrowed current canvas. It needs no third
	// full-size framebuffer or synchronization from a prior candidate.
	staged := false
	if d.borrowed && !direct && !full && !repair && old != nil && old != effectiveAnchor {
		staged, err = commitBorrowedUpdate(old, effectiveAnchor, parts)
		if err != nil {
			return fail(err.Error())
		}
		direct = staged
	}
	reusable := func(b *frame.Buffer) bool {
		return b != nil && b != old && b != effectiveAnchor && b.Bounds() == bounds && b.Validate(maxPixels) == nil
	}
	if direct {
		dst = old
	} else if d.borrowed {
		if reusable(d.spare) {
			dst = d.spare
		} else if reusable(d.reserve) {
			dst = d.reserve
		}
	}
	// Snapshot the proof before invalidating it. A structural failure
	// above never touched spare; a codec failure below may have overwritten
	// some spare pixels, so subsequent attempts must reconstruct normally.
	syncSpare := !direct && dst != nil && dst == d.spare && d.spareKnown
	if !direct && dst != nil && count != 0 {
		d.spareKnown = false
	}
	if direct {
		// No operation here can fail after validation; all writes are
		// literals/fills or exact copies from the separate anchor, or one
		// sparse operation that validates completely before applying.
	} else if full {
		if dst == nil {
			dst, err = frame.New(w, h, maxPixels)
		}
	} else if count == 0 {
		dst = old
	} else if syncSpare {
		syncBorrowedSpare(dst, old, d.spareDirty, parts)
	} else {
		dst, err = preserveInto(old, dst, parts, area, maxPixels)
	}
	if err != nil {
		return frame.Frame{}, err
	}
	damage := make([]image.Rectangle, 0, count)
	applyPart := func(p frameRect) error {
		if p.mode == frameRaw {
			writeRawRect(dst, p.r, p.data)
		} else if p.mode == frameBGR24 {
			writeBGR24Rect(dst, p.r, p.data)
		} else if p.mode == frameFill {
			fillCanvasRect(dst, p.r, p.data)
		} else if p.mode == frameCopy || p.mode == frameAnchor {
			var ref frame.PixelReader = d.last.Buffer
			if p.mode == frameAnchor {
				ref = effectiveAnchor
				if len(p.data) > 0 {
					return lossless.DecodeSparse(dst, ref, p.r, p.data)
				}
			}
			x, y := p.source.X, p.source.Y
			// Full-width moves can use one contiguous memmove rather than
			// thousands of row calls. Source stays immutable even if overlap.
			if flat, ok := ref.(*frame.Buffer); ok && x == 0 && p.r.Min.X == 0 && p.r.Dx() == w && dst.Stride == w*4 && flat.Stride == w*4 {
				copy(dst.Pix[p.r.Min.Y*w*4:p.r.Max.Y*w*4], flat.Pix[y*w*4:(y+p.r.Dy())*w*4])
			} else {
				for dy := 0; dy < p.r.Dy(); dy++ {
					copy(dst.Row(p.r.Min.Y+dy, p.r.Min.X, p.r.Dx()), ref.Row(y+dy, x, p.r.Dx()))
				}
			}
		} else if p.mode == frameMotionMask {
			return lossless.DecodeMotionMaskTo(dst, d.last.Buffer, p.r, p.source, p.data)
		} else if p.mode == frameMotionSelectors {
			return lossless.DecodeMotionSelectorsTo(dst, d.last.Buffer, p.r, p.source, p.second, p.data)
		} else if p.mode == frameAnchorSpans {
			return lossless.DecodeAnchorSpans(dst, d.last.Buffer, effectiveAnchor, p.r, p.data)
		} else if p.mode == frameTemporalANS {
			return lossless.DecodeTemporalANS(dst, d.last.Buffer, p.r, p.data)
		} else if p.mode == frameResidualANS {
			return lossless.DecodeResidualANSRect(dst, p.r, p.data)
		} else if p.mode == frameTextAtlas {
			if err := lossless.DecodeTextAtlasCandidate(dst, p.r, p.data); err != nil {
				return err
			}
		} else if p.mode == frameRankPalette {
			if err := lossless.DecodeRankPalette(dst, p.r, p.data); err != nil {
				return err
			}
		} else if p.mode == framePalette {
			if err := lossless.DecodePalette(dst, p.r, p.data); err != nil {
				return err
			}
		} else if p.mode == frameSparseRuns {
			if directSparse {
				return lossless.ApplySparseRunsInPlace(dst, p.r, p.data)
			}
			if err := lossless.DecodeSparseRuns(dst, d.last.Buffer, p.r, p.data); err != nil {
				return err
			}
		} else if p.mode == frameSparse {
			if directSparse {
				return lossless.ApplySparseInPlace(dst, p.r, p.data)
			}
			if err := lossless.DecodeSparse(dst, d.last.Buffer, p.r, p.data); err != nil {
				return err
			}
		} else if err := decodeFrameRect(dst, p); err != nil {
			return err
		}
		return nil
	}
	disjoint := true
	for i, p := range parts {
		damage = append(damage, p.r)
		if disjoint {
			for _, q := range parts[:i] {
				if p.r.Overlaps(q.r) {
					disjoint = false
					break
				}
			}
		}
	}
	workers := d.Workers
	if workers <= 0 {
		workers = 4
	}
	workers = min(workers, runtime.GOMAXPROCS(0), len(parts), 8)
	if staged {
		// The validated move and compact repairs have already committed.
	} else if workers >= 2 && len(parts) >= 4 && area >= 512*1024 && disjoint {
		jobs := make(chan int, len(parts))
		for i := range parts {
			jobs <- i
		}
		close(jobs)
		failures := make([]error, len(parts))
		var wg sync.WaitGroup
		for j := 0; j < workers; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					failures[i] = applyPart(parts[i])
				}
			}()
		}
		wg.Wait()
		for _, err := range failures {
			if err != nil {
				return fail(err.Error())
			}
		}
	} else {
		for _, p := range parts {
			if err := applyPart(p); err != nil {
				return fail(err.Error())
			}
		}
	}
	f := frame.Frame{Buffer: dst, Sequence: seq, Time: time.Now(), DamageBase: base, Damage: damage}
	if full {
		f.Damage = nil
		d.anchor = frame.PixelFrame{}
		d.anchorTried = false
		if d.EnableAnchor && int64(w)*int64(h) <= lossless.MaxAnchorPixels {
			d.anchor = frame.PixelFrame{Buffer: dst, Sequence: f.Sequence}
		}
	} // no previous baseline implied by full frames
	if releaseAnchor {
		// Releasing the optional seed is itself transactional: a rejected
		// delta must leave the previous seed available for a retry.
		d.anchor = frame.PixelFrame{}
		d.anchorTried = false
		d.reserve = nil
	} else if compactAttempt {
		d.anchorTried = true
		d.anchor.Buffer = effectiveAnchor
	}
	if direct {
		// The spare (if any) now also differs by these newly committed
		// destinations. Keep a conservative bounded proof, or invalidate.
		if d.spareKnown {
			var priorArea int64
			for _, r := range d.spareDirty {
				priorArea += int64(r.Dx()) * int64(r.Dy())
			}
			if len(d.spareDirty)+len(damage) > 64 || priorArea+area >= int64(w)*int64(h)/2 {
				d.spareKnown = false
				d.spareDirty = d.spareDirty[:0]
			} else {
				n := len(d.spareDirty) + len(damage)
				if cap(d.spareDirty) < n {
					v := make([]image.Rectangle, len(d.spareDirty), n)
					copy(v, d.spareDirty)
					d.spareDirty = v
				}
				d.spareDirty = append(d.spareDirty, damage...)
			}
		}
	} else if d.borrowed && dst != old {
		olderSpare, olderReserve := d.spare, d.reserve
		d.spare, d.reserve = old, nil
		if old != nil && old.Bounds() != bounds {
			d.spare = nil
		}
		// When a full picture releases its pinned seed, keep that
		// allocation available through the next delta. At that point
		// the just-retired canvas may itself be the new pinned seed.
		// Retain at most three distinct buffers: current, anchor,
		// and one candidate (or two candidates if current is anchor).
		if d.anchor.Buffer != nil && (d.anchor.Buffer == dst || d.spare == d.anchor.Buffer || d.spare == nil) {
			oldAnchorCanvas, _ := oldAnchor.(*frame.Buffer)
			for _, b := range []*frame.Buffer{oldAnchorCanvas, olderSpare, olderReserve} {
				if b != nil && b != dst && b != d.spare && b != d.anchor.Buffer && b.Bounds() == bounds && b.Validate(maxPixels) == nil {
					d.reserve = b
					break
				}
			}
		}
		d.spareKnown = false
		d.spareDirty = d.spareDirty[:0]
		// Only retain a bounded small prior damage set. Large/full updates
		// use the existing complement sweep instead. The metadata is not
		// shared with the returned Frame's caller-visible Damage slice.
		if !full && old != nil && count <= 64 && area < int64(w)*int64(h)/2 {
			// Grow to exactly the needed count, never beyond the bound
			// via append's geometric over-allocation.
			if cap(d.spareDirty) < len(damage) {
				d.spareDirty = make([]image.Rectangle, len(damage))
			} else {
				d.spareDirty = d.spareDirty[:len(damage)]
			}
			copy(d.spareDirty, damage)
			d.spareKnown = true
		}
	}
	d.last = f
	return f, nil
}

func decodeFrameRect(dst *frame.Buffer, p frameRect) error {
	b := bytes.NewReader(p.data)
	var r io.Reader = b
	var zr io.ReadCloser
	if p.mode == frameZlib || p.mode == frameGradient || p.mode == frameBGR24Zlib {
		var err error
		zr, err = zlibpool.Acquire(b)
		if err != nil {
			return err
		}
		defer zr.Close()
		r = zr
	}
	if p.mode == frameGradient || p.mode == frameBGR24Zlib {
		in := make([]byte, p.r.Dx()*3)
		var prev []byte
		for y := p.r.Min.Y; y < p.r.Max.Y; y++ {
			if _, err := io.ReadFull(r, in); err != nil {
				return err
			}
			row := dst.Row(y, p.r.Min.X, p.r.Dx())
			if p.mode == frameBGR24Zlib {
				lossless.ExpandBGR24(row, in)
			} else {
				lossless.DecodeGradientRow(row, prev, in)
				prev = row
			}
		}
	} else {
		for y := p.r.Min.Y; y < p.r.Max.Y; y++ {
			if _, err := io.ReadFull(r, dst.Row(y, p.r.Min.X, p.r.Dx())); err != nil {
				return err
			}
		}
	}
	// Verify exact expansion, zlib checksum, and end of compressed input.
	var tail [1]byte
	if n, err := r.Read(tail[:]); n != 0 || err != io.EOF || b.Len() != 0 {
		return errors.New("rectangle has invalid compressed end or trailing bytes")
	}
	return nil
}
