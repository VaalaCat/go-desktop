package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func anchorModeIndex(payload []byte) (int, bool) {
	_, parts := testWireParts(payload)
	for i, p := range parts {
		if p.mode == frameAnchor {
			return i, true
		}
	}
	return 0, false
}

func TestAnchorCopySequenceAndBorrowedRollback(t *testing.T) {
	const w, h = 384, 256
	a, _ := frame.New(w, h, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := a.Row(y, x, 1)
			p[0] = byte(x*x + y)
			p[1] = byte(x*y + 55)
			p[2] = byte(y*7 + x*11)
			p[3] = 255
		}
	}
	r := image.Rect(0, 0, 128, 128)
	movedDest := image.Rect(128, 0, 256, 128)
	b := a.Clone()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			copy(b.Row(y, x, 1), []byte{20, 140, 220, 255})
		}
	}
	c := a.Clone()
	for y := movedDest.Min.Y; y < movedDest.Max.Y; y++ {
		copy(c.Row(y, movedDest.Min.X, movedDest.Dx()), b.Row(y, r.Min.X, r.Dx()))
	}
	fa := frame.PixelFrame{Buffer: a, Sequence: 1, Generation: 1}
	fb := frame.PixelFrame{Buffer: b, Sequence: 2, Generation: 1, DamageBase: 1, Damage: []image.Rectangle{r}}
	fc := frame.PixelFrame{Buffer: c, Sequence: 3, Generation: 1, DamageBase: 2, Damage: []image.Rectangle{r, movedDest}}
	enc := FrameEncoder{EnableCopy: true, EnableFill: true, EnableGradient: true}
	dec := FrameDecoder{EnableCopy: true, EnableFill: true, EnableGradient: true, EnableAnchor: true, borrowed: true}
	old := FrameDecoder{EnableCopy: true, EnableFill: true, EnableGradient: true}
	full, e := enc.Encode(fa, 0)
	if e != nil {
		t.Fatal(e)
	}
	enc.commitAnchor(fa, full)
	applyFrameFixture(t, &dec, full, a, 1)
	applyFrameFixture(t, &old, full, a, 1)
	delta, e := enc.EncodeAgainst(fb, fa)
	if e != nil {
		t.Fatal(e)
	}
	enc.commitAnchor(fb, delta)
	applyFrameFixture(t, &dec, delta, b, 2)
	applyFrameFixture(t, &old, delta, b, 2)
	packet, e := enc.encodePrepared(fc, fb, []frame.CopyRegion{{Destination: movedDest, Source: r.Min}}, []image.Rectangle{r})
	if e != nil {
		t.Fatal(e)
	}
	pos, ok := anchorModeIndex(packet)
	if !ok {
		t.Fatal("no exact anchor", len(packet))
	}
	if _, e = old.Apply(packet); e == nil {
		t.Fatal("old unnegotiated mode accepted")
	}
	hdr, parts := testWireParts(packet)
	data := parts[pos].data
	_, _ = takeVar(&data, ^uint64(0))
	parts[pos].data = append(binary.AppendUvarint(nil, 99), data...)
	broken := testWireBuild(hdr, parts)
	if _, e = dec.Apply(broken); e == nil {
		t.Fatal("wrong anchor sequence accepted")
	}
	if dec.last.Sequence != 2 || !bytes.Equal(dec.last.Buffer.Pix, b.Pix) || !bytes.Equal(dec.anchor.Materialize().Buffer.Pix, a.Pix) {
		t.Fatal("corruption mutated exact reference")
	}
	applyFrameFixture(t, &dec, packet, c, 3)
	if !bytes.Equal(dec.anchor.Materialize().Buffer.Pix, a.Pix) {
		t.Fatal("borrowed reuse overwrote retained anchor")
	}
	// A full frame replaces reference only after the entire exact decode.
	final, _ := enc.Encode(frame.PixelFrame{Buffer: b, Sequence: 4, Generation: 2}, 0)
	bad := bytes.Clone(final)
	bad[len(bad)-1] ^= 1
	if _, e = dec.Apply(bad); e == nil || dec.anchor.Sequence != 1 {
		t.Fatal("failed full changed anchor")
	}
	applyFrameFixture(t, &dec, final, b, 4)
	if dec.anchor.Sequence != 4 {
		t.Fatal("full repair did not reset anchor")
	}
}

type epochSource struct{ f frame.PixelFrame }

func (s *epochSource) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	return s.f.Materialize(), nil, nil
}
func (s *epochSource) PixelSnapshot(context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return s.f, nil, nil
}

