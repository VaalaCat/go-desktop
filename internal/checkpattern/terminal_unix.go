//go:build !windows

package checkpattern

import (
	"errors"
	"os"
)

// Prepare requires visible terminal output and returns a restoration function.
func Prepare() (func(), error) {
	info, e := os.Stdout.Stat()
	if e != nil {
		return nil, e
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return nil, errors.New("visible interactive terminal required")
	}
	return func() {}, nil
}
