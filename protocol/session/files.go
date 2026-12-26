package session

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxFileChunk                = 64 << 10
	FileChunkHeader             = 20
	MaxClipboardFiles           = 64
	MaxFileNameBytes            = 255
	MaxClipboardFileBytes int64 = 64 << 30
	MaxFileOfferBytes           = MaxControlBytes
)

var (
	ErrFileUnauthorized = errors.New("session: file clipboard operation not authorized")
	ErrFileStale        = errors.New("session: stale file clipboard generation")
	ErrFileBusy         = errors.New("session: file upload already active")
	ErrFileLimit        = errors.New("session: file clipboard size or range limit")
	ErrFileIncomplete   = errors.New("session: incomplete file upload")
	ErrFileIO           = errors.New("session: file clipboard provider I/O failed")
)

// FileEntry.Name is a display name, never a path. The recipient independently
// chooses a destination; the SDK does not open, create or interpret files.
type FileEntry struct {
	Name string
	Size int64
}

// FileOffer identifies one immutable manifest. Generation zero and an empty
// manifest mean no published offer. File indices are zero-based.
type FileOffer struct {
	Generation uint64
	Files      []FileEntry
}

func validFileName(s string) bool {
	if len(s) == 0 || len(s) > MaxFileNameBytes || !utf8.ValidString(s) || strings.TrimSpace(s) != s || s == "." || s == ".." || strings.HasSuffix(s, ".") {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || strings.ContainsRune(`<>:"/\|?*`, r) {
			return false
		}
	}
	// Avoid common Windows aliases even though this is a display-only name.
	base, _, _ := strings.Cut(s, ".")
	base = strings.ToUpper(strings.TrimSpace(base))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len(base) >= 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		switch base[3:] {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return false
		}
	}
	return true
}
func validateFileEntries(files []FileEntry) error {
	if len(files) == 0 || len(files) > MaxClipboardFiles {
		return ErrFileLimit
	}
	var total int64
	bytes := 12
	for i, f := range files {
		if !validFileName(f.Name) {
			return ErrProtocol
		}
		for j := 0; j < i; j++ {
			if strings.EqualFold(f.Name, files[j].Name) {
				return ErrProtocol
			}
		}
		if f.Size < 0 || f.Size > MaxClipboardFileBytes-total {
			return ErrFileLimit
		}
		total += f.Size
		bytes += 10 + len(f.Name)
		if bytes > MaxFileOfferBytes {
			return ErrFileLimit
		}
	}
	return nil
}
func (o FileOffer) clone() FileOffer {
	return FileOffer{Generation: o.Generation, Files: append([]FileEntry(nil), o.Files...)}
}
func (o FileOffer) Validate() error {
	if o.Generation == 0 {
		if len(o.Files) == 0 {
			return nil
		}
		return ErrProtocol
	}
	return validateFileEntries(o.Files)
}

// FileSource reuses a caller-owned immutable ReaderAt; ownership is not
// transferred. It must return exactly a requested in-range block or an
// error. For cancellation-sensitive providers, implement ReadAtContext
// in addition to io.ReaderAt. Plain ReaderAt cannot be interrupted in Go.
type FileSource struct {
	Entry  FileEntry
	Reader io.ReaderAt
}
type ContextReaderAt interface {
	ReadAtContext(context.Context, []byte, int64) (int, error)
}

// FileSink is caller-owned staging storage returned only after explicit
// authorization. Write receives a borrowed block and must not retain it.
// Commit publishes the staged transfer atomically according to caller policy.
// Abort discards it (also called after a failed Commit). Implementations must
// honor context cancellation and keep Abort bounded; SDK performs no file I/O.
type FileSink interface {
	WriteFileChunk(context.Context, int, int64, []byte) error
	Commit(context.Context) error
	Abort()
}

// FileAcceptFunc makes the destination policy decision for the entire
// manifest. Never derive a filesystem path from FileEntry.Name in the SDK;
// the receiving host chooses and protects all destinations.
type FileAcceptFunc func(context.Context, FileOffer) (FileSink, error)

type FileClipboardOptions struct {
	AllowDownload bool
	AcceptUpload  FileAcceptFunc // nil forbids uploads
}
type fileUpload struct {
	offer    FileOffer
	sink     FileSink
	received []int64
}

