// SPDX-License-Identifier: BSD-3-Clause
package rdp

import (
	"encoding/binary"
	"fmt"
	"time"
)

// AVC420Encoder emits a complete Annex-B access unit synchronously.
type AVC420Encoder interface {
	Encode(*Frame, bool) ([]byte, error)
	Close() error
}

// AVC444Encoder emits luma and auxiliary Annex-B pictures from one encoder.
type AVC444Encoder interface {
	EncodePair(*Frame, bool) ([]byte, []byte, error)
	Close() error
}

const maxAVCWire = 16 << 20

func (g *gfxHandler) avcCodec() uint16 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.capsDone {
		return 0
	}
	return g.avcMode
}

func avc420Stream(w, h int, au []byte) ([]byte, error) {
	if w <= 0 || h <= 0 || w > 65535 || h > 65535 || len(au) == 0 || len(au) > maxAVCWire {
		return nil, fmt.Errorf("rdp: invalid AVC stream")
	}
	meta := &writer{}
	meta.u32(1)
	meta.u16(0)
	meta.u16(0)
	meta.u16(uint16(w))
	meta.u16(uint16(h))
	meta.u8(26)
	meta.u8(50)
	meta.bytes(au)
	return meta.b, nil
}
func avc444Stream(w, h int, main, aux []byte) ([]byte, error) {
	if len(main) == 0 || len(aux) == 0 || len(main) > maxAVCWire-len(aux) {
		return nil, fmt.Errorf("rdp: invalid AVC444 pair")
	}
	first, err := avc420Stream(w, h, main)
	if err != nil {
		return nil, err
	}
	second, err := avc420Stream(w, h, aux)
	if err != nil {
		return nil, err
	}
	payload := make([]byte, 4, 4+len(first)+len(second))
	// LC=0: main and auxiliary. Low 30 bits contain first complete metablk+AU length.
	binary.LittleEndian.PutUint32(payload, uint32(len(first)))
	payload = append(payload, first...)
	payload = append(payload, second...)
	return payload, nil
}

func (g *gfxHandler) sendAVC420(w, h int, au []byte) error {
	p, err := avc420Stream(w, h, au)
	if err != nil {
		return err
	}
	return g.sendAVC(w, h, gfxCodecAVC420, p)
}
func (g *gfxHandler) sendAVC444(w, h int, codec uint16, main, aux []byte) error {
	if codec != gfxCodecAVC444 && codec != gfxCodecAVC444v2 {
		return fmt.Errorf("rdp: unnegotiated AVC444 mode")
	}
	p, err := avc444Stream(w, h, main, aux)
	if err != nil {
		return err
	}
	return g.sendAVC(w, h, codec, p)
}

func (g *gfxHandler) sendAVC(w, h int, codec uint16, payload []byte) error {
	g.mu.Lock()
	id := g.nextFrame
	g.nextFrame++
	if !g.sentAny {
		g.sentAny, g.lastAckAt = true, time.Now()
		g.lastAcked = id - 1
	}
	g.mu.Unlock()
	start := &writer{}
	start.u32(gfxTimestamp(time.Now()))
	start.u32(id)
	rect := &writer{}
	rect.u16(gfxSurfaceID)
	rect.u16(codec)
	rect.u8(gfxPixelFormatXRGB)
	rect.u16(0)
	rect.u16(0)
	rect.u16(uint16(w))
	rect.u16(uint16(h))
	rect.u32(uint32(len(payload)))
	rect.bytes(payload)
	end := &writer{}
	end.u32(id)
	p := gfxPDU(gfxStartFrame, start.b)
	p = append(p, gfxPDU(gfxWireToSurface1, rect.b)...)
	p = append(p, gfxPDU(gfxEndFrame, end.b)...)
	g.mu.Lock()
	if g.sentAt == nil {
		g.sentAt = make(map[uint32]time.Time)
	}
	g.sentAt[id] = time.Now()
	g.stFrames++
	g.stBytes += len(p)
	g.mu.Unlock()
	return g.send(p)
}
