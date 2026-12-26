package video

import (
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/media"
)

func TestValidateBitrateMatchesEncoderConfig(t *testing.T) {
	for _, n := range []int{-1, 1, 999, 1000, 4000000, 100000000, 100000001} {
		_, err := (EncoderConfig{Codec: media.H264, Size: image.Pt(320, 240), Bitrate: n}).Normalize()
		if (err == nil) != (ValidateBitrate(n) == nil) {
			t.Fatal("mismatched limits at", n)
		}
	}
	// A zero configuration means the default initial budget; a live change
	// may never ambiguously restore an unknown backend's default.
	if ValidateBitrate(0) == nil {
		t.Fatal("accepted zero runtime bitrate")
	}
}
