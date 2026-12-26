package client

import (
	"bytes"
	"testing"
)

func TestCopyRGBAOwned(t *testing.T) {
	pix := []byte{1, 2, 3, 0, 4, 5, 6, 100, 111, 111, 111, 111, 7, 8, 9, 128, 10, 11, 12, 255, 222, 222, 222, 222}
	b, e := copyRGBA(pix, 12, 2, 2)
	if e != nil {
		t.Fatal(e)
	}
	want := []byte{3, 2, 1, 255, 6, 5, 4, 255, 9, 8, 7, 255, 12, 11, 10, 255}
	if !bytes.Equal(b.Pix, want) {
		t.Fatalf("wrong converted BGRA %v", b.Pix)
	}
	pix[0] = 200
	if !bytes.Equal(b.Pix, want) {
		t.Fatal("borrowed input mutated previous frame")
	}
	if _, e = copyRGBA(pix, 4, 2, 2); e == nil {
		t.Fatal("invalid stride accepted")
	}
}
