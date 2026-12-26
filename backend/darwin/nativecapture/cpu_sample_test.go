package nativecapture

import (
	"bytes"
	"errors"
	"image"
	"testing"
)

func TestCPUCopyReleasesAndSeparatesMappedBytes(t *testing.T) {
	// Two 2px rows padded to 12 bytes. The release deliberately overwrites
	// native memory so retaining any mapped alias would show immediately.
	native := []byte{1, 2, 3, 4, 5, 6, 7, 8, 90, 91, 92, 93, 9, 10, 11, 12, 13, 14, 15, 16, 94, 95, 96, 97}
	held := false
	owned, e := copyMappedBGRA(image.Pt(2, 2), func() (mappedBGRA, error) {
		held = true
		return mappedBGRA{bytes: native, stride: 12, release: func() error {
			held = false
			clear(native)
			return nil
		}}, nil
	})
	if e != nil || held {
		t.Fatalf("copy returned with borrowed mapping held: %v", e)
	}
	if !bytes.Equal(owned, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}) {
		t.Fatalf("owned image aliased retired source: %v", owned)
	}
}
func TestCPUCopyInvalidMappingStillReleases(t *testing.T) {
	released := 0
	_, e := copyMappedBGRA(image.Pt(2, 2), func() (mappedBGRA, error) {
		return mappedBGRA{bytes: []byte{1, 2, 3, 4}, stride: 4, release: func() error { released++; return nil }}, nil
	})
	if e == nil || released != 1 {
		t.Fatalf("invalid layout failed to release: err=%v releases=%d", e, released)
	}
}
func TestCPUCopyUnlockFailureIsNotPublished(t *testing.T) {
	unlockErr := errors.New("unlock failed")
	p, e := copyMappedBGRA(image.Pt(1, 1), func() (mappedBGRA, error) {
		return mappedBGRA{bytes: []byte{1, 2, 3, 4}, stride: 4, release: func() error { return unlockErr }}, nil
	})
	if p != nil || !errors.Is(e, unlockErr) {
		t.Fatalf("published after unlock failed: %v %v", p, e)
	}
}
