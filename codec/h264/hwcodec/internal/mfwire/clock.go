package mfwire

import (
	"errors"
	"fmt"
	"math"
)

// RelativeClock preserves the caller's timeline while presenting the Media
// Foundation transform a zero-based stream epoch. Some H264 MFTs normalize
// their first picture to zero. Reset the epoch only with a new codec instance.
type RelativeClock struct {
	Origin int64
	Scale  int64
}

func subClock(a, b int64) (int64, error) {
	if b > 0 && a < math.MinInt64+b || b < 0 && a > math.MaxInt64+b {
		return 0, errors.New("hwcodec: relative clock overflow")
	}
	return a - b, nil
}
func addClock(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
		return 0, errors.New("hwcodec: absolute clock overflow")
	}
	return a + b, nil
}
func (c RelativeClock) ToMF(pts int64) (int64, error) {
	v, e := subClock(pts, c.Origin)
	if e != nil {
		return 0, e
	}
	return Rescale(v, c.Scale, TimeScale)
}
func (c RelativeClock) FromMF(hns int64) (int64, error) {
	v, e := Rescale(hns, TimeScale, c.Scale)
	if e != nil {
		return 0, e
	}
	return addClock(v, c.Origin)
}

// PictureClock correlates accepted inputs to actual output time. Bounded fixed
// storage avoids hot-path allocations and supports reordering. Repeated or
// unknown output timestamps fail; never blindly assign the newest input PTS.
const PendingPictures = 64

type clockPicture struct{ mf, pts int64 }
type PictureClock struct {
	entries [PendingPictures]clockPicture
	n       int
}

func (c *PictureClock) Full() bool { return c.n == len(c.entries) }
func (c *PictureClock) Len() int   { return c.n }
func (c *PictureClock) Accept(hns, pts int64) error {
	if c.Full() {
		return errors.New("hwcodec: picture clock full")
	}
	c.entries[c.n] = clockPicture{hns, pts}
	c.n++
	return nil
}
func (c *PictureClock) Match(hns int64) (int64, error) {
	i := -1
	for j := 0; j < c.n; j++ {
		if c.entries[j].mf == hns {
			i = j
			break
		}
	}
	if i < 0 {
		// Some MFTs round a 100ns tick differently. Only permit a unique
		// one-tick neighbor, never an arbitrary tolerance or FIFO guess.
		for j := 0; j < c.n; j++ {
			x := c.entries[j].mf
			if hns > math.MinInt64 && x == hns-1 || hns < math.MaxInt64 && x == hns+1 {
				if i >= 0 {
					return 0, fmt.Errorf("hwcodec: ambiguous MF output timestamp %d", hns)
				}
				i = j
			}
		}
	}
	if i < 0 {
		if c.n > 0 {
			return 0, fmt.Errorf("hwcodec: unmatched MF output timestamp %d; first pending %d (%d pending)", hns, c.entries[0].mf, c.n)
		}
		return 0, fmt.Errorf("hwcodec: unexpected MF output timestamp %d without pending picture", hns)
	}
	pts := c.entries[i].pts
	copy(c.entries[i:c.n-1], c.entries[i+1:c.n])
	c.n--
	return pts, nil
}
