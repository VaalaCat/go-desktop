package rdp

import (
	"bytes"
	"encoding/binary"
	wire "github.com/gen2brain/rdp/cliprdr"
	"hash/crc32"
	"image"
	"image/png"
	"testing"
)

func TestBoundedRemoteClipboardDecode(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	var b bytes.Buffer
	if e := png.Encode(&b, img); e != nil {
		t.Fatal(e)
	}
	var got Clipboard
	if e := applyRemoteFormat(&got, clipPNG, b.Bytes()); e != nil || !bytes.Equal(got.PNG, b.Bytes()) {
		t.Fatal(e)
	}
	if e := applyRemoteFormat(&got, clipDIB, wire.EncodeDIB(img)); e != nil || len(got.PNG) == 0 {
		t.Fatal(e)
	}
	bomb := bytes.Clone(b.Bytes())
	binary.BigEndian.PutUint32(bomb[16:20], 1<<20)
	binary.BigEndian.PutUint32(bomb[29:33], crc32.ChecksumIEEE(bomb[12:29]))
	got = Clipboard{}
	if e := applyRemoteFormat(&got, clipPNG, bomb); e == nil || len(got.PNG) != 0 {
		t.Fatal("PNG bomb accepted")
	}
	dib := wire.EncodeDIB(img)
	binary.LittleEndian.PutUint32(dib[4:8], 1<<30)
	if e := applyRemoteFormat(&got, clipDIB, dib); e == nil || len(got.PNG) != 0 {
		t.Fatal("DIB bomb accepted")
	}
}
