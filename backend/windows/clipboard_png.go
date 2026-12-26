package windows

import (
	"encoding/binary"
	"github.com/VaalaCat/go-desktop/desktop"
	"hash/crc32"
)

// Clipboard global memory allocation sizes may include alignment padding.
// Parse chunk boundaries to return the exact complete PNG through IEND.
func trimPNG(data []byte) ([]byte, error) {
	if len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		return nil, desktop.ErrInvalidClipboard
	}
	for i := 8; i+12 <= len(data); {
		n := uint64(binary.BigEndian.Uint32(data[i:]))
		if n > uint64(len(data)-i-12) {
			break
		}
		end := i + 12 + int(n)
		if crc32.ChecksumIEEE(data[i+4:end-4]) != binary.BigEndian.Uint32(data[end-4:end]) {
			return nil, desktop.ErrInvalidClipboard
		}
		if string(data[i+4:i+8]) == "IEND" && n == 0 {
			return data[:end], nil
		}
		i = end
	}
	return nil, desktop.ErrInvalidClipboard
}
