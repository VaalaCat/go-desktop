package godesktopv1

import (
	"google.golang.org/protobuf/proto"
	"testing"
)

func TestExtensionMetadataRoundtrip(t *testing.T) {
	inputs := []proto.Message{
		&NativeVideoInfo{Codec: VideoCodec_VIDEO_CODEC_H265, Sequence: 1 << 60, Pts: -2, TimeScale: 90000, Width: 320, Height: 192, AccessUnitBytes: 316},
		&FileOfferInfo{Generation: 1 << 60, Files: []*FileEntryInfo{{Name: "中文.bin", Size: 1 << 34}}},
		&SemanticSnapshotInfo{Coordinates: SemanticCoordinates_SEMANTIC_COORDINATES_UIA_SCREEN, Root: "peer-token", Nodes: []*SemanticNodeInfo{{Ref: "peer-token", State: &SemanticState{Protected: true}, Bounds: &SemanticBounds{X: -100, Y: 1, Width: 400, Height: 300}}}},
		&VirtualOutputInfo{Id: "fixture", Enabled: true, CaptureDisplayId: "display-1"},
	}
	for _, in := range inputs {
		b, e := proto.Marshal(in)
		if e != nil {
			t.Fatal(e)
		}
		out := in.ProtoReflect().New().Interface()
		if e = proto.Unmarshal(b, out); e != nil || !proto.Equal(in, out) {
			t.Fatal(in, out, e)
		}
	}
}
