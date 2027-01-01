package h264

import (
	"bytes"
	"testing"
)

func TestSPSDecodeOrder(t *testing.T) {
	for _, tc := range []struct {
		name             string
		poc              uint32
		vui, restriction bool
		reorder          uint32
		unchanged        bool
	}{
		{"no VUI", 0, false, false, 0, false},
		{"unrestricted VUI", 0, true, false, 0, false},
		{"existing reorder buffer", 0, true, true, 2, false},
		{"already restricted", 0, true, true, 0, true},
		{"POC type two", 2, false, false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := SPS{ProfileIDC: 66, LevelIDC: 31, Log2MaxFrameNum: 4, PicOrderCntType: tc.poc, Log2MaxPicOrderCntLsb: 4, MaxNumRefFrames: 2, PicWidthInMbs: 20, PicHeightInMapUnits: 15, FrameMbsOnly: true, VUIPresent: tc.vui}
			s.VUI = VUI{TimingInfoPresent: true, NumUnitsInTick: 1001, TimeScale: 60000, VideoSignalTypePresent: true, VideoFullRange: true, BitstreamRestriction: tc.restriction, MaxNumReorderFrames: tc.reorder, MaxDecFrameBuffering: 4}
			before := WriteSPS(&s)
			original := bytes.Clone(before)
			after, err := SPSDecodeOrder(before)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, original) || bytes.Equal(before, after) != tc.unchanged {
				t.Fatalf("unexpected SPS change: %x -> %x", before, after)
			}
			updated, err := ParseSPS(after)
			if err != nil {
				t.Fatal(err)
			}
			if updated.Width() != s.Width() || updated.Height() != s.Height() || updated.PicOrderCntType != s.PicOrderCntType || tc.vui && (!updated.VUI.VideoFullRange || updated.VUI.TimeScale != s.VUI.TimeScale) {
				t.Fatalf("changed SPS metadata: %+v", updated)
			}
			if !tc.unchanged && (!updated.VUI.BitstreamRestriction || updated.VUI.MaxNumReorderFrames != 0 || updated.VUI.MaxDecFrameBuffering != s.MaxNumRefFrames) {
				t.Fatalf("unexpected restrictions: %+v", updated.VUI)
			}
		})
	}
}
