package rdp

import (
	"encoding/binary"
	"testing"
)

func demandBitmap(width, height uint16) []byte {
	// ShareID, zero-length source, combined capabilities length, count+pad,
	// bitmap cap header and 24-byte body, optional session id.
	b := make([]byte, 8+4+4+24+4)
	le := binary.LittleEndian
	le.PutUint16(b[6:], 32)
	le.PutUint16(b[8:], 1)
	le.PutUint16(b[12:], 2)
	le.PutUint16(b[14:], 28)
	le.PutUint16(b[24:], width)
	le.PutUint16(b[26:], height)
	return b
}
func TestDemandActiveGeometry(t *testing.T) {
	c := &Client{width: 1920, height: 1080}
	b := demandBitmap(320, 240)
	if e := c.applyDemandActiveCapabilities(b); e != nil || c.width != 320 || c.height != 240 {
		t.Fatal(c.width, c.height, e)
	}
	for _, v := range [][]byte{b[:14], demandBitmap(0, 240), demandBitmap(65535, 65535)} {
		if e := c.applyDemandActiveCapabilities(v); e == nil || c.width != 320 || c.height != 240 {
			t.Fatal("invalid capability changed state", e)
		}
	}
}

func TestDemandActiveHorizontalWheel(t *testing.T) {
	c := &Client{}
	b := demandBitmap(640, 480)
	// Insert a bounded TS_INPUT_CAPABILITYSET before session-ID.
	payload := make([]byte, 88)
	binary.LittleEndian.PutUint16(payload, 13)
	binary.LittleEndian.PutUint16(payload[2:], 88)
	binary.LittleEndian.PutUint16(payload[4:], 0x0100)
	b = append(append(append([]byte{}, b[:len(b)-4]...), payload...), b[len(b)-4:]...)
	binary.LittleEndian.PutUint16(b[6:], 32+88)
	binary.LittleEndian.PutUint16(b[8:], 2)
	if err := c.applyDemandActiveCapabilities(b); err != nil || !c.HorizontalWheel() {
		t.Fatal(err)
	}
	if err := c.applyDemandActiveCapabilities(demandBitmap(640, 480)); err != nil || c.HorizontalWheel() {
		t.Fatal(err)
	}
}
