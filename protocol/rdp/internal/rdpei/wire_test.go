package rdpei

import (
	"bytes"
	"reflect"
	"testing"
)

func TestWireExamples(t *testing.T) {
	if b := appendU(nil, 0x1a1b1c, 2); !bytes.Equal(b, []byte{0x9a, 0x1b, 0x1c}) {
		t.Fatal(b)
	}
	if b := appendS(nil, -0x1a1b1c, 2); !bytes.Equal(b, []byte{0xba, 0x1b, 0x1c}) {
		t.Fatal(b)
	}
	if b := appendS(nil, -0x1a1b, 1); !bytes.Equal(b, []byte{0xda, 0x1b}) {
		t.Fatal(b)
	}
	if b := appendU(nil, 0x1a1b1c1d1e1f2a, 3); !bytes.Equal(b, []byte{0xda, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f, 0x2a}) {
		t.Fatal(b)
	}
	if v, e := ReadServerReady(MakeServerReady(true)); e != nil || v != V200 {
		t.Fatal(v, e)
	}
	if v, n, e := ReadClientReady(MakeClientReady(V200, 256)); e != nil || v != V200 || n != 256 {
		t.Fatal(v, n, e)
	}
}
func TestWireContacts(t *testing.T) {
	for _, tc := range []struct {
		k  uint16
		cs []Contact
	}{
		{Touch, []Contact{{ID: 3, X: 1024, Y: 65534, Flags: Down | InRange | InContact, HasPressure: true, Pressure: 512}, {ID: 4, X: -32, Y: 12, Flags: Up | Cancelled}}},
		{Pen, []Contact{{X: 100, Y: 200, Flags: Update | InRange, PenFlags: 5, HasPressure: true, Pressure: 1024, HasTilt: true, TiltX: -90, TiltY: 90}}},
	} {
		p, e := Encode(tc.k, tc.cs)
		if e != nil {
			t.Fatal(e)
		}
		k, fs, e := Decode(p)
		if e != nil || k != tc.k || !reflect.DeepEqual(fs, [][]Contact{tc.cs}) {
			t.Fatal(k, fs, e)
		}
		for i := 0; i < len(p); i++ {
			if _, _, e = Decode(p[:i]); e == nil {
				t.Fatal("accepted truncation", i)
			}
		}
	}
}