// FileClipboard is an explicitly enabled, host-owned exchange for one
// active Server connection. Concurrent peer bindings are rejected (BindPeer).
// Publishing/revoking can occur concurrently with a peer read; the upload
// worker serializes receiving operations.
type FileClipboard struct {
	opt      FileClipboardOptions
	mu       sync.Mutex // published immutable offer and generation counter
	next     uint64
	offer    FileOffer
	sources  []FileSource
	peer     atomic.Bool
	uploadMu sync.Mutex
	upload   *fileUpload
}

func NewFileClipboard(o FileClipboardOptions) *FileClipboard { return &FileClipboard{opt: o} }
func (f *FileClipboard) Enabled() bool {
	return f != nil && (f.opt.AllowDownload || f.opt.AcceptUpload != nil)
}

// BindPeer enforces one active peer per exchange, even if the caller attaches
// it to multiple concurrent Server objects. The server releases with ResetPeer.
func (f *FileClipboard) BindPeer() error {
	if !f.Enabled() {
		return ErrFileUnauthorized
	}
	if !f.peer.CompareAndSwap(false, true) {
		return ErrFileBusy
	}
	return nil
}

func (f *FileClipboard) nextLocked() (uint64, error) {
	if f.next == ^uint64(0) {
		return 0, ErrFileLimit
	}
	f.next++
	return f.next, nil
}
func sourcesManifest(sources []FileSource) ([]FileEntry, error) {
	if len(sources) == 0 || len(sources) > MaxClipboardFiles {
		return nil, ErrFileLimit
	}
	entries := make([]FileEntry, len(sources))
	for i, s := range sources {
		entries[i] = s.Entry
		if s.Reader == nil && s.Entry.Size != 0 {
			return nil, ErrProtocol
		}
	}
	return entries, validateFileEntries(entries)
}

