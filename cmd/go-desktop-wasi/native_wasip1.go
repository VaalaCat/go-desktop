//go:build wasip1 && wasm

package main

import (
	"encoding/binary"
	"errors"
	"io"
	"runtime"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/host"
	sessionwire "github.com/VaalaCat/go-desktop/protocol/session"
	native "github.com/VaalaCat/go-desktop/protocol/session/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

// Only this ABI adapter references both host types. The native Session host
// package itself has no RFB dependency.
type nativeWASISession struct {
	*native.Session
	inputPNG    []byte
	inputScroll desktop.Event
}

func (s *nativeWASISession) State() (host.Status, queue.State, error) {
	v, q, e := s.Session.State()
	return host.Status(v), q, e
}
func (s *nativeWASISession) FrameInfo() host.FrameInfo {
	f := s.Session.FrameInfo()
	return host.FrameInfo{Width: f.Width, Height: f.Height, Stride: f.Stride, Sequence: f.Sequence}
}
func (s *nativeWASISession) CopyFrame(b []byte) (host.FrameInfo, error) {
	v, e := s.Session.CopyFrame(b)
	return host.FrameInfo{Width: v.Width, Height: v.Height, Stride: v.Stride, Sequence: v.Sequence}, e
}
func (s *nativeWASISession) NextInput() (desktop.Event, bool) {
	v, ok := s.Session.NextInput()
	if ok {
		s.inputPNG = v.PNG
		s.inputScroll = v.Event
	}
	return v.Event, ok
}
func registerNative(s *native.Session, e error) uint32 {
	if e != nil || s == nil {
		return 0
	}
	return register(&nativeWASISession{Session: s}, nil)
}
func nativeFlags(v uint32) native.Options {
	return native.Options{Cursor: v&1 != 0, Clipboard: v&2 != 0, Input: v&4 != 0, ScrollUnits: desktop.ScrollUnit((v >> 6) & 3)}
}

//go:wasmexport gd_native_client_create
func nativeClientCreate(capacity, max, trusted, v uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || trusted != 1 || v&^uint32(0xc7) != 0 || len(sessions) >= 8 {
		return 0
	}
	return registerNative(native.NewClient(int(capacity), int(max), true, nativeFlags(v)))
}

//go:wasmexport gd_native_server_create
func nativeServerCreate(capacity, max, w, h, trusted, v uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || w > 65535 || h > 65535 || trusted != 1 || v&^uint32(0xc7) != 0 || len(sessions) >= 8 {
		return 0
	}
	return registerNative(native.NewServer(int(capacity), int(max), int(w), int(h), true, nativeFlags(v)))
}

//go:wasmexport gd_send_physical_key
func sendPhysicalKey(id, usage, down uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok || usage > 65535 || down > 1 {
		return -1
	}
	if e := s.SendPhysicalKey(desktop.KeyUsage(usage), down == 1); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_type_text
func typeText(id, p, n uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b := buf(p, n)
	if !ok || b == nil || n > 64<<10 {
		return -1
	}
	if e := s.SendText(string(b)); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

func optionalBuf(p, n uint32) ([]byte, bool) {
	if n == 0 {
		return nil, true
	}
	b := buf(p, n)
	return b, b != nil
}
func nativeClipboardContent(tp, tn, pp, pn uint32) (desktop.ClipboardContent, bool) {
	if tn > desktop.MaxClipboardBytes || pn > desktop.MaxClipboardBytes-tn {
		return desktop.ClipboardContent{}, false
	}
	t, tok := optionalBuf(tp, tn)
	p, pok := optionalBuf(pp, pn)
	if !tok || !pok {
		return desktop.ClipboardContent{}, false
	}
	return desktop.ClipboardContent{Text: string(t), PNG: p}, true
}

//go:wasmexport gd_native_set_clipboard
func nativeSetClipboard(id, tp, tn, pp, pn uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	v, valid := nativeClipboardContent(tp, tn, pp, pn)
	if !ok || !valid {
		return -1
	}
	if e := s.SendClipboard(v); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_native_publish_clipboard
func nativePublishClipboard(id, tp, tn, pp, pn uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	v, valid := nativeClipboardContent(tp, tn, pp, pn)
	if !ok || !valid {
		return -1
	}
	if e := s.PublishClipboardContent(v); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}

//go:wasmexport gd_native_clipboard_copy
func nativeClipboardCopy(id, tp, tc, pp, pc, metaPtr uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	m := buf(metaPtr, 16)
	if !ok || m == nil || tc > desktop.MaxClipboardBytes || pc > desktop.MaxClipboardBytes-tc || (tc > 0 && tp == metaPtr) || (pc > 0 && pp == metaPtr) || (tc > 0 && pc > 0 && tp == pp) {
		return -1
	}
	t, tok := optionalBuf(tp, tc)
	p, pok := optionalBuf(pp, pc)
	if !tok || !pok {
		return -1
	}
	clear(m)
	v, has := s.Clipboard()
	if !has {
		return 0
	}
	binary.LittleEndian.PutUint64(m, v.Sequence)
	binary.LittleEndian.PutUint32(m[8:], uint32(len(v.Content.Text)))
	binary.LittleEndian.PutUint32(m[12:], uint32(len(v.Content.PNG)))
	if len(v.Content.Text) > len(t) || len(v.Content.PNG) > len(p) {
		return -2
	}
	return int32(copy(t, v.Content.Text) + copy(p, v.Content.PNG))
}

//go:wasmexport gd_native_input_png_size
func nativeInputPNGSize(id uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok {
		return -1
	}
	return int32(len(s.inputPNG))
}

//go:wasmexport gd_native_input_png_copy
func nativeInputPNGCopy(id, p, n uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	b, valid := optionalBuf(p, n)
	if !ok || !valid {
		return -1
	}
	if len(s.inputPNG) > len(b) {
		return -2
	}
	return int32(copy(b, s.inputPNG))
}

//go:wasmexport gd_native_video_client_create
func nativeVideoClientCreate(capacity, max, trusted, v uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || trusted != 1 || v&^uint32(0xc7) != 0 || len(sessions) >= 8 {
		return 0
	}
	return registerNative(native.NewVideoClient(int(capacity), int(max), true, nativeFlags(v)))
}

// gd_native_video_copy atomically copies one Annex-B packet and metadata.
// Return 1=consumed, 0=not ready, -2=buffer too short (non-consuming,
// metadata holds required size), -1=invalid/unavailable.
//
//go:wasmexport gd_native_video_copy
func nativeVideoCopy(id, p, n, meta uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	m := buf(meta, 24)
	if !ok || m == nil || n > 16<<20 || (n > 0 && p == meta) {
		return -1
	}
	dst, valid := optionalBuf(p, n)
	if !valid {
		return -1
	}
	clear(m)
	info, e := s.CopyVideo(dst)
	if errors.Is(e, native.ErrVideoPending) {
		return 0
	}
	if e != nil && !errors.Is(e, io.ErrShortBuffer) {
		return -1
	}
	binary.LittleEndian.PutUint64(m[:8], info.Sequence)
	binary.LittleEndian.PutUint32(m[8:12], uint32(info.Width))
	binary.LittleEndian.PutUint32(m[12:16], uint32(info.Height))
	if info.Reset {
		binary.LittleEndian.PutUint32(m[16:20], 1)
	}
	binary.LittleEndian.PutUint32(m[20:24], uint32(info.Bytes))
	if e != nil {
		return -2
	}
	runtime.Gosched()
	return 1
}

//go:wasmexport gd_native_hybrid_client_create
func nativeHybridClientCreate(capacity, max, trusted, v uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || trusted != 1 || v&^uint32(0xc7) != 0 || len(sessions) >= 8 {
		return 0
	}
	return registerNative(native.NewHybridClient(int(capacity), int(max), true, nativeFlags(v)))
}

// gd_native_visual_copy: atomic tagged BGRA/Annex-B update; metadata is
// 32 bytes LE (seq u64, mode,width,height,stride,reset,bytes u32).
// 1 consumed, 0 pending, -2 insufficient buffer without consumption,
// -1 invalid. BGRA stride is width*4; Annex-B stride is zero.
//
//go:wasmexport gd_native_visual_copy
func nativeVisualCopy(id, p, n, meta uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	m := buf(meta, 32)
	if !ok || m == nil || n > 64<<20 || n > 0 && p == meta {
		return -1
	}
	dst, valid := optionalBuf(p, n)
	if !valid {
		return -1
	}
	if i, ok := s.VisualInfo(); ok && i.RegionWidth > 0 {
		return -1
	}
	clear(m)
	i, e := s.CopyVisual(dst)
	if errors.Is(e, native.ErrVisualPending) {
		return 0
	}
	if e != nil && !errors.Is(e, io.ErrShortBuffer) {
		return -1
	}
	binary.LittleEndian.PutUint64(m, i.Sequence)
	binary.LittleEndian.PutUint32(m[8:], uint32(i.Mode))
	binary.LittleEndian.PutUint32(m[12:], uint32(i.Width))
	binary.LittleEndian.PutUint32(m[16:], uint32(i.Height))
	binary.LittleEndian.PutUint32(m[20:], uint32(i.Stride))
	if i.Reset {
		binary.LittleEndian.PutUint32(m[24:], 1)
	}
	binary.LittleEndian.PutUint32(m[28:], uint32(i.Bytes))
	if e != nil {
		return -2
	}
	runtime.Gosched()
	return 1
}

//go:wasmexport gd_native_region_client_create
func nativeRegionClientCreate(capacity, max, trusted, v uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || trusted != 1 || v&^uint32(0xc7) != 0 || len(sessions) >= 8 {
		return 0
	}
	return registerNative(native.NewRegionClient(int(capacity), int(max), true, nativeFlags(v)))
}

// gd_native_visual_copy_v2: existing 32B metadata followed by ROI x/y/w/h
// and frame/video byte counts (56B total). Payload is BGRA then Annex-B.
// Short buffer leaves the entire update unconsumed.
//
//go:wasmexport gd_native_visual_copy_v2
func nativeVisualCopyV2(id, p, n, meta uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	m := buf(meta, 56)
	if !ok || m == nil || n > 80<<20 || n > 0 && p == meta {
		return -1
	}
	dst, valid := optionalBuf(p, n)
	if !valid {
		return -1
	}
	clear(m)
	i, e := s.CopyVisual(dst)
	if errors.Is(e, native.ErrVisualPending) {
		return 0
	}
	if e != nil && !errors.Is(e, io.ErrShortBuffer) {
		return -1
	}
	binary.LittleEndian.PutUint64(m, i.Sequence)
	flags := uint32(0)
	if i.Reset {
		flags = 1
	}
	for j, v := range []uint32{uint32(i.Mode), uint32(i.Width), uint32(i.Height), uint32(i.Stride), flags, uint32(i.Bytes), uint32(i.RegionX), uint32(i.RegionY), uint32(i.RegionWidth), uint32(i.RegionHeight), uint32(i.FrameBytes), uint32(i.VideoBytes)} {
		binary.LittleEndian.PutUint32(m[8+j*4:], v)
	}
	if e != nil {
		return -2
	}
	runtime.Gosched()
	return 1
}

//go:wasmexport gd_native_visual_delivery_id
func nativeVisualDeliveryID(id uint32) uint32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok {
		return 0
	}
	return s.LastVisualDeliveryID()
}

//go:wasmexport gd_native_report_presentation
func nativeReportPresentation(id, deliveryID, stage uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok || deliveryID == 0 || stage < uint32(sessionwire.VisualSubmitted) || stage > uint32(sessionwire.VisualPresented) {
		return -1
	}
	if e := s.ReportPresentation(deliveryID, sessionwire.VisualStage(stage)); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}
