package frame

import "image"

const (
	maxDamageSpans = 16
	maxDamageRects = 256
)

// DamageSpan records a conservative immutable damage set between two sequence
// numbers of the same source, dimensions and generation. It contains metadata,
// never prior pixel buffers.
type DamageSpan struct {
	Base, Sequence uint64
	Rects          []image.Rectangle
}

// ExtendDamageTrail appends a transition to an immutable bounded history.
// Unknown damage (nil), a non-monotonic sequence, or an oversized transition
// breaks the history. Prior Rects must already be immutable. New rectangles are
// copied so a later caller mutation cannot invalidate previous snapshots.
func ExtendDamageTrail(prior []DamageSpan, base, sequence uint64, rects []image.Rectangle) []DamageSpan {
	if rects == nil || sequence <= base || len(rects) > maxDamageRects {
		return nil
	}
	first := len(prior)
	total := len(rects)
	nextBase := base
	for i := len(prior) - 1; i >= 0 && len(prior)-i < maxDamageSpans; i-- {
		v := prior[i]
		if v.Sequence != nextBase || v.Base >= v.Sequence || v.Rects == nil || len(v.Rects) > maxDamageRects-total {
			break
		}
		total += len(v.Rects)
		first = i
		nextBase = v.Base
	}
	out := make([]DamageSpan, 0, len(prior)-first+1)
	out = append(out, prior[first:]...)
	return append(out, DamageSpan{Base: base, Sequence: sequence, Rects: append([]image.Rectangle{}, rects...)})
}

// DamageSince returns conservative damage from a specific earlier sequence.
// Exact source-relative baseline is mandatory. Unknown/expired history
// returns false, requiring the reader to compare the whole requested region.
// The result is read-only and must not be changed by the caller.
func (f PixelFrame) DamageSince(after uint64) ([]image.Rectangle, bool) {
	if after >= f.Sequence {
		return nil, false
	}
	if f.Damage != nil && f.DamageBase == after {
		return f.Damage, true
	}
	if len(f.DamageTrail) > maxDamageSpans {
		return nil, false
	}
	var result []image.Rectangle
	expect := after
	for _, v := range f.DamageTrail {
		if result == nil && v.Base != expect {
			continue
		}
		if v.Base != expect || v.Sequence <= v.Base || v.Sequence > f.Sequence || v.Rects == nil || len(v.Rects) > maxDamageRects-len(result) {
			return nil, false
		}
		if result == nil {
			result = []image.Rectangle{}
		}
		result = append(result, v.Rects...)
		expect = v.Sequence
		if expect == f.Sequence {
			return result, true
		}
	}
	return nil, false
}
