package nativecapture

import (
	"errors"
	"image"
	"testing"
)

func TestRotatedReadback(t *testing.T) {
	raw := image.Pt(3, 2)
	// Asymmetric fixture A B C / D E F, row padding must never appear.
	bytes := []byte{'A', 1, 2, 3, 'B', 1, 2, 3, 'C', 1, 2, 3, 0, 0, 0, 0, 'D', 1, 2, 3, 'E', 1, 2, 3, 'F', 1, 2, 3, 0, 0, 0, 0}
	for _, tc := range []struct {
		r    rotation
		size image.Point
		want string
	}{{rotation90, image.Pt(2, 3), "DAEBFC"}, {rotation180, raw, "FEDCBA"}, {rotation270, image.Pt(2, 3), "CFBEAD"}, {rotationIdentity, raw, "ABCDEF"}} {
		unmapped := 0
		p, e := copyRotatedReadback(tc.size, tc.r, func() (mappedReadback, error) {
			return mappedReadback{bytes: bytes, stride: 16, unmap: func() { unmapped++ }}, nil
		})
		if e != nil || unmapped != 1 || len(p) != 1 || p[0].Rect.Size() != tc.size || !p[0].Owned {
			t.Fatalf("rotation %v: %v %v", tc.r, p, e)
		}
		got := []byte{}
		for i := 0; i < len(p[0].Pix); i += 4 {
			got = append(got, p[0].Pix[i])
			if p[0].Pix[i+1] != 1 || p[0].Pix[i+2] != 2 || p[0].Pix[i+3] != 3 {
				t.Fatal("BGRA changed")
			}
		}
		if string(got) != tc.want {
			t.Fatalf("rotation %d: got %s expected %s", tc.r, got, tc.want)
		}
	}
}
func TestRotatedReadbackUnmapsOnError(t *testing.T) {
	for _, nativeErr := range []error{nil, errors.New("mapping failed")} {
		unmap := 0
		_, e := copyRotatedReadback(image.Pt(2, 3), rotation90, func() (mappedReadback, error) {
			return mappedReadback{bytes: make([]byte, 6), stride: 1, unmap: func() { unmap++ }}, nativeErr
		})
		if e == nil || unmap != 1 {
			t.Fatal(e, unmap)
		}
	}
}
