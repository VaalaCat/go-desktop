package session

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"math/rand"
	"strconv"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

// No contiguous buffer API: encoder must consume immutable rows directly.
type rowReader struct{ b *frame.Buffer }

func (r rowReader) Bounds() image.Rectangle { return r.b.Bounds() }
func (r rowReader) Validate(max int) error  { return r.b.Validate(max) }
func (r rowReader) Row(y, x, w int) []byte  { return r.b.Row(y, x, w) }
func frameCodecFixture(t *testing.T, w, h int, seed int64) *frame.Buffer {
	t.Helper()
	b, e := frame.New(w, h, 0)
	if e != nil {
		t.Fatal(e)
	}
	rng := rand.New(rand.NewSource(seed))
	rng.Read(b.Pix)
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	return b
}
func frameCodecPatch(b *frame.Buffer, r image.Rectangle, v byte) *frame.Buffer {
	out := b.Clone()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for i := 0; i < len(out.Row(y, r.Min.X, r.Dx())); i += 4 {
			row := out.Row(y, r.Min.X, r.Dx())
			row[i], row[i+1], row[i+2], row[i+3] = v, v, v, 255
		}
	}
	return out
}
func frameCodecPixels(b *frame.Buffer, s, base uint64, damage []image.Rectangle) frame.PixelFrame {
	return frame.PixelFrame{Buffer: rowReader{b}, Sequence: s, DamageBase: base, Damage: damage}
}
func encodeFrameFixture(t *testing.T, e FrameEncoder, f frame.PixelFrame, prior uint64) []byte {
	t.Helper()
	p, err := e.Encode(f, prior)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func applyFrameFixture(t *testing.T, d *FrameDecoder, p []byte, b *frame.Buffer, seq uint64) frame.Frame {
	t.Helper()
	f, err := d.Apply(p)
	if err != nil {
		t.Fatal(err)
	}
	if f.Sequence != seq || f.Buffer.Bounds() != b.Bounds() || !bytes.Equal(f.Buffer.Pix, b.Pix) {
		t.Fatal("not exact frame")
	}
	return f
}

func TestFrameCodecPartialTrailAndImmutable(t *testing.T) {
	var e FrameEncoder
	var d FrameDecoder
	a := frameCodecFixture(t, 640, 360, 3)
	r1, r2 := image.Rect(4, 7, 20, 27), image.Rect(600, 350, 640, 360)
	p1 := encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0)
	if p1[1] != frameFullFlag || testWireMode(p1, 0) != frameBGR24 {
		t.Fatal("noisy full not raw")
	}
	first := applyFrameFixture(t, &d, p1, a, 1)
	b := frameCodecPatch(a, r1, 10)
	c := frameCodecPatch(b, r2, 100)
	trail := frame.ExtendDamageTrail(nil, 1, 2, []image.Rectangle{r1})
	trail = frame.ExtendDamageTrail(trail, 2, 3, []image.Rectangle{r2})
	f := frameCodecPixels(c, 3, 2, []image.Rectangle{r2})
	f.DamageTrail = trail
	p := encodeFrameFixture(t, e, f, 1)
	if p[1] != 0 || testWireCount(p) != 2 || testWireMode(p, 0) != frameZlib || len(p) > 512 {
		t.Fatalf("unexpected sparse payload %d", len(p))
	}
	third := applyFrameFixture(t, &d, p, c, 3)
	if third.Buffer == first.Buffer || !bytes.Equal(first.Buffer.Pix, a.Pix) {
		t.Fatal("old frame mutated")
	}
	// Packet bytes never alias retained pixels. Empty delta advances sequence
	// without allocating/changing pixel storage.
	clear(p)
	if !bytes.Equal(third.Buffer.Pix, c.Pix) {
		t.Fatal("packet aliases framebuffer")
	}
	p = encodeFrameFixture(t, e, frameCodecPixels(c, 4, 3, []image.Rectangle{}), 3)
	if testWireCount(p) != 0 || len(p) != len(appendExactFrameHeader(exactFrameHeader{width: c.Width, height: c.Height, sequence: 4, base: 3}))+frameChecksumSize {
		t.Fatal("empty delta has unnecessary data")
	}
	fourth := applyFrameFixture(t, &d, p, c, 4)
	if fourth.Buffer != third.Buffer {
		t.Fatal("empty delta copied image")
	}
	if seq, ok := d.Sequence(); !ok || seq != 4 {
		t.Fatal("sequence not committed")
	}
	t.Logf("640x360 lossless full=%d B, 2 skipped-update patches=%d B, empty delta=%d B", len(p1), len(encodeFrameFixture(t, e, f, 1)), len(p))
}
func TestFrameCodecBaselineResizeAndLimits(t *testing.T) {
	var e FrameEncoder
	var d FrameDecoder
	a := frameCodecFixture(t, 100, 40, 25)
	b := frameCodecPatch(a, image.Rect(0, 0, 12, 4), 12)
	p := encodeFrameFixture(t, e, frameCodecPixels(b, 2, 1, []image.Rectangle{image.Rect(0, 0, 12, 4)}), 1)
	if _, err := d.Apply(p); !errors.Is(err, ErrFrameBaseline) {
		t.Fatalf("delta without base: %v", err)
	}
	applyFrameFixture(t, &d, encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0), a, 1)
	applyFrameFixture(t, &d, p, b, 2)
	if _, err := d.Apply(p); !errors.Is(err, ErrFrameStale) {
		t.Fatalf("stale delta: %v", err)
	}
	if _, err := d.Apply(encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0)); !errors.Is(err, ErrFrameStale) {
		t.Fatalf("stale full: %v", err)
	}
	c := frameCodecFixture(t, 50, 80, 99)
	wrongDelta := encodeFrameFixture(t, e, frameCodecPixels(c, 3, 2, []image.Rectangle{image.Rect(0, 0, 10, 10)}), 2)
	if _, err := d.Apply(wrongDelta); !errors.Is(err, ErrFrameBaseline) {
		t.Fatalf("resize delta: %v", err)
	}
	full := encodeFrameFixture(t, e, frameCodecPixels(c, 3, 0, nil), 2)
	if full[1] != frameFullFlag {
		t.Fatal("unknown damage not full")
	}
	applyFrameFixture(t, &d, full, c, 3)
	invalid := encodeFrameFixture(t, e, frameCodecPixels(c, 4, 3, []image.Rectangle{image.Rect(0, 0, 100, 100)}), 3)
	if invalid[1] != frameFullFlag {
		t.Fatal("out-of-bounds hint not full")
	}
	applyFrameFixture(t, &d, invalid, c, 4)
	for _, lim := range []FrameEncoder{{MaxPixels: 100}, {MaxPayload: 32}} {
		if _, err := lim.Encode(frameCodecPixels(c, 5, 0, nil), 0); err == nil {
			t.Fatal("encoder limit bypass")
		}
	}
	for _, lim := range []*FrameDecoder{{MaxPixels: 100}, {MaxPayload: 32}} {
		if _, err := lim.Apply(full); err == nil {
			t.Fatal("decoder limit bypass")
		}
	}
	// A legitimate source starting at sequence zero is supported; zero prior
	// thereafter deliberately forces a full frame rather than an ambiguous delta.
	var z FrameDecoder
	applyFrameFixture(t, &z, encodeFrameFixture(t, e, frameCodecPixels(a, 0, 0, nil), 0), a, 0)
	applyFrameFixture(t, &z, encodeFrameFixture(t, e, frameCodecPixels(b, 1, 0, []image.Rectangle{}), 0), b, 1)
}
func reFrameCRC(p []byte) []byte {
	binary.BigEndian.PutUint32(p[len(p)-4:], crc32.Checksum(p[:len(p)-4], frameCRC))
	return p
}
func TestFrameCodecCorruptionAtomic(t *testing.T) {
	var e FrameEncoder
	var d FrameDecoder
	a := frameCodecFixture(t, 80, 80, 1)
	r1, r2 := image.Rect(0, 0, 1, 1), image.Rect(10, 10, 40, 40)
	b := frameCodecPatch(frameCodecPatch(a, r1, 88), r2, 99)
	first := applyFrameFixture(t, &d, encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0), a, 1)
	correct := encodeFrameFixture(t, e, frameCodecPixels(b, 2, 1, []image.Rectangle{r1, r2}), 1)
	hdr, parts := testWireParts(correct)
	if parts[0].mode != frameRaw || parts[1].mode != frameZlib {
		t.Fatal("fixture needs raw and zlib")
	}
	variants := map[string][]byte{}
	flip := bytes.Clone(correct)
	testWireRect(flip, 0).data[0] ^= 1
	variants["raw checksum"] = flip
	badZlib := bytes.Clone(correct)
	badZlib[len(badZlib)-5] ^= 1
	variants["zlib checksum after raw patch"] = reFrameCRC(badZlib)
	wrong := append([]frameRect(nil), parts...)
	wrong[1].mode = 255
	variants["unknown codec"] = testWireBuild(hdr, wrong)
	badLength := appendExactFrameHeader(hdr)
	badLength = appendExactRectHeader(badLength, parts[0].r, parts[0].mode, len(parts[0].data))
	badLength = append(badLength, parts[0].data...)
	badLength = appendExactRectHeader(badLength, parts[1].r, parts[1].mode, 100000000)
	badLength = append(badLength, 0, 0, 0, 0)
	variants["oversized length"] = reFrameCRC(badLength)
	wrong = append([]frameRect(nil), parts...)
	wrong[1].r.Max.X = 65535
	variants["out of range rect"] = testWireBuild(hdr, wrong)
	badVersion := bytes.Clone(correct)
	badVersion[0] = 2
	variants["unknown version"] = reFrameCRC(badVersion)
	badTrail := append(bytes.Clone(correct[:len(correct)-4]), 0, 0, 0, 0, 0)
	variants["trailing data"] = reFrameCRC(badTrail)
	for _, length := range []int{0, 1, minFramePayload - 1, len(correct) - 1} {
		variants["truncated "+strconv.Itoa(length)] = correct[:length]
	}
	var compressed bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&compressed, zlib.BestSpeed)
	zw.Write(make([]byte, r2.Dx()*r2.Dy()*4+1))
	zw.Close()
	wrong = append([]frameRect(nil), parts...)
	wrong[1].data = compressed.Bytes()
	variants["decompression excess"] = testWireBuild(hdr, wrong)
	for name, p := range variants {
		t.Run(name, func(t *testing.T) {
			if _, err := d.Apply(p); !errors.Is(err, ErrFramePayload) {
				t.Fatalf("corrupt accepted or incorrect error: %v", err)
			}
			if seq, ok := d.Sequence(); !ok || seq != 1 || !bytes.Equal(first.Buffer.Pix, a.Pix) || !bytes.Equal(d.last.Buffer.Pix, a.Pix) {
				t.Fatal("corruption changed baseline")
			}
		})
	}
	applyFrameFixture(t, &d, correct, b, 2)
}
func FuzzFrameCodecApply(f *testing.F) {
	f.Add([]byte{})
	b, _ := frame.New(8, 8, 0)
	p, _ := (FrameEncoder{}).Encode(frame.AsPixelFrame(frame.Frame{Buffer: b, Sequence: 1}), 0)
	f.Add(p)
	f.Fuzz(func(t *testing.T, p []byte) {
		d := FrameDecoder{MaxPixels: 4096, MaxPayload: 65536}
		v, e := d.Apply(p)
		if e == nil {
			if v.Buffer == nil || v.Buffer.Validate(4096) != nil {
				t.Fatal("invalid accepted image")
			}
		}
	})
}

