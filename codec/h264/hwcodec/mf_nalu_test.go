package hwcodec

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
)

func TestMFNALSampleMetadata(t *testing.T) {
	au := []byte{0, 0, 1, 0x67, 0x42, 0x01, 0x10, 0, 0, 0, 1, 0x68, 0x10, 0, 0, 1, 0x65, 0x12, 0x34}
	data, lens, e := mfNALSample(au)
	if e != nil {
		t.Fatal(e)
	}
	if len(lens) != 12 || binary.LittleEndian.Uint32(lens) != 8 || binary.LittleEndian.Uint32(lens[4:]) != 6 || binary.LittleEndian.Uint32(lens[8:]) != 7 || len(data) != 21 {
		t.Fatal(data, lens)
	}
	if _, _, e = mfNALSample([]byte{0, 0, 1, 0x67, 0x42}); e == nil {
		t.Fatal("parameter-only sample accepted")
	}
}
func TestMFNALSampleRealFixture(t *testing.T) {
	data, e := os.ReadFile("testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	// Use the IDR only. Locate the first non-IDR picture start.
	for i := 0; i+4 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 {
			j := i + 2
			if data[j] == 0 {
				j++
			}
			if data[j] == 1 && data[j+1]&31 == 1 {
				data = data[:i]
				break
			}
		}
	}
	s, l, e := mfNALSample(data)
	if e != nil {
		t.Fatal(e)
	}
	off := 0
	for i := 0; i < len(l); i += 4 {
		n := int(binary.LittleEndian.Uint32(l[i:]))
		if off+n > len(s) || !bytes.Equal(s[off:off+4], []byte{0, 0, 0, 1}) {
			t.Fatal("bad partition")
		}
		off += n
	}
	if off != len(s) {
		t.Fatal(off, len(s))
	}
}
