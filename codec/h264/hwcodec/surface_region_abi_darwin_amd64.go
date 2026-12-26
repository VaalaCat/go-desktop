//go:build darwin && amd64

package hwcodec

import "github.com/ebitengine/purego"

// SysV AMD64 passes each 24-byte MTLOrigin/MTLSize by value in memory on the
// stack. Do not use the ARM64 indirect aggregate representation here.
func registerMetalBlit(addr uintptr) metalBlit {
	var call metalBlit
	purego.RegisterFunc(&call, addr)
	return call
}