func TestAnchorServerResetOnGeneration(t *testing.T) {
	a, _ := frame.New(256, 128, 0)
	src := &epochSource{f: frame.PixelFrame{Buffer: a, Sequence: 1, Generation: 1}}
	srv := NewServer(src, ServerConfig{TrustedStream: true})
	enc := FrameEncoder{EnableFill: true, EnableCopy: true}
	var baseline frame.PixelFrame
	n := normalized(FeatureFrames|FeatureFrameAnchor|FeatureFrameCopy|FeatureFrameFill, 0, 0)
	get := func() ([]byte, error) {
		return srv.nextFrame(context.Background(), &enc, &baseline, n)
	}
	p, e := get()
	if e != nil || p[1]&frameFullFlag == 0 || enc.anchor.Sequence != 1 {
		t.Fatal(e)
	}
	// Server has a distinct source generation even though dimensions and
	// pixels were identical. Explicit old-generation references reset.
	src.f = frame.PixelFrame{Buffer: a, Sequence: 2, Generation: 2, DamageBase: 1, Damage: []image.Rectangle{}}
	p, e = get()
	if e != nil || p[1]&frameFullFlag == 0 || enc.anchor.Sequence != 2 {
		t.Fatal(e, enc.anchor.Sequence)
	}
}

func TestAnchorSparseRepairKeepsOriginalGeometry(t *testing.T) {
	const w, h = 384, 256
	a, _ := frame.New(w, h, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := a.Row(y, x, 1)
			p[0] = byte(x*x + y)
			p[1] = byte(x*y + 55)
			p[2] = byte(y*7 + x*11)
			p[3] = 255
		}
	}
	r := image.Rect(0, 0, 128, 128)
	moved := image.Rect(128, 0, 256, 128)
	b := a.Clone()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			copy(b.Row(y, x, 1), []byte{20, 140, 220, 255})
		}
	}
	c := a.Clone()
	c.Row(5, 6, 1)[0] ^= 77
	for y := moved.Min.Y; y < moved.Max.Y; y++ {
		copy(c.Row(y, moved.Min.X, moved.Dx()), b.Row(y, r.Min.X, r.Dx()))
	}
	fa := frame.PixelFrame{Buffer: a, Sequence: 1}
	fb := frame.PixelFrame{Buffer: b, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{r}}
	fc := frame.PixelFrame{Buffer: c, Sequence: 3, DamageBase: 2, Damage: []image.Rectangle{r, moved}}
	enc := FrameEncoder{EnableCopy: true, EnableFill: true, EnableGradient: true, EnableSparse: true}
	dec := FrameDecoder{EnableCopy: true, EnableFill: true, EnableGradient: true, EnableSparse: true, EnableAnchor: true}
	full, _ := enc.Encode(fa, 0)
	enc.commitAnchor(fa, full)
	applyFrameFixture(t, &dec, full, a, 1)
	delta, _ := enc.EncodeAgainst(fb, fa)
	applyFrameFixture(t, &dec, delta, b, 2)
	packet, e := enc.encodePrepared(fc, fb, []frame.CopyRegion{{Destination: moved, Source: r.Min}}, []image.Rectangle{r})
	if e != nil {
		t.Fatal(e)
	}
	pos, ok := anchorModeIndex(packet)
	if !ok || len(testWireRect(packet, pos).data) <= 3 {
		t.Fatal("expected sparse patch", len(packet))
	}
	if testWireCount(packet) != 2 {
		t.Fatal("fragmented repair")
	}
	hdr, parts := testWireParts(packet)
	data := parts[pos].data
	seq, _ := takeVar(&data, ^uint64(0))
	_, patch, _ := readMoveCoordinates(data, parts[pos].r)
	parts[pos].data = append(appendAnchorReference(nil, seq, parts[pos].r, parts[pos].r.Min.Add(image.Pt(1, 0))), patch...)
	broken := testWireBuild(hdr, parts)
	if _, e = dec.Apply(broken); e == nil || dec.last.Sequence != 2 {
		t.Fatal("wrong sparse anchor coords accepted")
	}
	applyFrameFixture(t, &dec, packet, c, 3)
}

func TestDenseReplacementRetiresOptionalSeed(t *testing.T) {
	a := frameCodecFixture(t, 128, 128, 611)
	b := frameCodecFixture(t, 128, 128, 612)
	r := image.Rect(0, 0, 128, 100)
	// Damage is an exact conservative rectangle: all other pixels are old.
	for y := r.Max.Y; y < a.Height; y++ {
		copy(b.Row(y, 0, a.Width), a.Row(y, 0, a.Width))
	}
	e := FrameEncoder{}
	p := frame.PixelFrame{Buffer: a, Sequence: 1}
	full := encodeFrameFixture(t, e, p, 0)
	e.commitAnchor(p, full)
	f := frame.PixelFrame{Buffer: b, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{r}}
	delta, err := e.EncodeAgainst(f, p)
	if err != nil || delta[1]&frameFullFlag != 0 || delta[1]&frameReleaseAnchorFlag == 0 {
		t.Fatal("dense independent update did not release optional seed", err)
	}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableAnchor: true})
	first, err := d.Apply(full)
	if err != nil {
		t.Fatal(err)
	}
	next, err := d.Apply(delta)
	if err != nil || !bytes.Equal(next.Buffer.Pix, b.Pix) || d.decoder.anchor.Buffer != nil || d.decoder.spare != first.Buffer {
		t.Fatal("dense seed retirement failed", err)
	}
	e.commitAnchor(f, delta)
	if e.anchor.Buffer != nil {
		t.Fatal("sender retained obsolete seed")
	}
}

