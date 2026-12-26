package lossless

import (
	"bytes"
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestTwoMotionSelectorsExactAndMalformed(t *testing.T) {
	for _, width := range []int{111, 112} {
		for _, opaque := range []bool{false, true} {
			old, _ := frame.New(160, 130, 0)
			rng := rand.New(rand.NewSource(44))
			_, _ = rng.Read(old.Pix)
			if opaque {
				for i := 3; i < len(old.Pix); i += 4 {
					old.Pix[i] = 255
				}
			}
			cur := old.Clone()
			r := image.Rect(0, 0, width, 86)
			first, second := image.Pt(-5, -7), image.Pt(19, 13)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					p := image.Pt(x, y)
					src := p.Add(first)
					if (x+y)%10 >= 5 {
						src = p.Add(second)
					}
					b := cur.Row(y, x, 1)
					if (x+y)%10 == 9 || !src.In(old.Bounds()) {
						b[0] ^= 47
					} else {
						copy(b, old.Row(src.Y, src.X, 1))
					}
				}
			}
			ws := AcquireRectWorkspace()
			packet, e := ws.EncodeMotionSelectors(old, cur, r, first, second)
			if e != nil || len(packet) == 0 {
				t.Fatal(width, opaque, e)
			}
			packet = bytes.Clone(packet)
			ReleaseRectWorkspace(ws)
			out := old.Clone()
			if e = DecodeMotionSelectorsTo(out, old, r, first, second, packet); e != nil || !bytes.Equal(out.Pix, cur.Pix) {
				t.Fatal("exact selector decode", width, opaque, e)
			}
			for _, bad := range [][]byte{packet[:len(packet)-1], append(bytes.Clone(packet), 0)} {
				out = old.Clone()
				if e = DecodeMotionSelectorsTo(out, old, r, first, second, bad); e == nil || !bytes.Equal(out.Pix, old.Pix) {
					t.Fatal("bad stream committed", e)
				}
			}
			block, raw, e := decodeMotionBlock(packet[1:], r.Dx()*r.Dy()*4)
			if e != nil {
				t.Fatal(e)
			}
			raw[0] |= 3
			var bad bytes.Buffer
			encodeMotionBlock(&bad, 4-int(packet[0]), raw)
			releaseBytes(block)
			out = old.Clone()
			if e = DecodeMotionSelectorsTo(out, old, r, first, second, bad.Bytes()); e == nil || !bytes.Equal(out.Pix, old.Pix) {
				t.Fatal("reserved selector committed", e)
			}
		}
	}
}

func TestMotionBlockBoundedExact(t *testing.T) {
	for _, n := range []int{64, 16<<10 - 1, 16 << 10, 80 << 10} {
		raw := make([]byte, n)
		for i := range raw {
			raw[i] = byte(i % 197)
		}
		var buf bytes.Buffer
		encodeMotionBlock(&buf, 3, raw)
		packet := buf.Bytes()[1:]
		work, got, err := decodeMotionBlock(packet, n)
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("size %d: %v", n, err)
		}
		releaseBytes(work)
		corrupt := bytes.Clone(packet)
		corrupt[0] ^= 1
		for _, test := range []struct {
			input []byte
			max   int
		}{
			{packet, n - 1}, {corrupt, n}, {packet[:len(packet)-1], n}, {append(bytes.Clone(packet), 0), n},
		} {
			if b, _, err := decodeMotionBlock(test.input, test.max); err == nil {
				releaseBytes(b)
				t.Fatalf("accepted malformed block of size %d", n)
			}
		}
	}
}