func TestOpaqueLiteralWireAndAlpha(t *testing.T) {
	a := frameCodecFixture(t, 257, 129, 17)
	e := FrameEncoder{EnableGradient: true}
	d := NewBorrowedFrameDecoder(FrameDecoder{EnableGradient: true})
	p := encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0)
	h, parts := testWireParts(p)
	for _, r := range parts {
		if r.mode != frameBGR24 || len(r.data) != r.r.Dx()*r.r.Dy()*3 {
			t.Fatal("packed opaque", r.mode)
		}
	}
	f, err := d.Apply(p)
	if err != nil || !bytes.Equal(f.Buffer.Pix, a.Pix) {
		t.Fatal(err)
	}
	b := a.Clone()
	b.Row(3, 4, 1)[3] = 19
	// Force an invalid opaque length at a newer seq before a valid alpha update.
	h.sequence = 2
	parts[0].data = parts[0].data[:len(parts[0].data)-1]
	if _, err = d.Apply(testWireBuild(h, parts)); err == nil || !bytes.Equal(f.Buffer.Pix, a.Pix) {
		t.Fatal("malformed packed literal changed old frame", err)
	}
	p = encodeFrameFixture(t, e, frameCodecPixels(b, 2, 0, nil), 0)
	f, err = d.Apply(p)
	if err != nil || !bytes.Equal(f.Buffer.Pix, b.Pix) {
		t.Fatal("nonopaque roundtrip", err)
	}
}

