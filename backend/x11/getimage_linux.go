//go:build linux && !android

package x11

import (
	"fmt"
	"github.com/jezek/xgb"
	"image"
)

// X11 reply length is in 4-byte units after the fixed 32-byte header.
// The generated XGB request/cookie is still used; no unchecked traffic.
func imagePayload(reply []byte, want int) ([]byte, error) {
	if want <= 0 || len(reply) < 32 || reply[0] != 1 || uint64(xgb.Get32(reply[4:8]))*4 != uint64(want) || len(reply)-32 != want {
		return nil, fmt.Errorf("x11: incompatible root image reply")
	}
	return reply[32:len(reply):len(reply)], nil
}

// XFixes supplies a normalized region. Avoid excessive per-request overhead
// and use a bounding capture for dense or very fragmented regions.
func chooseDamageReads(rects []image.Rectangle, bounds, union image.Rectangle, preferSHM bool) []image.Rectangle {
	if len(rects) < 2 || len(rects) > 12 {
		return nil
	}
	area := 0
	out := make([]image.Rectangle, 0, len(rects))
	for _, r := range rects {
		r = r.Intersect(bounds)
		if r.Empty() {
			continue
		}
		if r.Min.X > 32767 || r.Min.Y > 32767 {
			return nil
		}
		area += r.Dx() * r.Dy()
		out = append(out, r)
	}
	// Preserve the sparse policy for local MIT-SHM. For a TCP GetImage
	// path a large viewport plus a tiny marker may save hundreds of KiB
	// even if the viewport covers most of the bounding region. Pipelining
	// a few requests prevents this cost without N serialized round trips.
	total := union.Dx() * union.Dy()
	saved := total - area
	if len(out) > 1 && saved*4 >= 64<<10 && (area*2 < total || !preferSHM && len(out) <= 4 && saved*4 >= 256<<10 && saved*12 >= total) {
		return out
	}
	return nil
}
