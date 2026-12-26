package zlibpool

import (
	"bytes"
	"compress/zlib"
	"io"
	"testing"
)

func TestReaderResetAndExactEnd(t *testing.T) {
	var b bytes.Buffer
	z := zlib.NewWriter(&b)
	z.Write([]byte("independent payload"))
	z.Close()
	wire := b.Bytes()
	for i := 0; i < 100; i++ {
		raw := bytes.NewReader(append(bytes.Clone(wire), 0xaa))
		r, e := Acquire(raw)
		if e != nil {
			t.Fatal(e)
		}
		got, e := io.ReadAll(r)
		if e != nil || string(got) != "independent payload" || raw.Len() != 1 {
			t.Fatal(string(got), e, raw.Len())
		}
		if e = r.Close(); e != nil {
			t.Fatal(e)
		}
		if e = r.Close(); e != nil {
			t.Fatal(e)
		}
		if _, e = r.Read(nil); e != io.ErrClosedPipe {
			t.Fatal(e)
		}
		if r, e = Acquire(bytes.NewReader([]byte{0, 1})); e == nil {
			r.Close()
			t.Fatal("malformed header accepted")
		}
	}
	// A bad checksum fails as normal; the next decoder still starts clean.
	bad := bytes.Clone(wire)
	bad[len(bad)-1] ^= 255
	r, e := Acquire(bytes.NewReader(bad))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.ReadAll(r); e == nil {
		t.Fatal("ignored checksum")
	}
	r.Close()
	r, e = Acquire(bytes.NewReader(wire))
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if _, e = io.ReadAll(r); e != nil {
		t.Fatal(e)
	}
}
