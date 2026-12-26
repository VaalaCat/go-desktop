//go:build windows

package control

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// INPUT is a DWORD followed by an aligned union sized for MOUSEINPUT.
// The keyboard member begins at the union offset on both Win64 and Win32.
type textMouseInput struct {
	X, Y              int32
	Data, Flags, Time uint32
	Extra             uintptr
}
type textKeyboardInput struct {
	VK, Scan    uint16
	Flags, Time uint32
	Extra       uintptr
}
type textInput struct {
	Kind  uint32
	Union textMouseInput
}

const unicodeKeyUp = 0x0004 | 0x0002

func unicodeInput(unit uint16, up bool) textInput {
	v := textInput{Kind: 1}
	k := (*textKeyboardInput)(unsafe.Pointer(&v.Union))
	k.Scan = unit
	k.Flags = 0x0004
	if up {
		k.Flags = unicodeKeyUp
	}
	return v
}

var sendUnicodeInputProc = syscall.NewLazyDLL("user32.dll").NewProc("SendInput")

func sendUnicodeInputs(v []textInput) (int, error) {
	if len(v) == 0 {
		return 0, nil
	}
	n, _, e := sendUnicodeInputProc.Call(uintptr(len(v)), uintptr(unsafe.Pointer(&v[0])), unsafe.Sizeof(textInput{}))
	runtime.KeepAlive(v)
	if n != uintptr(len(v)) {
		return int(n), fmt.Errorf("windows: SendInput accepted %d/%d Unicode events (focus, UIPI or desktop may reject input): %v", n, len(v), e)
	}
	return int(n), nil
}
func injectUTF16(ctx context.Context, s string, send func([]textInput) (int, error)) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	units := utf16.Encode([]rune(s))
	v := make([]textInput, 0, len(units)*2)
	for _, unit := range units {
		v = append(v, unicodeInput(unit, false), unicodeInput(unit, true))
	}
	n, e := send(v)
	if n < 0 || n > len(v) {
		return fmt.Errorf("windows: invalid SendInput progress")
	}
	if n == len(v) {
		return e
	}
	if e == nil {
		e = fmt.Errorf("windows: incomplete Unicode injection")
	}
	// If the accepted prefix ends in a down event, release exactly that
	// injected UTF-16 packet. No other modifier or local key is touched.
	// Never retry the text: an application may already have consumed it.
	if n%2 == 1 {
		_, releaseErr := send([]textInput{v[n]})
		e = errors.Join(e, releaseErr)
	}
	return e
}
func (d MAKCDriver) injectText(ctx context.Context, s string) error {
	return injectUTF16(ctx, s, sendUnicodeInputs)
}
