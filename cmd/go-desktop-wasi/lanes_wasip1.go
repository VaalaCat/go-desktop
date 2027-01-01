//go:build wasip1 && wasm

package main

import (
	"encoding/binary"
	"errors"
	"io"
	"runtime"

	native "github.com/VaalaCat/go-desktop/protocol/session/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

func laneOptions(flags, picture, preview uint32) native.Options {
	opt := nativeFlags(flags)
	opt.AllowJPEG = flags&8 != 0
	opt.Displays = flags&16 != 0
	opt.Resize = flags&32 != 0
	opt.PictureCapacity, opt.PreviewCapacity = int(picture), int(preview)
	return opt
}
func validLanes(capacity, max, trusted, flags, picture, preview uint32) bool {
	return capacity <= queue.MaxCapacity && max <= 16*1024*1024 && trusted == 1 && flags <= 255 && picture <= queue.MaxCapacity && preview <= queue.MaxDatagramCapacity && len(sessions) < 8
}

//go:wasmexport gd_native_lane_client_create
func nativeLaneClientCreate(capacity, max, trusted, flags, mode, codecs, extensions, picture, preview, pictureWindow, pictureBytes uint32) uint32 {
	if !validLanes(capacity, max, trusted, flags, picture, preview) || mode > 3 || pictureWindow > 8 || pictureBytes > 0x7fffffff || codecs > 31 || extensions > 31 {
		return 0
	}
	opt := laneOptions(flags, picture, preview)
	opt.PictureWindow, opt.PictureBytesTarget = int(pictureWindow), int(pictureBytes)
	opt.Files = extensions&1 != 0
	opt.Semantic = extensions&2 != 0
	opt.SemanticActions = extensions&4 != 0
	opt.VirtualOutputs = extensions&8 != 0
	opt.VirtualOutputManagement = extensions&16 != 0
	for i, c := range abiCodecs {
		if codecs&(1<<i) != 0 {
			opt.VideoCodecs = append(opt.VideoCodecs, c)
		}
	}
	return registerNative(native.NewExtendedClient(int(capacity), int(max), true, native.VisualClientMode(mode), opt))
}

//go:wasmexport gd_native_lane_server_create
func nativeLaneServerCreate(capacity, max, w, h, trusted, flags, picture, preview uint32) uint32 {
	if !validLanes(capacity, max, trusted, flags, picture, preview) || w > 65535 || h > 65535 {
		return 0
	}
	return registerNative(native.NewServer(int(capacity), int(max), int(w), int(h), true, laneOptions(flags, picture, preview)))
}

//go:wasmexport gd_native_lane_feed
func nativeLaneFeed(id, l, p, n uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b := buf(p, n)
	if !ok || l > 2 || b == nil || l == 2 && (n == 0 || n > queue.MaxDatagramSize) {
		return -1
	}
	got, e := s.FeedLane(native.Lane(l), b)
	runtime.Gosched()
	if e != nil && !errors.Is(e, queue.ErrFull) {
		return -1
	}
	return int32(got)
}

//go:wasmexport gd_native_lane_drain
func nativeLaneDrain(id, l, p, n uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b := buf(p, n)
	if !ok || l > 2 || b == nil {
		return -1
	}
	got, e := s.DrainLane(native.Lane(l), b)
	runtime.Gosched()
	if errors.Is(e, io.ErrShortBuffer) {
		return -2
	}
	if e != nil {
		return -1
	}
	return int32(got)
}

//go:wasmexport gd_native_lane_info
func nativeLaneInfo(id, l, p uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b := buf(p, 16)
	if !ok || l > 2 || b == nil {
		return -1
	}
	q, on := s.LaneState(native.Lane(l))
	if !on {
		return -1
	}
	clear(b)
	binary.LittleEndian.PutUint32(b, uint32(q.InputFree))
	binary.LittleEndian.PutUint32(b[4:], uint32(q.OutputReady))
	if q.InputEnded {
		binary.LittleEndian.PutUint32(b[8:], 1)
	}
	if q.Closed {
		binary.LittleEndian.PutUint32(b[12:], 1)
	}
	return 0
}

//go:wasmexport gd_native_lane_end
func nativeLaneEnd(id, l uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok || l > 2 {
		return -1
	}
	if e := s.EndLane(native.Lane(l)); e != nil {
		return -1
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_native_raster_copy
func nativeRasterCopy(id, p, n, meta uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b := buf(meta, 24)
	dst, valid := optionalBuf(p, n)
	if !ok || !valid || b == nil || n > 80<<20 || n > 0 && p == meta {
		return -1
	}
	i, e := s.CopyRaster(dst)
	clear(b)
	binary.LittleEndian.PutUint64(b, i.Sequence)
	binary.LittleEndian.PutUint32(b[8:], uint32(i.Width))
	binary.LittleEndian.PutUint32(b[12:], uint32(i.Height))
	binary.LittleEndian.PutUint32(b[16:], uint32(i.Tiles))
	binary.LittleEndian.PutUint32(b[20:], uint32(i.Bytes))
	runtime.Gosched()
	if errors.Is(e, native.ErrVisualPending) {
		return 0
	}
	if errors.Is(e, io.ErrShortBuffer) {
		return -2
	}
	if e != nil {
		return -1
	}
	return 1
}

//go:wasmexport gd_native_preview_copy
func nativePreviewCopy(id, p, n, meta uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b := buf(meta, 28)
	dst, valid := optionalBuf(p, n)
	if !ok || !valid || b == nil || n > 1<<20 || n > 0 && p == meta {
		return -1
	}
	i, err := s.CopyPreview(dst)
	clear(b)
	binary.LittleEndian.PutUint64(b, i.Sequence)
	binary.LittleEndian.PutUint32(b[8:], uint32(i.Width))
	binary.LittleEndian.PutUint32(b[12:], uint32(i.Height))
	binary.LittleEndian.PutUint32(b[16:], uint32(i.Tiles))
	binary.LittleEndian.PutUint32(b[20:], uint32(i.Bytes))
	if i.Reset {
		binary.LittleEndian.PutUint32(b[24:], 1)
	}
	runtime.Gosched()
	switch {
	case errors.Is(err, native.ErrVisualPending):
		return 0
	case errors.Is(err, io.ErrShortBuffer):
		return -2
	case err != nil:
		return -1
	default:
		return 1
	}
}
