//go:build windows

package main

import (
	"context"
	"golang.org/x/sys/windows"
	"os"
)

func prepareRawInput() (func(), error) {
	h := windows.Handle(os.Stdin.Fd())
	var old uint32
	if e := windows.GetConsoleMode(h, &old); e != nil {
		return nil, e
	}
	mode := old &^ (windows.ENABLE_LINE_INPUT | windows.ENABLE_ECHO_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_QUICK_EDIT_MODE)
	mode |= windows.ENABLE_EXTENDED_FLAGS | windows.ENABLE_VIRTUAL_TERMINAL_INPUT
	if e := windows.SetConsoleMode(h, mode); e != nil {
		return nil, e
	}
	return func() { _ = windows.SetConsoleMode(h, old) }, nil
}
func waitInput(ctx context.Context) error {
	for {
		if e := ctx.Err(); e != nil {
			return e
		}
		v, e := windows.WaitForSingleObject(windows.Handle(os.Stdin.Fd()), 100)
		if e != nil {
			return e
		}
		if v == windows.WAIT_OBJECT_0 {
			return nil
		}
	}
}
