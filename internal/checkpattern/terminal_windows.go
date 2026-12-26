//go:build windows

package checkpattern

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
)

// Enable ANSI escape processing only for the current console handle, and
// restore the original console mode on exit.
func Prepare() (func(), error) {
	h := windows.Handle(os.Stdout.Fd())
	var mode uint32
	if e := windows.GetConsoleMode(h, &mode); e != nil {
		return nil, fmt.Errorf("visible Windows console required: %w", e)
	}
	if e := windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING); e != nil {
		return nil, e
	}
	return func() { _ = windows.SetConsoleMode(h, mode) }, nil
}
