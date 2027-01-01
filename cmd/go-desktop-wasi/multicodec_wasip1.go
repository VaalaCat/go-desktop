//go:build wasip1 && wasm

package main

import (
	"encoding/binary"
	"errors"
	"io"
	"runtime"

	"github.com/VaalaCat/go-desktop/media"
	session "github.com/VaalaCat/go-desktop/protocol/session"
	host "github.com/VaalaCat/go-desktop/protocol/session/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

var abiCodecs = []media.Codec{media.H264, media.H265, media.AV1, media.VP8, media.VP9}

func codecID(c media.Codec) uint32 {
	for i, v := range abiCodecs {
		if c == v {
			return uint32(i + 1)
		}
	}
	return 0
}
func makeModernNative(capacity, max, trusted, flags, mask uint32, create func(int, int, bool, host.Options) (*host.Session, error)) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || trusted != 1 || flags&^uint32(0xc7) != 0 || len(sessions) >= 8 || mask == 0 || mask > 31 {
		return 0
	}
	opt := nativeFlags(flags)
	for i, c := range abiCodecs {
		if mask&(1<<i) != 0 {
			opt.VideoCodecs = append(opt.VideoCodecs, c)
		}
	}
	return registerNative(create(int(capacity), int(max), true, opt))
}

//go:wasmexport gd_native_video_client_create_with_codecs
func nativeVideoClientCreateWithCodecs(capacity, max, trusted, flags, mask uint32) uint32 {
	return makeModernNative(capacity, max, trusted, flags, mask, host.NewVideoClient)
}

//go:wasmexport gd_native_hybrid_client_create_with_codecs
func nativeHybridClientCreateWithCodecs(capacity, max, trusted, flags, mask uint32) uint32 {
	return makeModernNative(capacity, max, trusted, flags, mask, host.NewHybridClient)
}

//go:wasmexport gd_native_region_client_create_with_codecs
func nativeRegionClientCreateWithCodecs(capacity, max, trusted, flags, mask uint32) uint32 {
	return makeModernNative(capacity, max, trusted, flags, mask, host.NewRegionClient)
}

// writeCodecMeta appends 32 bytes to the prior metadata (24 or 56 bytes).
// u32 codec, config length, data length, timescale; i64 PTS; u32 keyframe,
// u32 reserved=0. Codec=0 denotes lossless data only.
func writeCodecMeta(m []byte, c media.Codec, cn, dn int, scale uint32, pts int64, key bool) {
	binary.LittleEndian.PutUint32(m, codecID(c))
	binary.LittleEndian.PutUint32(m[4:], uint32(cn))
	binary.LittleEndian.PutUint32(m[8:], uint32(dn))
	binary.LittleEndian.PutUint32(m[12:], scale)
	binary.LittleEndian.PutUint64(m[16:], uint64(pts))
	if key {
		binary.LittleEndian.PutUint32(m[24:], 1)
	}
}

//go:wasmexport gd_native_video_copy_v2
func nativeVideoCopyV2(id, p, n, meta uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	m := buf(meta, 56)
	if !ok || m == nil || n > session.MaxVideoBytes || n > 0 && p == meta {
		return -1
	}
	dst, valid := optionalBuf(p, n)
	if !valid {
		return -1
	}
	clear(m)
	i, e := s.CopyVideoV2(dst)
	if errors.Is(e, host.ErrVideoPending) {
		return 0
	}
	if e != nil && !errors.Is(e, io.ErrShortBuffer) {
		return -1
	}
	binary.LittleEndian.PutUint64(m, i.Sequence)
	for j, v := range []uint32{uint32(i.Width), uint32(i.Height), bool32(i.Reset), uint32(i.Bytes)} {
		binary.LittleEndian.PutUint32(m[8+j*4:], v)
	}
	writeCodecMeta(m[24:], i.Codec, i.ConfigBytes, i.DataBytes, i.TimeScale, i.PTS, i.Keyframe)
	if e != nil {
		return -2
	}
	runtime.Gosched()
	return 1
}
func bool32(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

//go:wasmexport gd_native_visual_copy_v3
func nativeVisualCopyV3(id, p, n, meta uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	m := buf(meta, 88)
	if !ok || m == nil || n > 80<<20 || n > 0 && p == meta {
		return -1
	}
	dst, valid := optionalBuf(p, n)
	if !valid {
		return -1
	}
	clear(m)
	i, e := s.CopyVisualV3(dst)
	if errors.Is(e, host.ErrVisualPending) {
		return 0
	}
	if e != nil && !errors.Is(e, io.ErrShortBuffer) {
		return -1
	}
	binary.LittleEndian.PutUint64(m, i.Sequence)
	for j, v := range []uint32{uint32(i.Mode), uint32(i.Width), uint32(i.Height), uint32(i.Stride), bool32(i.Reset), uint32(i.Bytes), uint32(i.RegionX), uint32(i.RegionY), uint32(i.RegionWidth), uint32(i.RegionHeight), uint32(i.FrameBytes), uint32(i.VideoBytes)} {
		binary.LittleEndian.PutUint32(m[8+j*4:], v)
	}
	writeCodecMeta(m[56:], i.Codec, i.ConfigBytes, i.DataBytes, i.TimeScale, i.PTS, i.Keyframe)
	if e != nil {
		return -2
	}
	runtime.Gosched()
	return 1
}
