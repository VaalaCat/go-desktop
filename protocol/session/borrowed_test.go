package session

import (
	"bytes"
	"fmt"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"testing"
)

func TestBorrowedDecoderDoubleBufferRollback(t *testing.T) {
	a, _ := frame.New(320, 180, 0)
	b := a.Clone()
	b.Pix[1] = 1
	c := b.Clone()
	c.Pix[9] = 2
	e := FrameEncoder{EnableSparse: true}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableSparse: true})
	one, _ := e.Encode(frame.PixelFrame{Buffer: a, Sequence: 1}, 0)
	two, _ := e.Encode(frame.PixelFrame{Buffer: b, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{image.Rect(0, 0, 1, 1)}}, 1)
	three, _ := e.Encode(frame.PixelFrame{Buffer: c, Sequence: 3, DamageBase: 2, Damage: []image.Rectangle{image.Rect(2, 0, 3, 1)}}, 2)
	fa, err := d.Apply(one)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := d.Apply(two)
	if err != nil || !bytes.Equal(fb.Buffer.Pix, b.Pix) {
		t.Fatal(err)
	}
	broken := bytes.Clone(three)
	broken[len(broken)-1] ^= 255
	if _, err = d.Apply(broken); err == nil || !bytes.Equal(fb.Buffer.Pix, b.Pix) {
		t.Fatal("failed packet changed committed image")
	}
	fc, err := d.Apply(three)
	if err != nil || fc.Buffer != fa.Buffer || !bytes.Equal(fc.Buffer.Pix, c.Pix) {
		t.Fatal("expected reuse of first candidate", err)
	}
}