func TestPackedBGR24DeflateAndAlpha(t *testing.T) {
	src, _ := frame.New(257, 129, 0)
	// High-color but repeated opaque bands: packed BGR deflate rather
	// than high-entropy raw. Alpha variation must retain BGRA semantics.
	for y := 0; y < src.Height; y++ {
		for x := 0; x < src.Width; x++ {
			v := byte((x/8 + 3*(y/4)) % 71)
			copy(src.Row(y, x, 1), []byte{v, v ^ 91, byte(v * 7), 255})
		}
	}
	var e FrameEncoder
	var d FrameDecoder
	f := frameCodecPixels(src, 1, 0, nil)
	p := encodeFrameFixture(t, e, f, 0)
	if mode := testWireMode(p, 0); mode != frameBGR24Zlib {
		t.Fatal("expected packed compressed rows", mode)
	}
	first := applyFrameFixture(t, &d, p, src, 1)
	h, parts := testWireParts(p)
	h.sequence = 2
	parts[0].data = append(bytes.Clone(parts[0].data), 1)
	if _, err := d.Apply(testWireBuild(h, parts)); err == nil || !bytes.Equal(first.Buffer.Pix, src.Pix) {
		t.Fatal("trailing compressed opaque literal changed frame", err)
	}
	b := src.Clone()
	b.Row(3, 4, 1)[3] = 19
	p = encodeFrameFixture(t, e, frameCodecPixels(b, 2, 0, nil), 0)
	if mode := testWireMode(p, 0); mode == frameBGR24Zlib || mode == frameBGR24 {
		t.Fatal("nonopaque pixel discarded")
	}
	applyFrameFixture(t, &d, p, b, 2)
}
