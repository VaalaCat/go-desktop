package session

import (
	"bytes"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestMotionMaskSessionAndRollback(t *testing.T) {
	old := predictiveRandom(320, 240, 42)
	cur := old.Clone()
	offset := image.Pt(-5, -7)
	a, b, r := image.Rect(16, 16, 88, 80), image.Rect(96, 16, 168, 80), image.Rect(16, 96, 208, 208)
	areas := []image.Rectangle{a, b, r}
	for _, q := range areas {
		predictiveCopy(cur, old, q, q.Min.Add(offset))
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		line := cur.Row(y, r.Min.X, r.Dx())
		for x := 0; x < r.Dx(); x++ {
			if (x+y)%3 == 0 {
				line[x*4] = byte(y)
				line[x*4+1] = byte(x)
			}
		}
	}
	p := frame.PixelFrame{Buffer: old, Sequence: 1}
	f := frame.PixelFrame{Buffer: cur, Sequence: 3, DamageBase: 1, Damage: areas}
	e := FrameEncoder{EnableCopy: true, EnableSparse: true, EnableGradient: true}
	first, err := e.Encode(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	packet, err := e.encodePrepared(f, p, []frame.CopyRegion{{Destination: a, Source: a.Min.Add(offset)}, {Destination: b, Source: b.Min.Add(offset)}}, []image.Rectangle{r})
	if err != nil {
		t.Fatal(err)
	}
	h, parts := testWireParts(packet)
	i := -1
	for j, part := range parts {
		if part.mode == frameMotionMask {
			i = j
			break
		}
	}
	if i < 0 {
		t.Fatal("expected motion mask", rectModes(packet), len(packet))
	}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableCopy: true, EnableSparse: true, EnableGradient: true})
	fa, err := d.Apply(first)
	if err != nil {
		t.Fatal(err)
	}
	bad := append([]frameRect(nil), parts...)
	bad[i].data = bytes.Clone(bad[i].data)
	bad[i].data[len(bad[i].data)-1] ^= 255
	if _, err = d.Apply(testWireBuild(h, bad)); err == nil || !bytes.Equal(fa.Buffer.Pix, old.Pix) {
		t.Fatal("corrupt repair changed frame", err)
	}
	out, err := d.Apply(packet)
	if err != nil || !bytes.Equal(out.Buffer.Pix, cur.Pix) {
		t.Fatal("exact motion mask", err)
	}
	disabled := FrameDecoder{EnableCopy: true, EnableGradient: true}
	if _, err = disabled.Apply(first); err != nil {
		t.Fatal(err)
	}
	if _, err = disabled.Apply(packet); err == nil {
		t.Fatal("unnegotiated sparse repair")
	}
}

// A window restoration can correlate well with the previous canvas while
// being entirely present in the retained seed. The inexpensive exact
// anchor reference is better than even a very compact motion mask.
func TestMotionMaskDoesNotHideExactAnchor(t *testing.T) {
	seed, _ := frame.New(320, 240, 0)
	for y := 0; y < seed.Height; y++ {
		for x := 0; x < seed.Width; x++ {
			c := byte(40)
			if (x/9+y/7)%3 == 0 {
				c = 70
			}
			copy(seed.Row(y, x, 1), []byte{c, c, c, 255})
		}
	}
	prev := seed.Clone()
	r := image.Rect(16, 96, 208, 208)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if (x+y)%4 == 0 {
				prev.Row(y, x, 1)[0] ^= 31
			}
		}
	}
	cur := prev.Clone()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		copy(cur.Row(y, r.Min.X, r.Dx()), seed.Row(y, r.Min.X, r.Dx()))
	}
	off := image.Pt(-5, -7)
	a, b := image.Rect(16, 16, 88, 80), image.Rect(96, 16, 168, 80)
	predictiveCopy(cur, prev, a, a.Min.Add(off))
	predictiveCopy(cur, prev, b, b.Min.Add(off))
	p := frame.PixelFrame{Buffer: prev, Sequence: 2}
	f := frame.PixelFrame{Buffer: cur, Sequence: 3, DamageBase: 2, Damage: []image.Rectangle{a, b, r}}
	enc := FrameEncoder{EnableCopy: true, EnableSparse: true, EnableGradient: true, EnableAnchorSpans: true}
	key := frame.PixelFrame{Buffer: seed, Sequence: 1}
	first, err := enc.Encode(key, 0)
	if err != nil {
		t.Fatal(err)
	}
	enc.commitAnchor(key, first)
	packet, err := enc.encodePrepared(f, p, []frame.CopyRegion{{Destination: a, Source: a.Min.Add(off)}, {Destination: b, Source: b.Min.Add(off)}}, []image.Rectangle{r})
	if err != nil {
		t.Fatal(err)
	}
	_, parts := testWireParts(packet)
	for _, part := range parts {
		if part.r == r {
			if part.mode != frameAnchor {
				t.Fatal("exact seed hidden by a mask", part.mode, len(part.data))
			}
			return
		}
	}
	t.Fatal("missing repair")
}