// A well-formed packet can fail after a preceding rectangle wrote into
// the private candidate. The next retry must not trust the stale spare
// damage proof, even when that retry modifies an unrelated pixel.
func TestBorrowedSparseSpareSyncMalformedAndEmptyDelta(t *testing.T) {
	a, _ := frame.New(320, 180, 0)
	for i := range a.Pix {
		a.Pix[i] = byte(i * 7)
	}
	b := a.Clone()
	b.Row(0, 0, 1)[0] ^= 1
	c := b.Clone()
	c.Row(1, 0, 1)[0] ^= 3
	v := c.Clone()
	v.Row(2, 0, 1)[0] ^= 7
	e := FrameEncoder{}
	d := NewBorrowedFrameDecoder(FrameDecoder{})
	enc := func(buf *frame.Buffer, seq, base uint64, damage []image.Rectangle) []byte {
		p, err := e.Encode(frame.PixelFrame{Buffer: buf, Sequence: seq, DamageBase: base, Damage: damage}, base)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Use compressed rectangles so the decoder must use a private spare
	// rather than the bounded transactional staging path.
	firstDelta := enc(b, 2, 1, []image.Rectangle{image.Rect(0, 0, 128, 80)})
	secondDelta := enc(c, 3, 2, []image.Rectangle{image.Rect(0, 0, 128, 80)})
	if testWireMode(firstDelta, 0) != frameZlib || testWireMode(secondDelta, 0) != frameZlib {
		t.Fatal("expected compressed spare updates")
	}
	for _, p := range [][]byte{enc(a, 1, 0, nil), firstDelta, secondDelta} {
		if _, err := d.Apply(p); err != nil {
			t.Fatal(err)
		}
	}
	if !d.decoder.spareKnown {
		t.Fatal("expected private sync proof")
	}
	if _, err := d.Apply(enc(c, 4, 3, []image.Rectangle{})); err != nil || !d.decoder.spareKnown {
		t.Fatal("empty delta lost proof", err)
	}
	// First 1x1 raw is valid, second solid rectangle is compressed with zlib.
	corrupt := c.Clone()
	corrupt.Row(20, 20, 1)[0] ^= 1
	rr := image.Rect(64, 64, 160, 160)
	for y := rr.Min.Y; y < rr.Max.Y; y++ {
		for i := range corrupt.Row(y, rr.Min.X, rr.Dx()) {
			corrupt.Row(y, rr.Min.X, rr.Dx())[i] = 42
		}
	}
	p := enc(corrupt, 5, 4, []image.Rectangle{image.Rect(20, 20, 21, 21), rr})
	if testWireMode(p, 0) != frameRaw || testWireMode(p, 1) != frameZlib {
		t.Fatal("expected raw and zlib")
	}
	testWireRect(p, 1).data[0] = 0
	reFrameCRC(p)
	if _, err := d.Apply(p); err == nil || d.decoder.spareKnown || !bytes.Equal(d.decoder.last.Buffer.Pix, c.Pix) {
		t.Fatal("corruption committed or stale proof", err)
	}
	got, err := d.Apply(enc(v, 5, 4, []image.Rectangle{image.Rect(0, 2, 1, 3)}))
	if err != nil || !bytes.Equal(got.Buffer.Pix, v.Pix) {
		t.Fatal("retry lost or leaked pixels", err)
	}
}

// Same borrowed decoder with the prior full-copy path forced for comparison.
// The two paths receive identical packets and validate every marker.
func BenchmarkBorrowedPatchSpare1080p(b *testing.B) {
	for _, sync := range []bool{false, true} {
		b.Run(fmt.Sprintf("sync=%t", sync), func(b *testing.B) {
			a, _ := frame.New(1920, 1080, 0)
			e := FrameEncoder{EnableFill: true}
			full, err := e.Encode(frame.PixelFrame{Buffer: a, Sequence: 1}, 0)
			if err != nil {
				b.Fatal(err)
			}
			packets := make([][]byte, b.N)
			for i := 0; i < b.N; i++ {
				x, y := i%1920, (i/1920)%1080
				a.Row(y, x, 1)[0] = byte(i + 1)
				seq := uint64(i + 2)
				packets[i], err = e.Encode(frame.PixelFrame{Buffer: a, Sequence: seq, DamageBase: seq - 1, Damage: []image.Rectangle{image.Rect(x, y, x+1, y+1)}}, seq-1)
				if err != nil {
					b.Fatal(err)
				}
			}
			d := NewBorrowedFrameDecoder(FrameDecoder{EnableFill: true})
			if _, err = d.Apply(full); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i, p := range packets {
				if !sync {
					d.decoder.spareKnown = false
				}
				f, err := d.Apply(p)
				if err != nil || f.Buffer.Row((i/1920)%1080, i%1920, 1)[0] != byte(i+1) {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if !bytes.Equal(d.decoder.last.Buffer.Pix, a.Pix) {
				b.Fatal("final exact canvas mismatch")
			}
		})
	}
}

func TestBorrowedCanvasStorageBounded(t *testing.T) {
	const w, h = 320, 180
	for _, anchor := range []bool{false, true} {
		a, _ := frame.New(w, h, 0)
		e := FrameEncoder{EnableFill: true}
		d := NewBorrowedFrameDecoder(FrameDecoder{EnableFill: true, EnableAnchor: anchor})
		first, err := e.Encode(frame.PixelFrame{Buffer: a, Sequence: 1}, 0)
		if err != nil {
			t.Fatal(err)
		}
		initial, err := d.Apply(first)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[*frame.Buffer]bool{initial.Buffer: true}
		for seq := uint64(2); seq < 130; seq++ {
			x := int(seq) % w
			a.Row(1, x, 1)[0] = byte(seq)
			p, err := e.Encode(frame.PixelFrame{Buffer: a, Sequence: seq, DamageBase: seq - 1, Damage: []image.Rectangle{image.Rect(x, 1, x+1, 2)}}, seq-1)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.Apply(p)
			if err != nil || !bytes.Equal(got.Buffer.Pix, a.Pix) {
				t.Fatal("exact buffer", seq, err)
			}
			seen[got.Buffer] = true
			if cap(d.decoder.spareDirty) > 64 {
				t.Fatal("unbounded proof metadata")
			}
		}
		limit := 2
		if anchor {
			limit = 3
		}
		if len(seen) > limit {
			t.Fatal("extra canvases", anchor, len(seen), limit)
		}
	}
}

// For a raw/fill-only borrowed stream the initial exact anchor is immutable,
// but subsequent fully validated deltas can safely update a single second
// canvas. Invalid packets must still leave the committed picture unchanged.
func TestBorrowedDirectWritesRetainExactAnchor(t *testing.T) {
	a, _ := frame.New(320, 180, 0)
	e := FrameEncoder{EnableFill: true}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableAnchor: true, EnableFill: true})
	full, err := e.Encode(frame.PixelFrame{Buffer: a, Sequence: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	first, err := d.Apply(full)
	if err != nil {
		t.Fatal(err)
	}
	var canvas *frame.Buffer
	for seq := uint64(2); seq <= 120; seq++ {
		x := int(seq)
		a.Row(10, x, 1)[0] = byte(seq)
		packet, e := e.Encode(frame.PixelFrame{Buffer: a, Sequence: seq, DamageBase: seq - 1, Damage: []image.Rectangle{image.Rect(x, 10, x+1, 11)}}, seq-1)
		if e != nil {
			t.Fatal(e)
		}
		got, e := d.Apply(packet)
		if e != nil || !bytes.Equal(got.Buffer.Pix, a.Pix) {
			t.Fatal(seq, e)
		}
		if got.Buffer == first.Buffer {
			t.Fatal("anchor overwritten")
		}
		if canvas == nil {
			canvas = got.Buffer
		} else if canvas != got.Buffer {
			t.Fatal("unneeded extra canvas")
		}
		if first.Buffer.Row(10, x, 1)[0] != 0 {
			t.Fatal("anchor bytes changed")
		}
	}
	bad := bytes.Clone(full)
	bad[len(bad)-1] ^= 1
	if _, err = d.Apply(bad); err == nil || !bytes.Equal(d.decoder.last.Buffer.Pix, a.Pix) {
		t.Fatal("bad frame changed direct canvas", err)
	}
}

// The moved source intersects both the new destination and the repair
// region. Failure after an earlier staged patch must not touch the canvas
// or the pinned keyframe. Successful retry must reuse the current canvas.
func TestBorrowedMoveCompactTransactional(t *testing.T) {
	const w, h = 160, 120
	a, _ := frame.New(w, h, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			copy(a.Row(y, x, 1), []byte{byte(x), byte(y), byte(x * y), 255})
		}
	}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableAnchor: true, EnableCopy: true, EnableFill: true})
	e := FrameEncoder{}
	full := encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0)
	anchor, err := d.Apply(full)
	if err != nil {
		t.Fatal(err)
	}
	head := exactFrameHeader{width: w, height: h, sequence: 2, base: 1}
	b := a.Clone()
	b.Row(0, 0, 1)[0] = 99
	current, err := d.Apply(testWireBuild(head, []frameRect{{r: image.Rect(0, 0, 1, 1), mode: frameRaw, data: bytes.Clone(b.Row(0, 0, 1))}}))
	if err != nil || current.Buffer == anchor.Buffer {
		t.Fatal(err)
	}
	head.sequence, head.base = 5, 2 // nonconsecutive receiver baseline
	r := image.Rect(8, 10, 144, 110)
	src := image.Pt(3, 5)
	repair := image.Rect(3, 5, 8, 100)
	repair2 := image.Rect(0, 100, 7, 119)
	want := b.Clone()
	for y := 0; y < r.Dy(); y++ {
		copy(want.Row(r.Min.Y+y, r.Min.X, r.Dx()), b.Row(src.Y+y, src.X, r.Dx()))
	}
	for _, q := range []image.Rectangle{repair, repair2} {
		for y := q.Min.Y; y < q.Max.Y; y++ {
			line := want.Row(y, q.Min.X, q.Dx())
			for i := range line {
				line[i] = byte(y)
			}
		}
	}
	// Use the existing exact encoder to produce compressed repairs.
	p1 := encodeFrameFixture(t, e, frameCodecPixels(want, 5, 2, []image.Rectangle{repair}), 2)
	p2 := encodeFrameFixture(t, e, frameCodecPixels(want, 5, 2, []image.Rectangle{repair2}), 2)
	x1, x2 := testWireRect(p1, 0), testWireRect(p2, 0)
	if x1.mode != frameZlib || x2.mode != frameZlib {
		t.Fatal("expected zlib fixtures")
	}
	parts := []frameRect{x1, {r: r, mode: frameCopy, data: appendMoveCoordinates(nil, r, src)}, x2}
	bad := append([]frameRect(nil), parts...)
	bad[2].data = bytes.Clone(bad[2].data)
	bad[2].data[0] = 0
	if _, err = d.Apply(testWireBuild(head, bad)); err == nil || !bytes.Equal(current.Buffer.Pix, b.Pix) || !bytes.Equal(anchor.Buffer.Pix, a.Pix) {
		t.Fatal("invalid transaction modified a committed frame", err)
	}
	got, err := d.Apply(testWireBuild(head, parts))
	if err != nil || got.Buffer != current.Buffer || !bytes.Equal(got.Buffer.Pix, want.Pix) || !bytes.Equal(anchor.Buffer.Pix, a.Pix) {
		t.Fatal("move/repair failed", err)
	}
	if seq, ok := d.Sequence(); !ok || seq != 5 {
		t.Fatal("receiver sequence", seq)
	}
}

