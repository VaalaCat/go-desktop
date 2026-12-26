package rdp

import (
	"encoding/binary"
	safe "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	wire "github.com/gen2brain/rdp/cliprdr"
)

func (cr *cliprdr) sendFileRequest(req safe.FileRequest) error {
	flags := uint32(wire.FileContentsRange)
	if req.SizeOnly {
		flags = wire.FileContentsSize
	}
	return cr.sendRaw(wire.BuildFileContentsRequest(wire.FileContentsRequest{StreamID: req.StreamID, Index: req.Index, Position: req.Offset, Size: uint32(req.Length), Flags: flags}))
}
func (cr *cliprdr) receiveFileResponse(body []byte, flags uint16) error {
	id, data, err := wire.ParseFileContentsResponse(body)
	if err != nil {
		return err
	}
	cr.files.CompleteWire(id, data, flags&cbResponseOK != 0)
	return nil
}
func (cr *cliprdr) serveFileRequest(body []byte) error {
	req, err := wire.ParseFileContentsRequest(body)
	if err != nil {
		return err
	}
	cr.mu.Lock()
	files := cr.offeredFiles
	if !cr.fileManifestServed {
		files = nil
	}
	cr.mu.Unlock()
	ok := false
	var data []byte
	if req.Index >= 0 && req.Index < len(files) && !files[req.Index].Dir {
		if req.Flags == wire.FileContentsSize && req.Size == 8 {
			data = binary.LittleEndian.AppendUint64(nil, uint64(files[req.Index].Size))
			ok = true
		}
		if req.Flags == wire.FileContentsRange && req.Size <= safe.MaxFileChunk {
			data, err = safe.ReadRange(files, req.Index, req.Position, int(req.Size))
			ok = err == nil
		}
	}
	return cr.sendRaw(wire.BuildFileContentsResponse(ok, req.StreamID, data))
}