// Publish is the host's explicit authorization of the exact source manifest.
// It replaces the previous generation only after complete validation.
func (f *FileClipboard) Publish(sources []FileSource) (FileOffer, error) {
	if f == nil || !f.opt.AllowDownload {
		return FileOffer{}, ErrFileUnauthorized
	}
	entries, e := sourcesManifest(sources)
	if e != nil {
		return FileOffer{}, e
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g, e := f.nextLocked()
	if e != nil {
		return FileOffer{}, e
	}
	f.offer = FileOffer{Generation: g, Files: entries}
	f.sources = append([]FileSource(nil), sources...)
	return f.offer.clone(), nil
}

// Revoke removes the published manifest immediately; old generation requests
// fail, even across a new connection. It does not close caller-owned readers.
func (f *FileClipboard) Revoke() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.offer = FileOffer{}
	f.sources = nil
	f.mu.Unlock()
}
func (f *FileClipboard) published() (FileOffer, error) {
	if f == nil || !f.opt.AllowDownload {
		return FileOffer{}, ErrFileUnauthorized
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.offer.clone(), nil
}
func readFileSource(ctx context.Context, src FileSource, p []byte, off int64) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if off < 0 || len(p) == 0 || len(p) > MaxFileChunk || off > src.Entry.Size || int64(len(p)) > src.Entry.Size-off || src.Reader == nil {
		return ErrFileLimit
	}
	var n int
	var e error
	if cr, ok := src.Reader.(ContextReaderAt); ok {
		n, e = cr.ReadAtContext(ctx, p, off)
	} else {
		n, e = src.Reader.ReadAt(p, off)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if n != len(p) || e != nil && !errors.Is(e, io.EOF) {
		return ErrFileIO
	}
	return nil
}
func (f *FileClipboard) read(ctx context.Context, g uint64, index int, off int64, size int) ([]byte, error) {
	if f == nil || !f.opt.AllowDownload {
		return nil, ErrFileUnauthorized
	}
	if g == 0 || index < 0 || size < 1 || size > MaxFileChunk || off < 0 {
		return nil, ErrFileLimit
	}
	f.mu.Lock()
	if f.offer.Generation != g {
		f.mu.Unlock()
		return nil, ErrFileStale
	}
	if index >= len(f.sources) {
		f.mu.Unlock()
		return nil, ErrFileLimit
	}
	src := f.sources[index]
	f.mu.Unlock()
	if off > src.Entry.Size || int64(size) > src.Entry.Size-off {
		return nil, ErrFileLimit
	}
	b := make([]byte, size)
	if e := readFileSource(ctx, src, b, off); e != nil {
		return nil, e
	}
	f.mu.Lock()
	stale := f.offer.Generation != g
	f.mu.Unlock()
	if stale {
		return nil, ErrFileStale
	}
	return b, nil
}
func (f *FileClipboard) begin(ctx context.Context, entries []FileEntry) (uint64, error) {
	if f == nil || f.opt.AcceptUpload == nil {
		return 0, ErrFileUnauthorized
	}
	if e := validateFileEntries(entries); e != nil {
		return 0, e
	}
	f.uploadMu.Lock()
	defer f.uploadMu.Unlock()
	if f.upload != nil {
		return 0, ErrFileBusy
	}
	if e := ctx.Err(); e != nil {
		return 0, e
	}
	f.mu.Lock()
	g, e := f.nextLocked()
	f.mu.Unlock()
	if e != nil {
		return 0, e
	}
	offer := FileOffer{Generation: g, Files: append([]FileEntry(nil), entries...)}
	sink, e := f.opt.AcceptUpload(ctx, offer.clone())
	if e != nil || sink == nil || ctx.Err() != nil {
		if sink != nil {
			sink.Abort()
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, ErrFileUnauthorized // never expose callback-local filesystem details
	}
	f.upload = &fileUpload{offer: offer, sink: sink, received: make([]int64, len(entries))}
	return g, nil
}
func (f *FileClipboard) abortLocked() {
	if f.upload != nil {
		u := f.upload
		f.upload = nil
		u.sink.Abort()
	}
}

// ResetPeer discards staged upload state on disconnect. The explicitly
// published source offer remains intact for a later authorized peer.
func (f *FileClipboard) ResetPeer() {
	if f == nil {
		return
	}
	f.uploadMu.Lock()
	defer f.uploadMu.Unlock()
	f.abortLocked()
	f.peer.Store(false)
}
func (f *FileClipboard) write(ctx context.Context, g uint64, index int, off int64, p []byte) error {
	if f == nil || f.opt.AcceptUpload == nil {
		return ErrFileUnauthorized
	}
	f.uploadMu.Lock()
	defer f.uploadMu.Unlock()
	u := f.upload
	if u == nil || g == 0 || u.offer.Generation != g {
		return ErrFileStale
	}
	if index < 0 || index >= len(u.received) || off != u.received[index] || len(p) == 0 || len(p) > MaxFileChunk || int64(len(p)) > u.offer.Files[index].Size-off {
		return ErrFileLimit
	}
	if e := ctx.Err(); e != nil {
		f.abortLocked()
		return e
	}
	if e := u.sink.WriteFileChunk(ctx, index, off, p); e != nil {
		f.abortLocked()
		return ErrFileIO
	}
	if e := ctx.Err(); e != nil {
		f.abortLocked()
		return e
	}
	u.received[index] += int64(len(p))
	return nil
}
func (f *FileClipboard) finish(ctx context.Context, g uint64) error {
	if f == nil || f.opt.AcceptUpload == nil {
		return ErrFileUnauthorized
	}
	f.uploadMu.Lock()
	defer f.uploadMu.Unlock()
	u := f.upload
	if u == nil || g == 0 || u.offer.Generation != g {
		return ErrFileStale
	}
	for i, n := range u.received {
		if n != u.offer.Files[i].Size {
			return ErrFileIncomplete
		}
	}
	if e := ctx.Err(); e != nil {
		f.abortLocked()
		return e
	}
	if e := u.sink.Commit(ctx); e != nil {
		f.abortLocked()
		return ErrFileIO
	}
	// Commit success is definitive even if the wire ack cannot be delivered.
	// Never attempt to undo a successful caller-owned commit.
	f.upload = nil
	return nil
}
func (f *FileClipboard) abort(g uint64) error {
	if f == nil || f.opt.AcceptUpload == nil {
		return ErrFileUnauthorized
	}
	f.uploadMu.Lock()
	defer f.uploadMu.Unlock()
	if f.upload == nil || g == 0 || f.upload.offer.Generation != g {
		return ErrFileStale
	}
	f.abortLocked()
	return nil
}

// Wire manifest: gen:u64, count:u32, repeated size:u64 + nameLen:u16 + UTF-8.
// A put offer has gen=0 and nonempty entries. No serialized file-system paths.
func encodeFileOffer(o FileOffer, proposed bool) ([]byte, error) {
	if proposed {
		if o.Generation != 0 {
			return nil, ErrProtocol
		}
		if e := validateFileEntries(o.Files); e != nil {
			return nil, e
		}
	} else if e := o.Validate(); e != nil {
		return nil, e
	}
	n := 12
	for _, f := range o.Files {
		n += 10 + len(f.Name)
	}
	b := make([]byte, n)
	binary.BigEndian.PutUint64(b, o.Generation)
	binary.BigEndian.PutUint32(b[8:], uint32(len(o.Files)))
	at := 12
	for _, f := range o.Files {
		binary.BigEndian.PutUint64(b[at:], uint64(f.Size))
		binary.BigEndian.PutUint16(b[at+8:], uint16(len(f.Name)))
		copy(b[at+10:], f.Name)
		at += 10 + len(f.Name)
	}
	return b, nil
}
func decodeFileOffer(b []byte, proposed bool) (FileOffer, error) {
	if len(b) < 12 || len(b) > MaxFileOfferBytes {
		return FileOffer{}, ErrProtocol
	}
	g := binary.BigEndian.Uint64(b)
	count := binary.BigEndian.Uint32(b[8:])
	if count > MaxClipboardFiles {
		return FileOffer{}, ErrFileLimit
	}
	files := make([]FileEntry, 0, int(count))
	b = b[12:]
	for i := uint32(0); i < count; i++ {
		if len(b) < 10 {
			return FileOffer{}, ErrProtocol
		}
		sz := binary.BigEndian.Uint64(b)
		n := int(binary.BigEndian.Uint16(b[8:]))
		b = b[10:]
		if sz > uint64(MaxClipboardFileBytes) || n > MaxFileNameBytes || n > len(b) {
			return FileOffer{}, ErrFileLimit
		}
		files = append(files, FileEntry{Name: string(b[:n]), Size: int64(sz)})
		b = b[n:]
	}
	if len(b) != 0 {
		return FileOffer{}, ErrProtocol
	}
	o := FileOffer{Generation: g, Files: files}
	if proposed {
		if g != 0 {
			return FileOffer{}, ErrProtocol
		}
		if e := validateFileEntries(files); e != nil {
			return FileOffer{}, e
		}
	} else if e := o.Validate(); e != nil {
		return FileOffer{}, e
	}
	return o, nil
}
func fileChunkHeader(g uint64, index int, off int64, b []byte) error {
	if len(b) < FileChunkHeader || g == 0 || index < 0 || index >= MaxClipboardFiles || off < 0 || off > MaxClipboardFileBytes {
		return ErrFileLimit
	}
	binary.BigEndian.PutUint64(b, g)
	binary.BigEndian.PutUint32(b[8:], uint32(index))
	binary.BigEndian.PutUint64(b[12:], uint64(off))
	return nil
}
func parseFileChunkHeader(b []byte) (g uint64, index int, off int64, e error) {
	if len(b) < FileChunkHeader {
		return 0, 0, 0, ErrProtocol
	}
	g = binary.BigEndian.Uint64(b)
	i := binary.BigEndian.Uint32(b[8:])
	o := binary.BigEndian.Uint64(b[12:])
	if g == 0 || i >= MaxClipboardFiles || o > uint64(MaxClipboardFileBytes) {
		return 0, 0, 0, ErrFileLimit
	}
	return g, int(i), int64(o), nil
}
func generationBody(g uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, g)
	return b
}

func (s *Server) fileControl(ctx context.Context, n negotiation, m message) ([]byte, error) {
	f := s.Config.Files
	if !n.features.Has(FeatureFileClipboard) || !f.Enabled() {
		return nil, ErrUnsupported
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	switch m.k {
	case getFileOffer:
		if len(m.body) != 0 {
			return nil, ErrProtocol
		}
		offer, e := f.published()
		if e != nil {
			return nil, e
		}
		b, e := encodeFileOffer(offer, false)
		if e == nil && len(b) > n.limit {
			return nil, ErrFileLimit
		}
		return b, e
	case readFileChunk:
		if len(m.body) != FileChunkHeader+4 {
			return nil, ErrProtocol
		}
		g, i, o, e := parseFileChunkHeader(m.body)
		if e != nil {
			return nil, e
		}
		size := binary.BigEndian.Uint32(m.body[FileChunkHeader:])
		if size == 0 || size > uint32(min(n.limit, MaxFileChunk)) {
			return nil, ErrFileLimit
		}
		return f.read(ctx, g, i, o, int(size))
	case putFileOffer:
		offer, e := decodeFileOffer(m.body, true)
		if e != nil {
			return nil, e
		}
		g, e := f.begin(ctx, offer.Files)
		if e != nil {
			return nil, e
		}
		return generationBody(g), nil
	case putFileChunk:
		if len(m.body) <= FileChunkHeader || len(m.body) > MaxFileChunk+FileChunkHeader || len(m.body) > n.limit {
			return nil, ErrFileLimit
		}
		g, i, o, e := parseFileChunkHeader(m.body)
		if e != nil {
			return nil, e
		}
		return nil, f.write(ctx, g, i, o, m.body[FileChunkHeader:])
	case finishFileOffer, abortFileOffer:
		if len(m.body) != 8 {
			return nil, ErrProtocol
		}
		g := binary.BigEndian.Uint64(m.body)
		if m.k == finishFileOffer {
			return nil, f.finish(ctx, g)
		}
		return nil, f.abort(g)
	default:
		return nil, ErrProtocol
	}
}

func (c *Client) badFileResponse() error { c.finish(ErrProtocol); return ErrProtocol }

// FileOffer queries the server's explicitly published source manifest.
func (c *Client) FileOffer(ctx context.Context) (FileOffer, error) {
	b, e := c.call(ctx, FeatureFileClipboard, getFileOffer, nil)
	if e != nil {
		return FileOffer{}, e
	}
	offer, e := decodeFileOffer(b, false)
	if e != nil {
		return FileOffer{}, c.badFileResponse()
	}
	return offer, nil
}

// ReadFileChunk reads exactly one nonempty, bounded range from the selected
// offer generation. The caller explicitly chooses the range; no destination
// filesystem access occurs.
func (c *Client) ReadFileChunk(ctx context.Context, g uint64, index int, off int64, size int) ([]byte, error) {
	if size < 1 || size > min(MaxFileChunk, c.n.limit) || off < 0 || off > MaxClipboardFileBytes-int64(size) {
		return nil, ErrFileLimit
	}
	b := make([]byte, FileChunkHeader+4)
	if e := fileChunkHeader(g, index, off, b); e != nil {
		return nil, e
	}
	binary.BigEndian.PutUint32(b[FileChunkHeader:], uint32(size))
	out, e := c.call(ctx, FeatureFileClipboard, readFileChunk, b)
	if e != nil {
		return nil, e
	}
	if len(out) != size {
		return nil, c.badFileResponse()
	}
	return out, nil
}

// BeginFileUpload submits the caller's manifest for remote host approval.
// No local source is read by this operation.
func (c *Client) BeginFileUpload(ctx context.Context, entries []FileEntry) (FileOffer, error) {
	b, e := encodeFileOffer(FileOffer{Files: entries}, true)
	if e != nil {
		return FileOffer{}, e
	}
	out, e := c.call(ctx, FeatureFileClipboard, putFileOffer, b)
	if e != nil {
		return FileOffer{}, e
	}
	if len(out) != 8 || binary.BigEndian.Uint64(out) == 0 {
		return FileOffer{}, c.badFileResponse()
	}
	return FileOffer{Generation: binary.BigEndian.Uint64(out), Files: append([]FileEntry(nil), entries...)}, nil
}
func (c *Client) WriteFileChunk(ctx context.Context, g uint64, index int, off int64, chunk []byte) error {
	if len(chunk) == 0 || len(chunk) > min(MaxFileChunk, c.n.limit-FileChunkHeader) || off < 0 || off > MaxClipboardFileBytes-int64(len(chunk)) {
		return ErrFileLimit
	}
	b := make([]byte, FileChunkHeader+len(chunk))
	if e := fileChunkHeader(g, index, off, b); e != nil {
		return e
	}
	copy(b[FileChunkHeader:], chunk)
	out, e := c.call(ctx, FeatureFileClipboard, putFileChunk, b)
	if e != nil {
		return e
	}
	if len(out) != 0 {
		return c.badFileResponse()
	}
	return nil
}
func (c *Client) fileEnd(ctx context.Context, k kind, g uint64) error {
	if g == 0 {
		return ErrFileStale
	}
	out, e := c.call(ctx, FeatureFileClipboard, k, generationBody(g))
	if e != nil {
		return e
	}
	if len(out) != 0 {
		return c.badFileResponse()
	}
	return nil
}
func (c *Client) FinishFileUpload(ctx context.Context, g uint64) error {
	return c.fileEnd(ctx, finishFileOffer, g)
}
func (c *Client) AbortFileUpload(ctx context.Context, g uint64) error {
	return c.fileEnd(ctx, abortFileOffer, g)
}

// UploadFiles streams explicit local sources to the approved remote staging
// sink without reading anything before the offer is accepted. On an error,
// abort the transfer or close the session if cancellation left a request in
// flight. Caller-owned Readers are never closed.
func (c *Client) UploadFiles(ctx context.Context, sources []FileSource) error {
	entries, e := sourcesManifest(sources)
	if e != nil {
		return e
	}
	sources = append([]FileSource(nil), sources...)
	offer, e := c.BeginFileUpload(ctx, entries)
	if e != nil {
		return e
	}
	committed := false
	defer func() {
		if !committed {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if abortErr := c.AbortFileUpload(cleanup, offer.Generation); abortErr != nil && !errors.Is(abortErr, ErrFileStale) {
				// If another outstanding request or transport failure
				// prevents an explicit abort, closing releases staged state.
				_ = c.Close()
			}
		}
	}()
	size := min(MaxFileChunk, c.n.limit-FileChunkHeader)
	if size < 1 {
		return ErrFileLimit
	}
	buf := make([]byte, size)
	for i, src := range sources {
		for off := int64(0); off < src.Entry.Size; {
			n := int(min(int64(size), src.Entry.Size-off))
			if e = readFileSource(ctx, src, buf[:n], off); e != nil {
				return e
			}
			if e = c.WriteFileChunk(ctx, offer.Generation, i, off, buf[:n]); e != nil {
				return e
			}
			off += int64(n)
		}
	}
	if e = c.FinishFileUpload(ctx, offer.Generation); e != nil {
		return e
	}
	committed = true
	return nil
}

func equalFileOffers(a, b FileOffer) bool {
	if a.Generation != b.Generation || len(a.Files) != len(b.Files) {
		return false
	}
	for i := range a.Files {
		if a.Files[i] != b.Files[i] {
			return false
		}
	}
	return true
}

// DownloadFiles accepts one previously inspected manifest through an explicit
// caller policy, and streams to its staging sink. It checks that the offer
// has not changed before receiving and before committing. No destination
// path is taken from the wire or inferred by the SDK.
func (c *Client) DownloadFiles(ctx context.Context, offer FileOffer, accept FileAcceptFunc) error {
	if accept == nil {
		return ErrFileUnauthorized
	}
	if offer.Generation == 0 {
		return ErrFileStale
	}
	if e := offer.Validate(); e != nil {
		return e
	}
	offer = offer.clone()
	current, e := c.FileOffer(ctx)
	if e != nil {
		return e
	}
	if !equalFileOffers(offer, current) {
		return ErrFileStale
	}
	sink, e := accept(ctx, offer.clone())
	if e != nil || sink == nil {
		if sink != nil {
			sink.Abort()
		}
		return ErrFileUnauthorized
	}
	committed := false
	defer func() {
		if !committed {
			sink.Abort()
		}
	}()
	size := min(MaxFileChunk, c.n.limit)
	if size < 1 {
		return ErrFileLimit
	}
	for i, entry := range offer.Files {
		for off := int64(0); off < entry.Size; {
			n := int(min(int64(size), entry.Size-off))
			block, e := c.ReadFileChunk(ctx, offer.Generation, i, off, n)
			if e != nil {
				return e
			}
			if e = sink.WriteFileChunk(ctx, i, off, block); e != nil {
				return fmt.Errorf("%w: receiving sink", ErrFileIO)
			}
			off += int64(n)
		}
	}
	current, e = c.FileOffer(ctx)
	if e != nil {
		return e
	}
	if !equalFileOffers(current, offer) {
		return ErrFileStale
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if e = sink.Commit(ctx); e != nil {
		return ErrFileIO
	}
	committed = true
	return nil
}
