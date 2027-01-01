//go:build wasip1 && wasm

package main

import (
	"encoding/binary"
	"image"
	"runtime"

	"github.com/VaalaCat/go-desktop/desktop"
)

//go:wasmexport gd_native_scroll_units
func scrollUnits(id uint32) uint32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok {
		return 0
	}
	return uint32(s.ScrollCapabilities())
}

//go:wasmexport gd_native_send_scroll
func sendScroll(id, x, y, unit uint32, dx, dy int32, w, h, end uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok || x > 65535 || y > 65535 || unit > 2 || w > 65535 || h > 65535 || end > 1 {
		return -1
	}
	e := desktop.ScrollEvent(image.Pt(int(x), int(y)), desktop.ScrollUnit(unit), dx, dy)
	e.FrameSize = image.Pt(int(w), int(h))
	e.ScrollEnd = end == 1
	if err := s.SendInput(e); err != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_native_last_scroll
func lastScroll(id, p uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b := buf(p, 24)
	if !ok || b == nil || s.inputScroll.Kind != desktop.Scroll {
		return -1
	}
	e := s.inputScroll
	binary.LittleEndian.PutUint32(b, uint32(e.ScrollUnit))
	binary.LittleEndian.PutUint32(b[4:], uint32(e.ScrollX))
	binary.LittleEndian.PutUint32(b[8:], uint32(e.ScrollY))
	clear(b[12:16])
	if e.ScrollEnd {
		b[12] = 1
	}
	binary.LittleEndian.PutUint32(b[16:], uint32(e.FrameSize.X))
	binary.LittleEndian.PutUint32(b[20:], uint32(e.FrameSize.Y))
	return 0
}
