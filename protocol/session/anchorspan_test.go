package session

import (
	"bytes"
	"encoding/binary"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestAnchorSpanRectangleOptOutAndRollback(t *testing.T) {
	a := predictiveRandom(320, 240, 1749)
	p := a.Clone()
	novel := predictiveRandom(256, 9, 1750)
	repair := image.Rect(12, 80, 268, 89)
	predictiveCopy(p, novel, repair, image.Point{})
	c := p.Clone()
	predictiveCopy(c, a, image.Rect(12, 80, 128, 89), image.Pt(23, 7))
	predictiveCopy(c, a, image.Rect(128, 80, 268, 89), image.Pt(101, 43))
	moved := image.Rect(160, 120, 288, 184)
	src := image.Pt(5, 120)
	predictiveCopy(c, p, moved, src)
	fa := frame.PixelFrame{Buffer: a, Sequence: 1}
	fp := frame.PixelFrame{Buffer: p, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{repair}}
	fc := frame.PixelFrame{Buffer: c, Sequence: 3, DamageBase: 2, Damage: []image.Rectangle{repair, moved}}
	enc := predictiveEncoder()
	enc.EnableAnchorSpans = true
	dec := predictiveDecoder()
	dec.EnableAnchorSpans = true
	dec.borrowed = true
	old := predictiveDecoder()
	first, e := enc.Encode(fa, 0)
	if e != nil {
		t.Fatal(e)
	}
	enc.commitAnchor(fa, first)
	// This high-entropy synthetic anchor is deliberately ineligible
	// for automatic text indexing. Install a bounded test index to
	// exercise the exact mixed reference wire mode.
	enc.anchorSpans = lossless.NewAnchorSpanIndex(a)
	applyFrameFixture(t, &dec, first, a, 1)
	applyFrameFixture(t, &old, first, a, 1)
	prior, e := enc.EncodeAgainst(fp, fa)
	if e != nil {
		t.Fatal(e)
	}
	applyFrameFixture(t, &dec, prior, p, 2)
	applyFrameFixture(t, &old, prior, p, 2)
	packet, e := enc.encodePrepared(fc, fp, []frame.CopyRegion{{Destination: moved, Source: src}}, []image.Rectangle{repair})
	if e != nil {
		t.Fatal(e)
	}
	if rectModes(packet)[frameAnchorSpans] != 1 {
		t.Fatal("span mode not used", rectModes(packet))
	}
	if _, e = old.Apply(packet); e == nil || old.last.Sequence != 2 {
		t.Fatal("legacy peer accepted new mode")
	}
	hdr, parts := testWireParts(packet)
	if parts[1].mode != frameAnchorSpans {
		t.Fatal("wrong mode")
	}
	data := parts[1].data
	_, _ = takeVar(&data, ^uint64(0))
	parts[1].data = append(binary.AppendUvarint(nil, 999), data...)
	bad := testWireBuild(hdr, parts)
	if _, e = dec.Apply(bad); e == nil || dec.last.Sequence != 2 || !bytes.Equal(dec.last.Buffer.Pix, p.Pix) {
		t.Fatal("anchor mismatch corrupted baseline")
	}
	applyFrameFixture(t, &dec, packet, c, 3)
}
