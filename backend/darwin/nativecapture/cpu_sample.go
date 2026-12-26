package nativecapture

import (
	"errors"
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

// mappedBGRA belongs exclusively to the native capture callback, not a
// viewer, encoder, or capture mailbox.
type mappedBGRA struct {
	bytes   []byte
	stride  int
	release func() error
}

// copyMappedBGRA takes a borrowed mapping and returns tightly packed owned
// bytes. Release runs before the result escapes this function even if
// validation or copying fails. The source may recycle its native memory as
// soon as this returns.
func copyMappedBGRA(size image.Point, mapRead func() (mappedBGRA, error)) (out []byte, err error) {
	b, e := frame.New(size.X, size.Y, 0)
	if e != nil {
		return nil, e
	}
	m, e := mapRead()
	if m.release != nil {
		defer func() {
			if releaseErr := m.release(); releaseErr != nil {
				out = nil
				err = errors.Join(err, releaseErr)
			}
		}()
	}
	if e != nil {
		return nil, e
	}
	if m.release == nil {
		return nil, errors.New("nativecapture: missing CPU unmap callback")
	}
	if m.stride < size.X*4 || m.stride > len(m.bytes)/size.Y {
		return nil, fmt.Errorf("nativecapture: invalid mapped BGRA layout")
	}
	for y := 0; y < size.Y; y++ {
		copy(b.Row(y, 0, size.X), m.bytes[y*m.stride:y*m.stride+size.X*4])
	}
	return b.Pix, nil
}
