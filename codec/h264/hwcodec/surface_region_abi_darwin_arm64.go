//go:build darwin && arm64

package hwcodec

import (
	"runtime"

	"github.com/ebitengine/purego"
)

// AAPCS64 §6.8.2 B.4: each 24-byte MTLOrigin/MTLSize (three NSUInteger,
// not HFA/HVA) is lowered to a pointer to a caller-owned copy. This includes
// destinationOrigin, which occupies a stack slot after eight integer registers
// are exhausted. purego v0.11.3's Darwin collectStackArgs/bundleStackArgs
// incorrectly copies that last by-value struct to the stack itself.
// Marshal scalar pointers explicitly to bypass its aggregate stack path.
// Objective-C still semantically receives three by-value structs.
func registerMetalBlit(addr uintptr) metalBlit {
	var call func(uintptr, uintptr, uintptr, uintptr, uintptr, *metalXYZ, *metalXYZ, uintptr, uintptr, uintptr, *metalXYZ)
	purego.RegisterFunc(&call, addr)
	return func(receiver, selector, source, sourceSlice, sourceLevel uintptr, origin, size metalXYZ,
		destination, destinationSlice, destinationLevel uintptr, destinationOrigin metalXYZ) {
		call(receiver, selector, source, sourceSlice, sourceLevel, &origin, &size, destination, destinationSlice, destinationLevel, &destinationOrigin)
		runtime.KeepAlive(&origin)
		runtime.KeepAlive(&size)
		runtime.KeepAlive(&destinationOrigin)
	}
}
