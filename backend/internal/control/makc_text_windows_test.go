//go:build windows

package control

import (
	"context"
	"errors"
	"testing"
	"unsafe"
)

func TestUTF16InjectionPartialRelease(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 && unsafe.Sizeof(textInput{}) != 40 {
		t.Fatalf("INPUT size %d", unsafe.Sizeof(textInput{}))
	}
	if unsafe.Sizeof(uintptr(0)) == 4 && unsafe.Sizeof(textInput{}) != 28 {
		t.Fatalf("INPUT size %d", unsafe.Sizeof(textInput{}))
	}
	calls := 0
	failure := errors.New("partial")
	err := injectUTF16(context.Background(), "猫🐈", func(v []textInput) (int, error) {
		calls++
		if calls == 1 {
			if len(v) != 6 {
				t.Fatal(len(v))
			}
			for i, w := range []uint16{0x732b, 0x732b, 0xd83d, 0xd83d, 0xdc08, 0xdc08} {
				k := (*textKeyboardInput)(unsafe.Pointer(&v[i].Union))
				if k.Scan != w || k.Flags != []uint32{4, 6}[i%2] {
					t.Fatalf("packet %d: %+v", i, k)
				}
			}
			return 3, failure
		}
		if len(v) != 1 {
			t.Fatal("replayed text")
		}
		k := (*textKeyboardInput)(unsafe.Pointer(&v[0].Union))
		if k.Scan != 0xd83d || k.Flags != unicodeKeyUp {
			t.Fatal("wrong cleanup", k)
		}
		return 1, nil
	})
	if !errors.Is(err, failure) || calls != 2 {
		t.Fatal(err, calls)
	}
}
