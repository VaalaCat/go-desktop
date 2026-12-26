package main

import (
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
	native "github.com/VaalaCat/go-desktop/protocol/session"
)

func TestDesktopVisualSequence(t *testing.T) {
	exact := frame.Frame{Sequence: 9007199254740993}
	raster := native.RasterUpdate{Sequence: 9007199254740995, Rects: []native.RasterRect{{Codec: native.RasterJPEG}, {Codec: native.RasterPNG}}}
	video := native.VideoPacket{Sequence: 9007199254740997}
	for _, tt := range []struct {
		name     string
		update   native.VisualUpdate
		sequence string
	}{
		{"lossless", native.VisualUpdate{Mode: native.VisualLossless, Frame: exact}, "9007199254740993"},
		{"raster", native.VisualUpdate{Mode: native.VisualRaster, Raster: raster}, "9007199254740995"},
		{"region", native.VisualUpdate{Mode: native.VisualRegion, Frame: exact, Video: video}, "9007199254740993"},
		{"video", native.VisualUpdate{Mode: native.VisualVideo, Video: video}, "9007199254740997"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := desktopVisual(tt.update)["sequence"]; got != tt.sequence {
				t.Fatalf("sequence = %v, want %q", got, tt.sequence)
			}
		})
	}
}
