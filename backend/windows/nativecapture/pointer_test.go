package nativecapture

import (
	"bytes"
	"context"
	"image"
	"testing"
)

func TestDXGIPointerNativeShapes(t *testing.T) {
	color, hot, e := decodePointerShape(pointerShapeInfo{Type: 2, Width: 2, Height: 1, Pitch: 12, HotX: 1}, []byte{1, 2, 3, 128, 4, 5, 6, 255, 9, 9, 9, 9})
	if e != nil || hot != image.Pt(1, 0) || !bytes.Equal(color.Pix, []byte{3, 2, 1, 128, 6, 5, 4, 255}) {
		t.Fatal(color, hot, e)
	}
	// AND mask=010; XOR mask=001 gives black, transparent, white.
	mono, _, e := decodePointerShape(pointerShapeInfo{Type: 1, Width: 3, Height: 2, Pitch: 1}, []byte{0x40, 0x20})
	if e != nil || !bytes.Equal(mono.Pix, []byte{0, 0, 0, 255, 0, 0, 0, 0, 255, 255, 255, 255}) {
		t.Fatal(mono, e)
	}
	if _, _, e = decodePointerShape(pointerShapeInfo{Type: 1, Width: 3, Height: 2, Pitch: 1}, []byte{0x40, 0x40}); e == nil {
		t.Fatal("accepted destination inversion")
	}
	if _, _, e = decodePointerShape(pointerShapeInfo{Type: 4, Width: 1, Height: 1, Pitch: 4}, []byte{1, 0, 0, 255}); e == nil {
		t.Fatal("accepted destination-dependent masked color")
	}
	if _, _, e = decodePointerShape(pointerShapeInfo{Type: 2, Width: 512, Height: 512, Pitch: 2048}, []byte{1}); e == nil {
		t.Fatal("accepted truncated buffer")
	}
}
func TestDXGIPointerMotionHasIndependentEpoch(t *testing.T) {
	p := newPointerStore()
	shape := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	p.update(true, image.Pt(-1, 7), true, true, shape, image.Pt(2, 3))
	first, ch, e := p.snapshot(context.Background())
	if e != nil || !first.Visible || first.Position != image.Pt(1, 10) || first.ShapeID != 1 {
		t.Fatal(first, e)
	}
	p.update(true, image.Pt(10, 20), true, false, nil, image.Point{})
	select {
	case <-ch:
	default:
		t.Fatal("no motion event")
	}
	second, ch, e := p.snapshot(context.Background())
	if e != nil || second.ShapeID != first.ShapeID || second.Shape != first.Shape || second.Position != image.Pt(12, 23) || first.Position != image.Pt(1, 10) {
		t.Fatal(second, e)
	}
	p.update(true, image.Pt(10, 20), false, false, nil, image.Point{})
	select {
	case <-ch:
	default:
		t.Fatal("no hide event")
	}
	third, ch, e := p.snapshot(context.Background())
	if e != nil || third.Visible || third.Shape != shape {
		t.Fatal(third, e)
	}
	p.close()
	select {
	case <-ch:
	default:
		t.Fatal("close did not wake")
	}
}
