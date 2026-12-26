package client

import (
	"errors"
	"github.com/VaalaCat/go-desktop/desktop"
	safe "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	grdp "github.com/VaalaCat/go-desktop/protocol/rdp/internal/clientwire"
	"net"
	"strings"
)

type FileListResult struct {
	Sequence uint64
	Files    []safe.FileInfo
	Err      error
}
type FileChunkResult struct {
	Data []byte
	Err  error
}

func (s *clipboardState) finishFileList(r FileListResult) {
	if s.fileList != nil {
		s.fileList <- r
		close(s.fileList)
		s.fileList = nil
	}
}
func (s *clipboardState) finishFileChunk(r FileChunkResult) {
	if s.fileChunk != nil {
		s.fileChunk <- r
		close(s.fileChunk)
		s.fileChunk = nil
	}
}
func (c *Client) SetClipboardFiles(files []safe.OfferedFile) error {
	if len(files) > 0 {
		if err := safe.ValidateFiles(files); err != nil {
			return err
		}
	}
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	s := c.clipboard
	if s == nil || !s.allowFiles {
		return desktop.ErrUnsupportedClipboard
	}
	if s.closed {
		return net.ErrClosed
	}
	if !c.c.ClipboardReady() {
		return desktop.ErrUnsupportedClipboard
	}
	out := &grdp.Clipboard{}
	for _, f := range files {
		out.Files = append(out.Files, grdp.ClipboardFile{Name: strings.ReplaceAll(f.Name, "/", `\`), Size: f.Size, Dir: f.Dir, WriteTime: f.WriteTime, Content: f.Reader})
	}
	return c.c.SetClipboardData(out)
}
func (c *Client) RequestClipboardFiles() (<-chan FileListResult, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	s := c.clipboard
	if s == nil || !s.allowFiles || !s.formats.Files {
		return nil, desktop.ErrUnsupportedClipboard
	}
	if s.closed {
		return nil, net.ErrClosed
	}
	if s.pending != nil || s.fileList != nil {
		return nil, ErrClipboardBusy
	}
	generation := s.formats.Sequence
	out := make(chan FileListResult, 1)
	s.fileList = out
	err := c.c.ReadClipboard(grdp.ClipboardFormats{Files: true}, func(data *grdp.Clipboard, e error) {
		result := FileListResult{Sequence: generation, Err: e}
		if e == nil && s.formats.Sequence != generation {
			result.Err = safe.ErrOfferChanged
		}
		if result.Err == nil && data != nil {
			for _, v := range data.Files {
				result.Files = append(result.Files, safe.FileInfo{Name: v.Name, Size: v.Size, Dir: v.Dir, WriteTime: v.WriteTime})
			}
			if len(result.Files) == 0 {
				result.Err = safe.ErrFileOffer
			} else {
				s.remoteFiles = append([]safe.FileInfo(nil), result.Files...)
			}
		} else if result.Err == nil {
			result.Err = safe.ErrFileOffer
		}
		s.finishFileList(result)
	})
	if err != nil {
		s.finishFileList(FileListResult{Err: err})
		return nil, err
	}
	return out, nil
}

// ReadClipboardFile is explicit, bounded and asynchronous. Keep pumping
// ReadFrame; the returned bytes belong to caller, never written to disk.
func (c *Client) ReadClipboardFile(sequence uint64, index int, offset int64, size int) (<-chan FileChunkResult, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	s := c.clipboard
	if s == nil || !s.allowFiles {
		return nil, desktop.ErrUnsupportedClipboard
	}
	if s.closed {
		return nil, net.ErrClosed
	}
	if sequence != s.formats.Sequence {
		return nil, safe.ErrOfferChanged
	}
	if index < 0 || index >= len(s.remoteFiles) || offset < 0 || size < 1 || size > safe.MaxFileChunk || s.remoteFiles[index].Dir {
		return nil, safe.ErrFileOffer
	}
	f := s.remoteFiles[index]
	if f.Size < 0 || offset > f.Size {
		return nil, safe.ErrFileOffer
	}
	want := int(min(int64(size), f.Size-offset))
	if s.fileChunk != nil || s.fileSize != nil {
		return nil, ErrClipboardBusy
	}
	out := make(chan FileChunkResult, 1)
	s.fileChunk = out
	if want == 0 {
		s.finishFileChunk(FileChunkResult{Data: []byte{}})
		return out, nil
	}
	err := c.c.ReadClipboardFile(index, offset, want, func(data []byte, e error) {
		if s.formats.Sequence != sequence {
			e = errors.Join(e, safe.ErrOfferChanged)
		}
		if len(data) != want && e == nil {
			e = safe.ErrFileOffer
		}
		if e != nil {
			data = nil
		}
		s.finishFileChunk(FileChunkResult{Data: data, Err: e})
	})
	if err != nil {
		s.finishFileChunk(FileChunkResult{Err: err})
		return nil, err
	}
	return out, nil
}

type FileSizeResult struct {
	Size int64
	Err  error
}

// ClipboardFileSize explicitly queries the current remote file. For unknown
// descriptor sizes, resolve this before calling ReadClipboardFile.
func (c *Client) ClipboardFileSize(sequence uint64, index int) (<-chan FileSizeResult, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	s := c.clipboard
	if s == nil || !s.allowFiles {
		return nil, desktop.ErrUnsupportedClipboard
	}
	if s.closed {
		return nil, net.ErrClosed
	}
	if sequence != s.formats.Sequence {
		return nil, safe.ErrOfferChanged
	}
	if index < 0 || index >= len(s.remoteFiles) || s.remoteFiles[index].Dir {
		return nil, safe.ErrFileOffer
	}
	if s.fileChunk != nil || s.fileSize != nil {
		return nil, ErrClipboardBusy
	}
	out := make(chan FileSizeResult, 1)
	s.fileSize = out
	err := c.c.ClipboardFileSize(index, func(size int64, e error) {
		if s.formats.Sequence != sequence {
			e = errors.Join(e, safe.ErrOfferChanged)
		}
		if size < 0 || size > safe.MaxFileBytes {
			e = errors.Join(e, safe.ErrFileOffer)
		}
		if e == nil {
			s.remoteFiles[index].Size = size
		}
		s.finishFileSize(FileSizeResult{Size: size, Err: e})
	})
	if err != nil {
		s.finishFileSize(FileSizeResult{Err: err})
		return nil, err
	}
	return out, nil
}
func (s *clipboardState) finishFileSize(r FileSizeResult) {
	if s.fileSize != nil {
		s.fileSize <- r
		close(s.fileSize)
		s.fileSize = nil
	}
}
