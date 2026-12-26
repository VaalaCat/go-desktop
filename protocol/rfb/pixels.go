package rfb

import (
	"reflect"

	"github.com/VaalaCat/go-desktop/frame"
)

// Identity is an optimization only; arbitrary implementation value types may
// contain slices and therefore not be comparable in an interface.
func samePixelReader(a, b frame.PixelReader) bool {
	t := reflect.TypeOf(a)
	return t != nil && t == reflect.TypeOf(b) && t.Comparable() && a == b
}
