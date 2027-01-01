//go:build wasip1 && wasm

package main

import (
	"encoding/binary"
	"errors"
	"io"
	"runtime"

	native "github.com/VaalaCat/go-desktop/protocol/session"
	host "github.com/VaalaCat/go-desktop/protocol/session/host"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

//go:wasmexport gd_native_extended_client_create
func nativeExtendedClientCreate(capacity, max, trusted, flags, mode, codecs, extensions uint32) uint32 {
	if capacity > queue.MaxCapacity || max > 16*1024*1024 || trusted != 1 || flags&^uint32(0xc7) != 0 || mode > 3 || codecs > 31 || extensions == 0 || extensions > 31 || len(sessions) >= 8 {
		return 0
	}
	opt := nativeFlags(flags)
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
	return registerNative(host.NewExtendedClient(int(capacity), int(max), true, host.VisualClientMode(mode), opt))
}

//go:wasmexport gd_native_extension_features
func nativeExtensionFeatures(id uint32) uint32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok {
		return 0
	}
	f := s.ExtensionFeatures()
	var out uint32
	if f.Has(native.FeatureFileClipboard) {
		out |= 1
	}
	if f.Has(native.FeatureSemantic) {
		out |= 2
	}
	if f.Has(native.FeatureSemanticActions) {
		out |= 4
	}
	if f.Has(native.FeatureVirtualOutputs) {
		out |= 8
	}
	if f.Has(native.FeatureVirtualOutputManagement) {
		out |= 16
	}
	return out
}

//go:wasmexport gd_native_extension_begin
func nativeExtensionBegin(id, jp, jn, dp, dn uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok || jn == 0 || jn > native.MaxControlBytes || dn > native.MaxFileChunk {
		return -1
	}
	j := buf(jp, jn)
	d, valid := optionalBuf(dp, dn)
	if j == nil || !valid {
		return -1
	}
	if e := s.BeginExtensionJSON(j, d); e != nil {
		return -2
	}
	runtime.Gosched()
	return 0
}
func extOverlap(a, an, b, bn uint32) bool {
	return an != 0 && bn != 0 && uint64(a) < uint64(b)+uint64(bn) && uint64(b) < uint64(a)+uint64(an)
}

//go:wasmexport gd_native_extension_copy
func nativeExtensionCopy(id, jp, jn, dp, dn, info uint32) int32 {
	s, ok := sessions[id].(*nativeWASISession)
	if !ok || jn > host.MaxExtensionMetadata || dn > native.MaxFileChunk || extOverlap(jp, jn, dp, dn) || extOverlap(jp, jn, info, 8) || extOverlap(dp, dn, info, 8) {
		return -1
	}
	j, jok := optionalBuf(jp, jn)
	d, dok := optionalBuf(dp, dn)
	m := buf(info, 8)
	if !jok || !dok || m == nil {
		return -1
	}
	clear(m)
	a, b, e := s.CopyExtension(j, d)
	if errors.Is(e, host.ErrExtensionPending) {
		return 0
	}
	if e != nil && !errors.Is(e, io.ErrShortBuffer) {
		return -1
	}
	binary.LittleEndian.PutUint32(m, uint32(a))
	binary.LittleEndian.PutUint32(m[4:], uint32(b))
	if e != nil {
		return -2
	}
	runtime.Gosched()
	return 1
}
