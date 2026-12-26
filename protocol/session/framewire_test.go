package session

import (
	"bytes"
	"context"
	"image"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestCompactFrameAnchorAndMalformed(t *testing.T) {
	a, p, c := predictiveFixture("seed-scroll", 800, 400)
	fa := frame.PixelFrame{Buffer: a, Sequence: 1}
	fp := frame.PixelFrame{Buffer: p, Sequence: 2}
	fc := frame.PixelFrame{Buffer: c, Sequence: 3}
	enc := predictiveEncoder()
	dec := predictiveDecoder()
	initial, e := enc.Encode(fa, 0)
	if e != nil || initial[0] != framePayloadVersion {
		t.Fatal(e)
	}
	enc.commitAnchor(fa, initial)
	applyFrameFixture(t, &dec, initial, a, 1)
	badVersion := bytes.Clone(initial)
	badVersion[0] = 2
	reFrameCRC(badVersion)
	old := predictiveDecoder()
	if _, e = old.Apply(badVersion); e == nil {
		t.Fatal("unknown format version accepted")
	}

	d, e := predictiveDelta(enc, fa, fp)
	if e != nil {
		t.Fatal(e)
	}
	applyFrameFixture(t, &dec, d, p, 2)
	enc.commitAnchor(fp, d)
	next, e := predictiveDelta(enc, fp, fc)
	if e != nil {
		t.Fatal(e)
	}
	hdr, b, ok := readExactFrameHeader(next[:len(next)-frameChecksumSize])
	if !ok {
		t.Fatal("not compact")
	}
	var anchor bool
	for i := 0; i < hdr.count; i++ {
		_, mode, n, rest, ok := readExactRectHeader(b)
		if !ok || n > uint64(len(rest)) {
			t.Fatal("bad rect")
		}
		if mode == frameAnchor {
			anchor = true
		}
		b = rest[n:]
	}
	if !anchor {
		t.Fatal("anchor fixture not exercised")
	}
	// An overlong first geometry varint is rejected even with a valid CRC.
	bad := append([]byte{}, next[:2]...)
	bad = append(bad, 0x80, 0)
	bad = append(bad, next[2:]...)
	reFrameCRC(bad)
	if _, e = dec.Apply(bad); e == nil || dec.last.Sequence != 2 || !bytes.Equal(dec.last.Buffer.Pix, p.Pix) {
		t.Fatal("malformed compact header modified committed frame")
	}
	applyFrameFixture(t, &dec, next, c, 3)
}
func TestCanonicalFrameOverSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a := textureFrame(0)
	src, _ := memory.New(a)
	defer src.Close()
	st, ct := net.Pipe()
	go func() { _ = NewServer(src, ServerConfig{TrustedStream: true}).ServeConn(ctx, st) }()
	cli, e := Connect(ctx, ct, ClientConfig{TrustedStream: true})
	if e != nil {
		t.Fatal(e)
	}
	defer cli.Close()
	p, e := cli.call(ctx, FeatureFrames, getFrame, nil)
	if e != nil || p[0] != framePayloadVersion {
		t.Fatal(e)
	}
	f, e := cli.decoder.Apply(p)
	if e != nil || !bytes.Equal(f.Buffer.Pix, a.Pix) {
		t.Fatal(e)
	}
}

func TestCompactHeaderModeEscape(t *testing.T) {
	r := image.Rect(5, 9, 64, 128)
	for _, mode := range []byte{0, 13, 30, 31, 127, 255} {
		b := appendExactRectHeader(nil, r, mode, 19)
		got, m, n, rest, ok := readExactRectHeader(b)
		if !ok || got != r || m != mode || n != 19 || len(rest) != 0 {
			t.Fatal(mode, got, m, n, ok)
		}
		if mode >= 31 {
			if _, _, _, _, ok = readExactRectHeader(b[:len(b)-1]); ok {
				t.Fatal("truncated escape accepted")
			}
		}
	}
}

func TestFrameEncoderDestinationReuse(t *testing.T) {
	source := textureFrame(1)
	enc := FrameEncoder{EnableGradient: true, EnableFill: true, EnableCopy: true}
	f := frameCodecPixels(source, 1, 0, nil)
	a, err := enc.Encode(f, 0)
	if err != nil {
		t.Fatal(err)
	}
	scratch := make([]byte, 64, len(a)+128)
	first, err := enc.EncodeInto(scratch, f, 0)
	if err != nil || !bytes.Equal(a, first) || &scratch[0] != &first[0] {
		t.Fatal("full buffer was not reused exactly", err)
	}
	next := source.Clone()
	next.Row(10, 10, 1)[0] ^= 1
	n := frameCodecPixels(next, 2, 1, []image.Rectangle{image.Rect(10, 10, 11, 11)})
	want, err := enc.EncodeAgainst(n, f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := enc.EncodeAgainstInto(first, n, f)
	if err != nil || !bytes.Equal(got, want) || &got[0] != &scratch[0] {
		t.Fatal("delta reuse", err)
	}
	var d FrameDecoder
	d.EnableGradient, d.EnableFill, d.EnableCopy = true, true, true
	if _, err = d.Apply(a); err != nil {
		t.Fatal(err)
	}
	pic, err := d.Apply(got)
	if err != nil || !bytes.Equal(pic.Buffer.Pix, next.Pix) {
		t.Fatal("exact reuse decode", err)
	}
}
