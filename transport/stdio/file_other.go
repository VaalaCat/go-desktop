//go:build !unix

package stdio

import (
	"io"
	"os"
)

func pollFile(f *os.File) (*os.File, io.Closer, error) { return f, f, nil }
