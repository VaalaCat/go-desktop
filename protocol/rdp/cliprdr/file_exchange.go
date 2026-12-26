package cliprdr

import (
	"context"
	"encoding/binary"
	"net"
	"sync"
)

// FileRequest is a protocol adapter's host-independent range or size query.
type FileRequest struct {
	StreamID uint32
	Index    int
	Offset   int64
	Length   int
	SizeOnly bool
}
type FileManifest struct {
	Sequence uint64
	Files    []FileInfo
}
type fileWait struct {
	id         uint32
	generation uint64
	wanted     int
	sizeOnly   bool
	done       chan fileResponse
}
type fileResponse struct {
	data []byte
	err  error
}

// FileExchange is an explicit one-session file clipboard. It never touches
// filesystem paths. The host chooses files/ReaderAt and where received bytes go.
type FileExchange struct {
	mu      sync.Mutex
	local   FileManifest
	readers []OfferedFile
	remote  FileManifest
	changed chan struct{}
	sender  func(FileRequest) error
	pending *fileWait
	next    uint32
	closed  bool
}

func NewFileExchange() *FileExchange {
	return &FileExchange{local: FileManifest{Sequence: 1}, remote: FileManifest{Sequence: 1}, changed: make(chan struct{})}
}
func (e *FileExchange) SetFiles(files []OfferedFile) error {
	if len(files) > 0 {
		if err := ValidateFiles(files); err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return net.ErrClosed
	}
	e.local.Sequence++
	e.readers = append([]OfferedFile(nil), files...)
	e.local.Files = nil
	for _, f := range files {
		e.local.Files = append(e.local.Files, f.FileInfo)
	}
	return nil
}
func (e *FileExchange) LocalSequence() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.local.Sequence
}
func (e *FileExchange) LocalFiles() []OfferedFile {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]OfferedFile(nil), e.readers...)
}

// LocalOffer returns sequence and owned metadata together. ReaderAt
// objects remain host-owned and valid through the offer lifetime.
func (e *FileExchange) LocalOffer() (uint64, []OfferedFile) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.local.Sequence, append([]OfferedFile(nil), e.readers...)
}
func (e *FileExchange) RemoteFiles() (FileManifest, <-chan struct{}, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return FileManifest{}, nil, net.ErrClosed
	}
	return FileManifest{Sequence: e.remote.Sequence, Files: append([]FileInfo(nil), e.remote.Files...)}, e.changed, nil
}

// AttachWire binds a single authorized RDP connection. The adapter must call
// Close on disconnect, and PublishRemote for every format-list generation.
func (e *FileExchange) AttachWire(sender func(FileRequest) error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.sender != nil || sender == nil {
		return ErrFileOffer
	}
	e.sender = sender
	return nil
}
func (e *FileExchange) PublishRemote(files []FileInfo) error {
	if len(files) > 0 {
		if err := validateInfos(files, true); err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return net.ErrClosed
	}
	e.remote.Sequence++
	e.remote.Files = append([]FileInfo(nil), files...)
	close(e.changed)
	e.changed = make(chan struct{})
	if p := e.pending; p != nil {
		e.pending = nil
		p.done <- fileResponse{err: ErrOfferChanged}
	}
	return nil
}

// CompleteWire accepts one stream-ID-correlated response. Late/cancelled
// replies are ignored; the next request uses a different stream identifier.
func (e *FileExchange) CompleteWire(id uint32, data []byte, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pending
	if p == nil || p.id != id {
		return
	}
	e.pending = nil
	var err error
	if !ok || len(data) != p.wanted {
		err = ErrFileOffer
	}
	if p.generation != e.remote.Sequence {
		err = ErrOfferChanged
	}
	if err != nil {
		data = nil
	}
	p.done <- fileResponse{data: data, err: err}
}
func (e *FileExchange) request(ctx context.Context, seq uint64, index int, offset int64, n int, sizeOnly bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	if e.closed || e.sender == nil {
		e.mu.Unlock()
		return nil, net.ErrClosed
	}
	if seq != e.remote.Sequence {
		e.mu.Unlock()
		return nil, ErrOfferChanged
	}
	if e.pending != nil || index < 0 || index >= len(e.remote.Files) || e.remote.Files[index].Dir || offset < 0 || n < 1 || n > MaxFileChunk {
		e.mu.Unlock()
		return nil, ErrFileOffer
	}
	f := e.remote.Files[index]
	if !sizeOnly {
		if f.Size < 0 || offset > f.Size {
			e.mu.Unlock()
			return nil, ErrFileOffer
		}
		n = int(min(int64(n), f.Size-offset))
		if n == 0 {
			e.mu.Unlock()
			return []byte{}, nil
		}
	}
	if e.next == ^uint32(0) {
		e.mu.Unlock()
		return nil, ErrFileOffer
	}
	e.next++
	p := &fileWait{id: e.next, generation: seq, wanted: n, sizeOnly: sizeOnly, done: make(chan fileResponse, 1)}
	e.pending = p
	send := e.sender
	e.mu.Unlock()
	if err := send(FileRequest{StreamID: p.id, Index: index, Offset: offset, Length: n, SizeOnly: sizeOnly}); err != nil {
		e.mu.Lock()
		if e.pending == p {
			e.pending = nil
		}
		e.mu.Unlock()
		return nil, err
	}
	select {
	case r := <-p.done:
		return r.data, r.err
	case <-ctx.Done():
		e.mu.Lock()
		if e.pending == p {
			e.pending = nil
		}
		e.mu.Unlock()
		return nil, ctx.Err()
	}
}

// ReadRemote pulls a bounded chunk. Call from the host's own goroutine, not
// inside the RDP receive pump. No automatic downloads or writes.
func (e *FileExchange) ReadRemote(ctx context.Context, seq uint64, index int, offset int64, n int) ([]byte, error) {
	return e.request(ctx, seq, index, offset, n, false)
}
func (e *FileExchange) RemoteSize(ctx context.Context, seq uint64, index int) (int64, error) {
	data, err := e.request(ctx, seq, index, 0, 8, true)
	if err != nil {
		return 0, err
	}
	n := int64(binary.LittleEndian.Uint64(data))
	if n < 0 || n > MaxFileBytes {
		return 0, ErrFileOffer
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.remote.Sequence != seq {
		return 0, ErrOfferChanged
	}
	e.remote.Files[index].Size = n
	return n, nil
}
func (e *FileExchange) Close() error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	e.sender = nil
	e.readers = nil
	e.remote.Files = nil
	close(e.changed)
	if p := e.pending; p != nil {
		e.pending = nil
		p.done <- fileResponse{err: net.ErrClosed}
	}
	return nil
}