func TestMoveCanvasAllDirections(t *testing.T) {
	for _, offset := range []image.Point{{X: -3}, {X: 3}, {Y: -4}, {Y: 4}, {X: -4, Y: 3}, {X: 4, Y: -3}, {}} {
		b, _ := frame.New(32, 32, 0)
		for i := range b.Pix {
			b.Pix[i] = byte((i*i + i/128) % 251)
		}
		old := b.Clone()
		r := image.Rect(6, 6, 25, 24)
		src := r.Min.Add(offset)
		want := b.Clone()
		for y := 0; y < r.Dy(); y++ {
			copy(want.Row(r.Min.Y+y, r.Min.X, r.Dx()), old.Row(src.Y+y, src.X, r.Dx()))
		}
		moveCanvas(b, r, src)
		if !bytes.Equal(b.Pix, want.Pix) {
			t.Fatal(offset)
		}
	}
}

// Full-picture refreshes must not discard the released anchor allocation
// merely to allocate a third canvas again two updates later.
func TestBorrowedCanvasReusesRetiredAnchors(t *testing.T) {
	src, _ := frame.New(320, 180, 0)
	e := FrameEncoder{}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableAnchor: true})
	seen := map[*frame.Buffer]bool{}
	for gen := uint64(0); gen < 20; gen++ {
		for step := uint64(0); step < 4; step++ {
			seq := gen*4 + step + 1
			r := image.Rect(16, 16, 64, 64)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				row := src.Row(y, r.Min.X, r.Dx())
				for i := range row {
					row[i] = byte(seq)
				}
			}
			prior := seq - 1
			if step == 0 {
				prior = 0
			}
			p, err := e.Encode(frame.PixelFrame{Buffer: src, Sequence: seq, DamageBase: prior, Damage: []image.Rectangle{r}}, prior)
			if err != nil {
				t.Fatal(err)
			}
			if step != 0 && testWireMode(p, 0) != frameZlib {
				t.Fatal("expected fallible compressed delta")
			}
			got, err := d.Apply(p)
			if err != nil || !bytes.Equal(got.Buffer.Pix, src.Pix) {
				t.Fatal(seq, err)
			}
			seen[got.Buffer] = true
		}
	}
	if len(seen) > 3 {
		t.Fatal("borrowed canvas allocations exceed three across keyframes", len(seen))
	}
}

