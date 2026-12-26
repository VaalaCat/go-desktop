//go:build windows && (amd64 || arm64)

package nativecapture

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
	"image"
	"unsafe"
)

func readPointer(p *pointerStore, dup uintptr, info frameInfo) {
	if p == nil || info.LastMouse == 0 && info.PointerBytes == 0 {
		return
	}
	var shape *image.NRGBA
	var hot image.Point
	// Bound allocation independently of frame size. Driver reports native
	// color or stacked mono masks only; unsupported data hides overlay.
	if info.PointerBytes > 0 && info.PointerBytes <= 2*1024*1024 {
		data := make([]byte, int(info.PointerBytes))
		var n uint32
		var desc pointerShapeInfo
		if e := hr("GetFramePointerShape", com(dup, 11, uintptr(len(data)), uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&desc)))); e == nil && n > 0 && n <= uint32(len(data)) {
			shape, hot, _ = decodePointerShape(desc, data[:n])
		}
	}
	// DXGI pointer position is relative to the display-oriented desktop,
	// separate from the unrotated acquired texture. Microsoft's sample
	// adds the monitor's desktop offset without applying image rotation.
	p.update(info.LastMouse != 0, image.Pt(int(info.PointerX), int(info.PointerY)), info.PointerVisible != 0, info.PointerBytes != 0, shape, hot)
}
func (c *capture) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	return c.pointer.snapshot(ctx)
}
func (c *cpuCapture) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	return c.pointer.snapshot(ctx)
}
