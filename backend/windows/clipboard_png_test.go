package windows

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestClipboardTrimPNG(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	want := b.Bytes()
	padded := append(bytes.Clone(want), 0, 0, 0)
	got, err := trimPNG(padded)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{want[:len(want)-1], bytes.Clone(want)} {
		if len(bad) == len(want) {
			bad[len(bad)-1] ^= 1
		}
		if _, err = trimPNG(bad); err == nil {
			t.Fatal("accepted corrupt clipboard PNG")
		}
	}
}