func TestMoveTranslationRectsAllDirections(t *testing.T) {
	rects := []image.Rectangle{image.Rect(15, 12, 35, 40), image.Rect(35, 14, 60, 35), image.Rect(15, 40, 65, 55), image.Rect(60, 10, 80, 38)}
	for _, off := range []image.Point{image.Pt(4, 5), image.Pt(-6, 5), image.Pt(4, -5), image.Pt(-6, -5), image.Pt(0, 5), image.Pt(0, -5), image.Pt(7, 0), image.Pt(-7, 0)} {
		src := frameCodecFixture(t, 96, 80, 416)
		want := src.Clone()
		var moves []frameRect
		// Deliberately opposite geometric order.
		for i := len(rects) - 1; i >= 0; i-- {
			r := rects[i]
			moves = append(moves, frameRect{r: r, mode: frameCopy, source: r.Min.Add(off)})
			for y := r.Min.Y; y < r.Max.Y; y++ {
				copy(want.Row(y, r.Min.X, r.Dx()), src.Row(y+off.Y, r.Min.X+off.X, r.Dx()))
			}
		}
		got := src.Clone()
		moveTranslationRects(got, moves, off)
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("in-place multiple-move proof failed offset %v", off)
		}
	}
}

func TestMultipleMoveCandidateRollback(t *testing.T) {
	old := frameCodecFixture(t, 240, 180, 321)
	before := bytes.Clone(old.Pix)
	a, b := image.Rect(10, 10, 120, 60), image.Rect(10, 60, 120, 110)
	offset := image.Pt(0, 7)
	repair := image.Rect(10, 110, 120, 111)
	parts := []frameRect{
		{r: b, mode: frameCopy, source: b.Min.Add(offset)},
		{r: repair, mode: frameZlib, data: []byte{1, 2, 3}},
		{r: a, mode: frameCopy, source: a.Min.Add(offset)},
	}
	if used, err := commitBorrowedUpdate(old, nil, parts); used || err == nil || !bytes.Equal(old.Pix, before) {
		t.Fatal("failed multiple-move candidate mutated source", err)
	}
	parts[1].mode = frameFill
	parts[1].data = []byte{7, 8, 9, 255}
	want := old.Clone()
	for _, r := range []image.Rectangle{a, b} {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(want.Row(y, r.Min.X, r.Dx()), old.Row(y+7, r.Min.X, r.Dx()))
		}
	}
	fillCanvasRect(want, repair, parts[1].data)
	if used, err := commitBorrowedUpdate(old, nil, parts); !used || err != nil || !bytes.Equal(old.Pix, want.Pix) {
		t.Fatal("valid multiple-move candidate not exact", err)
	}
}

