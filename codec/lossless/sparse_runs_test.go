package lossless

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"math/rand"
	"testing"
)

func TestSparseRowMaskParity(t *testing.T) {
	rng := rand.New(rand.NewSource(1749))
	for n := 0; n < 100; n++ {
		a, b := make([]byte, n*32+3), make([]byte, n*32+3)
		rng.Read(a)
		copy(b, a)
		for i := 3; i < len(a); i += 7 {
			if rng.Intn(5) == 0 {
				b[i] ^= 255
			}
		}
		want, got := make([]byte, n), make([]byte, n)
		sparseRowMaskPortable(want, a[3:], b[3:])
		sparseRowMask(got, a[3:], b[3:])
		if !bytes.Equal(want, got) {
			t.Fatal(n, want, got)
		}
	}
}

func TestSparseRunsExactAndMalformed(t *testing.T) {
	a, _ := frame.New(131, 97, 0)
	rand.New(rand.NewSource(1749)).Read(a.Pix)
	b := a.Clone()
	r := image.Rect(5, 7, 128, 94)
	for y := r.Min.Y; y < r.Max.Y; y += 4 {
		for x := r.Min.X; x < r.Max.X-3; x += 29 {
			for j := 0; j < 3; j++ {
				b.Row(y, x+j, 1)[3] ^= 255
			}
		}
	}
	p, count, e := EncodeSparseRuns(a, b, r)
	if e != nil || count == 0 || len(p) == 0 {
		t.Fatal(count, e)
	}
	d := a.Clone()
	if err := DecodeSparseRuns(d, a, r, p); err != nil || !bytes.Equal(d.Pix, b.Pix) {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{p[:len(p)-1], append(bytes.Clone(p), 1)} {
		if DecodeSparseRuns(d, a, r, bad) == nil {
			t.Fatal("malformed stream accepted")
		}
	}
	malicious := func(runs []byte, count uint32) []byte {
		var buf bytes.Buffer
		z := zlib.NewWriter(&buf)
		var head [8]byte
		binary.LittleEndian.PutUint32(head[:4], uint32(len(runs)))
		binary.LittleEndian.PutUint32(head[4:], count)
		z.Write(head[:])
		z.Write(runs)
		z.Write(make([]byte, 4*count))
		z.Close()
		return buf.Bytes()
	}
	for _, bad := range [][]byte{malicious([]byte{0x80}, 1), malicious(binary.AppendUvarint(nil, 1<<60), 1), malicious([]byte{1, 100}, 1), malicious([]byte{0}, 2), malicious([]byte{0}, 0)} {
		if DecodeSparseRuns(d, a, r, bad) == nil {
			t.Fatal("invalid run accepted")
		}
	}
	if DecodeSparseRuns(a, a, r, p) == nil {
		t.Fatal("aliased baseline accepted")
	}
}

func TestSparseRunMalformedAtomic(t *testing.T) {
	a, _ := frame.New(64, 64, 0)
	d := a.Clone()
	for i := range d.Pix {
		d.Pix[i] = 123
	}
	want := bytes.Clone(d.Pix)
	var out bytes.Buffer
	z := zlib.NewWriter(&out)
	var h [8]byte
	binary.LittleEndian.PutUint32(h[:4], 2)
	binary.LittleEndian.PutUint32(h[4:], 2)
	z.Write(h[:])
	z.Write([]byte{0, 0x80})
	z.Write(make([]byte, 8))
	z.Close()
	if DecodeSparseRuns(d, a, d.Bounds(), out.Bytes()) == nil || !bytes.Equal(d.Pix, want) {
		t.Fatal("malformed run modified destination")
	}
}