func TestMotionSelectorsSessionExact(t *testing.T) {
	old := predictiveRandom(320, 240, 79)
	cur := old.Clone()
	first, second := image.Pt(-5, -7), image.Pt(13, 9)
	a, b, r := image.Rect(16, 16, 88, 80), image.Rect(96, 16, 168, 80), image.Rect(16, 96, 208, 208)
	predictiveCopy(cur, old, a, a.Min.Add(first))
	predictiveCopy(cur, old, b, b.Min.Add(second))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			k := (x + y) % 10
			if k == 9 {
				cur.Row(y, x, 1)[0] ^= 8
				continue
			}
			v := first
			if k >= 5 {
				v = second
			}
			copy(cur.Row(y, x, 1), old.Row(y+v.Y, x+v.X, 1))
		}
	}
	p := frame.PixelFrame{Buffer: old, Sequence: 1}
	f := frame.PixelFrame{Buffer: cur, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{a, b, r}}
	e := FrameEncoder{EnableCopy: true, EnableSparse: true, EnableGradient: true}
	firstPacket, err := e.Encode(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	e.commitAnchor(p, firstPacket)
	packet, err := e.encodePrepared(f, p, []frame.CopyRegion{{Destination: a, Source: a.Min.Add(first)}, {Destination: b, Source: b.Min.Add(second)}}, []image.Rectangle{r})
	if err != nil {
		t.Fatal(err)
	}
	if rectModes(packet)[frameMotionSelectors] == 0 {
		t.Fatal("selector plan not selected", rectModes(packet))
	}
	if packet[1]&frameReleaseAnchorFlag == 0 {
		t.Fatal("broad dual-motion update did not retire redundant seed")
	}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableCopy: true, EnableSparse: true, EnableGradient: true, EnableAnchor: true})
	seedHeader, seedParts := testWireParts(firstPacket)
	seedHeader.flags |= frameReleaseAnchorFlag
	if _, err := d.Apply(testWireBuild(seedHeader, seedParts)); err == nil {
		t.Fatal("accepted an anchor release on a full picture")
	}
	fa, err := d.Apply(firstPacket)
	if err != nil {
		t.Fatal(err)
	}
	head, parts := testWireParts(packet)
	for i, part := range parts {
		if part.mode == frameMotionSelectors {
			parts[i].data = bytes.Clone(part.data)
			parts[i].data[len(parts[i].data)-1] ^= 255
			break
		}
	}
	if _, err = d.Apply(testWireBuild(head, parts)); err == nil || !bytes.Equal(fa.Buffer.Pix, old.Pix) || d.decoder.anchor.Sequence != 1 {
		t.Fatal("selector failure committed", err)
	}
	got, err := d.Apply(packet)
	if err != nil || !bytes.Equal(got.Buffer.Pix, cur.Pix) || d.decoder.anchor.Buffer != nil {
		t.Fatal("selector roundtrip", err)
	}
	e.commitAnchor(f, packet)
	if e.anchor.Buffer != nil || e.anchorSpans != nil {
		t.Fatal("encoder did not retire redundant seed")
	}
	if d.decoder.spare != fa.Buffer {
		t.Fatal("retired canvas was not made reusable")
	}
}