func TestBorrowedLocalCompressedTransaction(t *testing.T) {
	a, _ := frame.New(320, 180, 0)
	for i := range a.Pix {
		a.Pix[i] = byte(i * 7)
	}
	d := NewBorrowedFrameDecoder(FrameDecoder{})
	e := FrameEncoder{}
	full := encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0)
	initial, err := d.Apply(full)
	if err != nil {
		t.Fatal(err)
	}
	b := a.Clone()
	r1, r2 := image.Rect(2, 3, 34, 28), image.Rect(100, 30, 132, 61)
	for _, r := range []image.Rectangle{r1, r2} {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := b.Row(y, r.Min.X, r.Dx())
			for i := range row {
				row[i] = byte(y)
			}
		}
	}
	p := encodeFrameFixture(t, e, frameCodecPixels(b, 2, 1, []image.Rectangle{r1, r2}), 1)
	if testWireMode(p, 0) != frameZlib || testWireMode(p, 1) != frameZlib {
		t.Fatal("expected fallible updates")
	}
	bad := bytes.Clone(p)
	testWireRect(bad, 1).data[0] = 0
	reFrameCRC(bad)
	if _, err = d.Apply(bad); err == nil || !bytes.Equal(initial.Buffer.Pix, a.Pix) || d.decoder.spare != nil {
		t.Fatal("failed local stage altered state", err)
	}
	f, err := d.Apply(p)
	if err != nil || f.Buffer != initial.Buffer || d.decoder.spare != nil || !bytes.Equal(f.Buffer.Pix, b.Pix) {
		t.Fatal("compact update was not committed in place", err)
	}
}
