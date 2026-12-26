package mfwire

import (
	"math"
	"testing"
)

func TestRelativeClockPreservesEpochAndDTS(t *testing.T) {
	c := RelativeClock{Origin: 3000, Scale: 90000}
	for _, p := range []int64{0, 3000, 6000, 9001, 14999} {
		h, e := c.ToMF(p)
		if e != nil {
			t.Fatal(e)
		}
		if p == 3000 && h != 0 {
			t.Fatal(h)
		}
		v, e := c.FromMF(h)
		if e != nil || v != p {
			t.Fatal(v, e, p)
		}
	}
	if _, e := (RelativeClock{Origin: math.MinInt64, Scale: TimeScale}).ToMF(math.MaxInt64); e == nil {
		t.Fatal("overflow")
	}
	if _, e := (RelativeClock{Origin: math.MaxInt64, Scale: TimeScale}).FromMF(1); e == nil {
		t.Fatal("overflow")
	}
}
func TestPictureClockStrictCorrelation(t *testing.T) {
	var c PictureClock
	for _, x := range []clockPicture{{0, 3000}, {333333, 6000}, {666667, 9000}} {
		if e := c.Accept(x.mf, x.pts); e != nil {
			t.Fatal(e)
		}
	}
	// Can decode/release reordered inputs, preserving original timestamps.
	for _, x := range []clockPicture{{333334, 6000}, {0, 3000}, {666667, 9000}} {
		v, e := c.Match(x.mf)
		if e != nil || v != x.pts {
			t.Fatal(v, e)
		}
	}
	if _, e := c.Match(0); e == nil {
		t.Fatal("stale duplicate")
	}
}
func TestPictureClockBoundAndAmbiguity(t *testing.T) {
	var c PictureClock
	_ = c.Accept(10, 1)
	_ = c.Accept(12, 2)
	if _, e := c.Match(11); e == nil {
		t.Fatal("ambiguous timestamp")
	}
	for !c.Full() {
		_ = c.Accept(int64(c.Len()+100), 5)
	}
	if e := c.Accept(999, 9); e == nil {
		t.Fatal("unbounded queue")
	}
}
