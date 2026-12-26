//go:build wasip1 && wasm

package main

import (
	"encoding/binary"
	"runtime"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

func flags(v uint32) host.MetadataOptions {
	return host.MetadataOptions{Cursor: v&1 != 0, Clipboard: v&2 != 0, ContinuousUpdates: v&4 != 0, AllowJPEG: v&8 != 0, JPEGQuality: int(v>>4&15) * 10}
}

//go:wasmexport gd_client_create_with_options
func newClientWithOptions(capacity, max, allowNone, v uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || allowNone > 1 || (v > 255 || (v>>4&15) > 10) || len(sessions) >= 8 {
		return 0
	}
	return register(host.NewClientWithOptions(int(capacity), int(max), allowNone == 1, flags(v)))
}

//go:wasmexport gd_server_create_with_options
func newServerWithOptions(capacity, max, w, h, allowNone, v uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || w > 65535 || h > 65535 || allowNone > 1 || (v > 255 || (v>>4&15) > 10) || len(sessions) >= 8 {
		return 0
	}
	return register(host.NewServerWithOptions(int(capacity), int(max), int(w), int(h), allowNone == 1, flags(v)))
}
func writeCursorInfo(b []byte, c desktop.Cursor) {
	clear(b)
	if c.Shape != nil {
		w, h := c.Shape.Bounds().Dx(), c.Shape.Bounds().Dy()
		binary.LittleEndian.PutUint32(b, uint32(w))
		binary.LittleEndian.PutUint32(b[4:], uint32(h))
		binary.LittleEndian.PutUint32(b[8:], uint32(w*4))
	}
	binary.LittleEndian.PutUint32(b[12:], uint32(c.Position.X))
	binary.LittleEndian.PutUint32(b[16:], uint32(c.Position.Y))
	binary.LittleEndian.PutUint32(b[20:], uint32(c.Hotspot.X))
	binary.LittleEndian.PutUint32(b[24:], uint32(c.Hotspot.Y))
	if c.Visible {
		b[28] = 1
	}
	binary.LittleEndian.PutUint64(b[32:], c.ShapeID)
}

//go:wasmexport gd_cursor_info
func cursorInfo(id, p uint32) int32 {
	s, b := sessions[id], buf(p, 40)
	if s == nil || b == nil {
		return -1
	}
	c, ok := s.Cursor()
	if !ok {
		clear(b)
		return 0
	}
	writeCursorInfo(b, c)
	return 1
}

//go:wasmexport gd_cursor_copy_snapshot
func cursorCopy(id, p, n, infoPtr uint32) int32 {
	s, b, m := sessions[id], buf(p, n), buf(infoPtr, 40)
	if s == nil || b == nil || m == nil || p == infoPtr {
		return -1
	}
	c, ok := s.Cursor()
	if !ok {
		clear(m)
		return 0
	}
	writeCursorInfo(m, c)
	if c.Shape == nil {
		return 0
	}
	w, h := c.Shape.Bounds().Dx(), c.Shape.Bounds().Dy()
	size := w * h * 4
	if len(b) < size {
		return -2
	}
	for y := 0; y < h; y++ {
		copy(b[y*w*4:(y+1)*w*4], c.Shape.Pix[y*c.Shape.Stride:y*c.Shape.Stride+w*4])
	}
	return int32(size)
}

//go:wasmexport gd_publish_cursor
func publishCursor(id, p, n, w, h, x, y, hx, hy, visible uint32) int32 {
	s := sessions[id]
	if s == nil || w > desktop.MaxCursorDimension || h > desktop.MaxCursorDimension || x > 65535 || y > 65535 || hx > desktop.MaxCursorDimension || hy > desktop.MaxCursorDimension || visible > 1 || n > desktop.MaxCursorDimension*desktop.MaxCursorDimension*4 {
		return -1
	}
	var b []byte
	if n > 0 {
		b = buf(p, n)
		if b == nil {
			return -1
		}
	}
	if e := s.PublishCursor(b, int(w), int(h), int(x), int(y), int(hx), int(hy), visible == 1); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_clipboard_copy_snapshot
func clipboardCopy(id, p, n, metaPtr uint32) int32 {
	s, b, m := sessions[id], buf(p, n), buf(metaPtr, 16)
	if s == nil || b == nil || m == nil || p == metaPtr {
		return -1
	}
	clear(m)
	c, ok := s.Clipboard()
	if !ok {
		return 0
	}
	binary.LittleEndian.PutUint64(m, c.Sequence)
	binary.LittleEndian.PutUint32(m[8:], uint32(len(c.Content.Text)))
	if len(c.Content.Text) > len(b) {
		return -2
	}
	return int32(copy(b, c.Content.Text))
}

//go:wasmexport gd_publish_clipboard
func publishClipboard(id, p, n uint32) int32 {
	s := sessions[id]
	if s == nil || n > 1<<20 {
		return -1
	}
	var b []byte
	if n > 0 {
		b = buf(p, n)
		if b == nil {
			return -1
		}
	}
	if e := s.PublishClipboard(string(b)); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}