func TestCompactAnchorBorrowedCanvasAndRollback(t *testing.T) {
	a, _ := frame.New(1024, 320, 0)
	for y := 0; y < a.Height; y++ {
		for x := 0; x < a.Width; x++ {
			p := a.Row(y, x, 1)
			p[0], p[1], p[2], p[3] = byte(x+x/7+y/4), byte(x*7+y/4), byte(x/4+y/4*5), 255
		}
	}
	r := image.Rect(15, 22, 51, 58)
	b := frameCodecPatch(a, r, 27)
	enc := FrameEncoder{EnableFill: true, EnableCopy: true, EnableGradient: true}
	p := frame.PixelFrame{Buffer: a, Sequence: 1}
	full := encodeFrameFixture(t, enc, p, 0)
	enc.commitAnchor(p, full)
	if enc.anchor.Buffer != a {
		t.Fatal("initial seed should defer compaction")
	}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableFill: true, EnableCopy: true, EnableGradient: true, EnableAnchor: true})
	first, err := d.Apply(full)
	if err != nil || d.decoder.anchor.Buffer != first.Buffer {
		t.Fatal("initial seed compaction was not deferred", err)
	}
	f := frame.PixelFrame{Buffer: b, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{r}}
	delta, err := enc.EncodeAgainst(f, p)
	if err != nil {
		t.Fatal(err)
	}
	badHeader, _ := testWireParts(delta)
	badFirst := testWireBuild(badHeader, []frameRect{{r: r, mode: frameZlib, data: []byte{1, 2, 3}}})
	if _, err = d.Apply(badFirst); err == nil || d.decoder.anchor.Buffer != first.Buffer || d.decoder.anchorTried || !bytes.Equal(first.Buffer.Pix, a.Pix) {
		t.Fatal("failed first delta committed provisional compaction", err)
	}
	next, err := d.Apply(delta)
	if err != nil || next.Buffer != first.Buffer || !bytes.Equal(next.Buffer.Pix, b.Pix) || d.decoder.anchor.Buffer == first.Buffer {
		t.Fatal("did not compact the retained seed after the first successful delta", err)
	}
	enc.commitAnchor(f, delta)
	if enc.anchor.Buffer == a {
		t.Fatal("sender retained full seed after successful delta")
	}
	if !bytes.Equal(d.decoder.anchor.Materialize().Buffer.Pix, a.Pix) {
		t.Fatal("seed mutated by borrowed display")
	}
	// Seed copies must still use the old compact reference after display mutation.
	hdr := exactFrameHeader{width: a.Width, height: a.Height, sequence: 3, base: 2}
	parts := []frameRect{{r: r, mode: frameAnchor, data: appendAnchorReference(nil, 1, r, r.Min)}}
	bad := []frameRect{{r: r, mode: frameAnchor, data: appendAnchorReference(nil, 99, r, r.Min)}}
	if _, err = d.Apply(testWireBuild(hdr, bad)); err == nil || !bytes.Equal(next.Buffer.Pix, b.Pix) {
		t.Fatal("invalid seed ref mutated display", err)
	}
	restored, err := d.Apply(testWireBuild(hdr, parts))
	if err != nil || restored.Buffer != next.Buffer || !bytes.Equal(restored.Buffer.Pix, a.Pix) {
		t.Fatal("exact anchor restore", err)
	}
}

func TestIdleSeedDoesNotAllocateCompactCopy(t *testing.T) {
	a, _ := frame.New(1024, 320, 0)
	enc := FrameEncoder{EnableFill: true}
	f := frame.PixelFrame{Buffer: a, Sequence: 1}
	full := encodeFrameFixture(t, enc, f, 0)
	enc.commitAnchor(f, full)
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableAnchor: true, EnableFill: true})
	first, err := d.Apply(full)
	if err != nil {
		t.Fatal(err)
	}
	idle := frame.PixelFrame{Buffer: a, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{}}
	packet := encodeFrameFixture(t, enc, idle, 1)
	enc.commitAnchor(idle, packet)
	next, err := d.Apply(packet)
	if err != nil || next.Buffer != first.Buffer || enc.anchor.Buffer != a || enc.anchorTried || d.decoder.anchorTried || d.decoder.anchor.Buffer != first.Buffer {
		t.Fatal("idle frame allocated a second retained seed", err)
	}
}
