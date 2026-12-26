// Package cliprdr's file support is a bounded, host-owned CLIPRDR
// byte-stream adapter. File metadata is never a filesystem path authority.
package cliprdr

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	wire "github.com/gen2brain/rdp/cliprdr"
)

const (
	MaxFiles           = 256
	MaxFileChunk       = 1 << 20
	MaxFileBytes int64 = 1 << 40
)

var ErrFileOffer = errors.New("rdp cliprdr: invalid or unavailable file offer")

// FileInfo is a display-only relative name, never a local destination.
type FileInfo struct {
	Name      string
	Size      int64
	Dir       bool
	WriteTime time.Time
}

// OfferedFile is owned by the host, including the lifetime of Reader.
// Reads are bounded ranges; the SDK never opens Name on disk.
type OfferedFile struct {
	FileInfo
	Reader io.ReaderAt
}

func safeName(name string) bool {
	if !utf8.ValidString(name) || len(utf16.Encode([]rune(name))) > 259 || name == "" || strings.ContainsAny(name, ":*?\"<>|") {
		return false
	}
	name = strings.ReplaceAll(name, "\\", "/")
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") {
			return false
		}
		for _, r := range part {
			if unicode.IsControl(r) {
				return false
			}
		}
		base, _, _ := strings.Cut(strings.ToUpper(part), ".")
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || ((strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && len(base) == 4 && base[3] >= '1' && base[3] <= '9') {
			return false
		}
	}
	return true
}
func validateInfos(in []FileInfo, allowUnknown bool) error {
	if len(in) == 0 || len(in) > MaxFiles {
		return ErrFileOffer
	}
	seen := map[string]bool{}
	var total int64
	for _, f := range in {
		key := strings.ToLower(strings.ReplaceAll(f.Name, "\\", "/"))
		if !safeName(f.Name) || seen[key] || f.Size > MaxFileBytes || f.Size < 0 && (!allowUnknown || f.Size != -1) || f.Dir && f.Size > 0 {
			return ErrFileOffer
		}
		seen[key] = true
		if f.Size > 0 {
			if f.Size > MaxFileBytes-total {
				return ErrFileOffer
			}
			total += f.Size
		}
	}
	return nil
}
func ValidateFiles(in []OfferedFile) error {
	infos := make([]FileInfo, len(in))
	for i, f := range in {
		infos[i] = f.FileInfo
		if !f.Dir && f.Reader == nil {
			return ErrFileOffer
		}
	}
	return validateInfos(infos, false)
}
func EncodeFileList(in []OfferedFile) ([]byte, error) {
	if e := ValidateFiles(in); e != nil {
		return nil, e
	}
	files := make([]wire.FileDescriptor, len(in))
	for i, f := range in {
		files[i] = wire.FileDescriptor{Name: strings.ReplaceAll(f.Name, "/", "\\"), Size: f.Size, Dir: f.Dir, WriteTime: f.WriteTime}
	}
	return wire.BuildFileGroupDescriptor(files), nil
}
func DecodeFileList(data []byte) ([]FileInfo, error) {
	if len(data) < 4 {
		return nil, ErrFileOffer
	}
	count := binary.LittleEndian.Uint32(data)
	if count == 0 || count > MaxFiles || len(data) != 4+int(count)*592 {
		return nil, ErrFileOffer
	}
	files, e := wire.ParseFileGroupDescriptor(data)
	if e != nil || len(files) != int(count) {
		return nil, ErrFileOffer
	}
	out := make([]FileInfo, len(files))
	for i, f := range files {
		out[i] = FileInfo{Name: strings.ReplaceAll(f.Name, "\\", "/"), Size: f.Size, Dir: f.Dir, WriteTime: f.WriteTime}
	}
	if e = validateInfos(out, true); e != nil {
		return nil, e
	}
	return out, nil
}

// ReadRange reads exactly one bounded, explicitly offered file range.
func ReadRange(files []OfferedFile, index int, offset int64, length int) ([]byte, error) {
	if index < 0 || index >= len(files) || offset < 0 || length < 0 || length > MaxFileChunk {
		return nil, ErrFileOffer
	}
	f := files[index]
	if f.Dir || f.Reader == nil || f.Size < 0 || offset > f.Size {
		return nil, ErrFileOffer
	}
	n := int(min(int64(length), f.Size-offset))
	out := make([]byte, n)
	got, e := f.Reader.ReadAt(out, offset)
	if got != n || e != nil && !errors.Is(e, io.EOF) {
		return nil, fmt.Errorf("%w: short or failed range", ErrFileOffer)
	}
	return out, nil
}
