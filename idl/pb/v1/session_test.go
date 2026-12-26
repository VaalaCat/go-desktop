package godesktopv1

import (
	"google.golang.org/protobuf/proto"
	"testing"
)

func TestGeneratedTypes(t *testing.T) {
	x := &InputEvent{Kind: InputKind_INPUT_KIND_KEY, Event: &InputEvent_Key{Key: &KeyEvent{Keysym: 97, Down: true}}}
	b, e := proto.Marshal(x)
	if e != nil {
		t.Fatal(e)
	}
	y := new(InputEvent)
	if e = proto.Unmarshal(b, y); e != nil || !proto.Equal(x, y) {
		t.Fatal(y, e)
	}
}

func TestIndependentMetadataTypes(t *testing.T) {
	orig := &CursorInfo{Width: 12, Height: 9, StrideBytes: 48, X: -1, Y: 120, HotspotX: 2, HotspotY: 3, Visible: true, ShapeId: 7}
	raw, err := proto.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	var decoded CursorInfo
	if err = proto.Unmarshal(raw, &decoded); err != nil || !proto.Equal(orig, &decoded) {
		t.Fatal(err, &decoded)
	}
	clip := &ClipboardSnapshot{Sequence: 2, Content: &ClipboardContent{Text: "中文"}}
	raw, err = proto.Marshal(clip)
	if err != nil {
		t.Fatal(err)
	}
	var value ClipboardSnapshot
	if err = proto.Unmarshal(raw, &value); err != nil || !proto.Equal(clip, &value) {
		t.Fatal(err, &value)
	}
}
