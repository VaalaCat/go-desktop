package rdp

import (
	"image"
	"testing"
	"time"
)

func TestGFXApproximateCopyRepairsDestinationWithoutChangingCapture(t *testing.T) {
	tainted := image.Rect(64, 64, 128, 128)
	c := &conn{gfxApprox: map[image.Rectangle]time.Time{tainted: time.Now()}}
	cur := &Frame{Width: 256, Height: 256, DirtyValid: true, Dirty: []image.Rectangle{image.Rect(0, 0, 1, 1)}}
	moves := []Move{{Src: image.Pt(72, 72), Dst: image.Rect(160, 160, 180, 180)}}
	got, allowed, skipped := c.safeGFXCopies(cur, moves)
	if !skipped || len(allowed) != 0 || got == cur || len(got.Dirty) != 2 || got.Dirty[1] != moves[0].Dst || len(cur.Dirty) != 1 {
		t.Fatal("approximate copy was not conservatively repaired")
	}
	c.commitGFXRegions([]image.Rectangle{tainted}, nil, time.Now())
	got, allowed, skipped = c.safeGFXCopies(cur, moves)
	if skipped || len(allowed) != 1 || got != cur {
		t.Fatal("exact source no longer reused")
	}
}
