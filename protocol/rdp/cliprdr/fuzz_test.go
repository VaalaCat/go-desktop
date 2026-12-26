package cliprdr

import (
	"encoding/binary"
	wire "github.com/gen2brain/rdp/cliprdr"
	"testing"
)

func FuzzImageFormatData(f *testing.F) {
	f.Add(byte(PNG), []byte("not-a-png"))
	badDIB := make([]byte, 40)
	binary.LittleEndian.PutUint32(badDIB, 40)
	binary.LittleEndian.PutUint32(badDIB[4:], 1<<30)
	binary.LittleEndian.PutUint32(badDIB[8:], 1<<30)
	f.Add(byte(DIB), badDIB)
	f.Fuzz(func(t *testing.T, kind byte, data []byte) {
		if len(data) > MaxPDUBodyBytes {
			t.Skip()
		}
		_, _ = DecodeImage(ImageFormat(kind), data)
	})
}

func FuzzStrictOffer(f *testing.F) {
	f.Add(wire.BuildFormats([]wire.Format{{ID: 0xc1aa, Name: wire.FormatPNG}}, true), true)
	f.Add([]byte{2, 0, 0, 0, 255, 0, 0, 0}, false)
	f.Fuzz(func(t *testing.T, data []byte, long bool) {
		msg, e := parseStrict(data, MaxOfferBytes)
		if e == nil && msg.Type == wire.MsgFormatList && validFormatList(msg.Body, long) {
			_ = wire.ParseFormats(msg.Body, long, msg.Flags&wire.FlagAsciiNames != 0)
		}
	})
}
