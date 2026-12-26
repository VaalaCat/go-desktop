package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
)

type fileTestSink struct {
	mu              sync.Mutex
	data            [][]byte
	commits, aborts int
	started         chan struct{}
	block           bool
	fail            bool
}

func newFileSink(files []FileEntry) *fileTestSink {
	return &fileTestSink{data: make([][]byte, len(files))}
}
func (s *fileTestSink) WriteFileChunk(ctx context.Context, index int, off int64, p []byte) error {
	if s.block {
		select {
		case s.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("secret local pathname /not-to-be-shared")
	}
	if index < 0 || index >= len(s.data) || off != int64(len(s.data[index])) {
		return fmt.Errorf("bad sink offset")
	}
	s.data[index] = append(s.data[index], p...)
	return nil
}
func (s *fileTestSink) Commit(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits++
	return nil
}
func (s *fileTestSink) Abort() { s.mu.Lock(); defer s.mu.Unlock(); s.aborts++ }
func (s *fileTestSink) status() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commits, s.aborts
}
func (s *fileTestSink) verify(t *testing.T, want [][]byte) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commits != 1 || s.aborts != 0 || len(s.data) != len(want) {
		t.Fatal("unexpected staging state", s.commits, s.aborts, len(s.data))
	}
	for i, p := range want {
		if !bytes.Equal(p, s.data[i]) {
			t.Fatalf("file %d mismatch %d %d", i, len(p), len(s.data[i]))
		}
	}
}
func startFilePeer(t *testing.T, server *Server, requested Features, limit int) (*Client, context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(ctx, fragmentedConn{a}) }()
	c, e := Connect(ctx, fragmentedConn{b}, ClientConfig{TrustedStream: true, Requested: requested, MaxPayload: limit})
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	var once sync.Once
	closePeer := func() {
		once.Do(func() {
			c.Close()
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("file session did not terminate")
			}
		})
	}
	t.Cleanup(closePeer)
	return c, ctx, closePeer
}
func fileServer(t *testing.T, f *FileClipboard) *Server {
	t.Helper()
	b, e := frame.New(16, 16, 0)
	if e != nil {
		t.Fatal(e)
	}
	m, e := memory.New(b)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { m.Close() })
	return NewServer(m, ServerConfig{TrustedStream: true, Files: f})
}
func fileData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*37 + i/257)
	}
	return b
}
func fileSources(files [][]byte) []FileSource {
	s := make([]FileSource, len(files))
	for i, p := range files {
		s[i] = FileSource{Entry: FileEntry{Name: fmt.Sprintf("测试-%d.bin", i), Size: int64(len(p))}, Reader: bytes.NewReader(p)}
	}
	return s
}
func TestFileClipboardRealBidirectional(t *testing.T) {
	download := [][]byte{fileData(2*MaxFileChunk + 11), {}, fileData(73)}
	upload := [][]byte{fileData(MaxFileChunk + 25), {}, fileData(17)}
	var receiver *fileTestSink
	var called atomic.Int32
	f := NewFileClipboard(FileClipboardOptions{AllowDownload: true, AcceptUpload: func(_ context.Context, o FileOffer) (FileSink, error) {
		called.Add(1)
		receiver = newFileSink(o.Files)
		return receiver, nil
	}})
	offer, e := f.Publish(fileSources(download))
	if e != nil {
		t.Fatal(e)
	}
	// Mutation of host-returned manifest cannot change the source metadata.
	changed := offer.clone()
	changed.Files[0].Name = "forged.txt"
	c, ctx, closePeer := startFilePeer(t, fileServer(t, f), FeatureFrames|FeatureFileClipboard, 2048)
	if !c.Features().Has(FeatureFileClipboard) {
		t.Fatal("feature missing")
	}
	got, e := c.FileOffer(ctx)
	if e != nil || !equalFileOffers(got, offer) {
		t.Fatal(got, e)
	}
	if e = c.DownloadFiles(ctx, changed, func(context.Context, FileOffer) (FileSink, error) { t.Fatal("forged offer accepted"); return nil, nil }); !errors.Is(e, ErrFileStale) {
		t.Fatal(e)
	}
	var local *fileTestSink
	e = c.DownloadFiles(ctx, got, func(_ context.Context, o FileOffer) (FileSink, error) {
		local = newFileSink(o.Files)
		o.Files[0].Name = "mutated"
		return local, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	local.verify(t, download)
	if e = c.UploadFiles(ctx, fileSources(upload)); e != nil {
		t.Fatal(e)
	}
	if called.Load() != 1 {
		t.Fatal("offer authorization count", called.Load())
	}
	receiver.verify(t, upload)
	// A file exchange never consumes visual credit.
	if _, e = c.NextFrame(ctx); e != nil {
		t.Fatal(e)
	}
	closePeer()
	if commits, aborts := receiver.status(); commits != 1 || aborts != 0 {
		t.Fatal(commits, aborts)
	}
}
func TestFileClipboardDefaultAndDirectionPermissions(t *testing.T) {
	disabled := fileServer(t, nil)
	c, ctx, _ := startFilePeer(t, disabled, FeatureFrames|FeatureFileClipboard, 0)
	if c.Features().Has(FeatureFileClipboard) {
		t.Fatal("disabled offer advertised")
	}
	if _, e := c.FileOffer(ctx); !errors.Is(e, ErrUnsupported) {
		t.Fatal(e)
	}
	readOnly := NewFileClipboard(FileClipboardOptions{AllowDownload: true})
	server := fileServer(t, readOnly)
	c, ctx, closePeer := startFilePeer(t, server, FeatureFrames, 0)
	if c.Features().Has(FeatureFileClipboard) {
		t.Fatal("default client negotiated files")
	}
	closePeer()
	c, ctx, _ = startFilePeer(t, server, FeatureFrames|FeatureFileClipboard, 0)
	o, e := c.FileOffer(ctx)
	if e != nil || o.Generation != 0 || len(o.Files) != 0 {
		t.Fatal(o, e)
	}
	if _, e = c.BeginFileUpload(ctx, []FileEntry{{"safe.bin", 1}}); !errors.Is(e, ErrFileUnauthorized) {
		t.Fatal(e)
	}
	deny := NewFileClipboard(FileClipboardOptions{AcceptUpload: func(context.Context, FileOffer) (FileSink, error) {
		return nil, errors.New("LEAK local /home/test/secret")
	}})
	c, ctx, _ = startFilePeer(t, fileServer(t, deny), FeatureFileClipboard, 0)
	if _, e = c.FileOffer(ctx); !errors.Is(e, ErrFileUnauthorized) {
		t.Fatal(e)
	}
	if _, e = c.BeginFileUpload(ctx, []FileEntry{{"safe.bin", 1}}); !errors.Is(e, ErrFileUnauthorized) || bytes.Contains([]byte(e.Error()), []byte("LEAK")) {
		t.Fatal(e)
	}
}
func TestFileClipboardGenerationAndSequentialRanges(t *testing.T) {
	var sinks []*fileTestSink
	f := NewFileClipboard(FileClipboardOptions{AllowDownload: true, AcceptUpload: func(_ context.Context, o FileOffer) (FileSink, error) {
		s := newFileSink(o.Files)
		sinks = append(sinks, s)
		return s, nil
	}})
	data := [][]byte{fileData(12)}
	offer, e := f.Publish(fileSources(data))
	if e != nil {
		t.Fatal(e)
	}
	server := fileServer(t, f)
	c, ctx, closePeer := startFilePeer(t, server, FeatureFrames|FeatureFileClipboard, 0)
	if b, e := c.ReadFileChunk(ctx, offer.Generation, 0, 3, 4); e != nil || !bytes.Equal(b, data[0][3:7]) {
		t.Fatal(b, e)
	}
	if _, e = c.ReadFileChunk(ctx, offer.Generation, 0, 11, 2); !errors.Is(e, ErrFileLimit) {
		t.Fatal(e)
	}
	other, e := f.Publish(fileSources(data))
	if e != nil || other.Generation == offer.Generation {
		t.Fatal(other, e)
	}
	if _, e = c.ReadFileChunk(ctx, offer.Generation, 0, 0, 1); !errors.Is(e, ErrFileStale) {
		t.Fatal(e)
	}
	f.Revoke()
	if _, e = c.ReadFileChunk(ctx, other.Generation, 0, 0, 1); !errors.Is(e, ErrFileStale) {
		t.Fatal(e)
	}
	offer, e = f.Publish(fileSources(data))
	if e != nil {
		t.Fatal(e)
	}
	up, e := c.BeginFileUpload(ctx, []FileEntry{{"one.bin", 4}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.BeginFileUpload(ctx, []FileEntry{{"two.bin", 4}}); !errors.Is(e, ErrFileBusy) {
		t.Fatal(e)
	}
	if e = c.WriteFileChunk(ctx, up.Generation+1, 0, 0, []byte{1}); !errors.Is(e, ErrFileStale) {
		t.Fatal(e)
	}
	if e = c.WriteFileChunk(ctx, up.Generation, 0, 1, []byte{1}); !errors.Is(e, ErrFileLimit) {
		t.Fatal(e)
	}
	if e = c.WriteFileChunk(ctx, up.Generation, 0, 0, []byte{1, 2}); e != nil {
		t.Fatal(e)
	}
	if e = c.WriteFileChunk(ctx, up.Generation, 0, 0, []byte{1, 2}); !errors.Is(e, ErrFileLimit) {
		t.Fatal(e)
	}
	if e = c.FinishFileUpload(ctx, up.Generation); !errors.Is(e, ErrFileIncomplete) {
		t.Fatal(e)
	}
	if commits, aborts := sinks[0].status(); commits != 0 || aborts != 0 {
		t.Fatal(commits, aborts)
	}
	if e = c.AbortFileUpload(ctx, up.Generation); e != nil {
		t.Fatal(e)
	}
	if commits, aborts := sinks[0].status(); commits != 0 || aborts != 1 {
		t.Fatal(commits, aborts)
	}
	up, e = c.BeginFileUpload(ctx, []FileEntry{{"three.bin", 1}})
	if e != nil {
		t.Fatal(e)
	}
	closePeer()
	if commits, aborts := sinks[1].status(); commits != 0 || aborts != 1 {
		t.Fatal(commits, aborts)
	}
	c, ctx, _ = startFilePeer(t, server, FeatureFrames|FeatureFileClipboard, 0)
	if e = c.WriteFileChunk(ctx, up.Generation, 0, 0, []byte{1}); !errors.Is(e, ErrFileStale) {
		t.Fatal(e)
	}
	if got, e := c.FileOffer(ctx); e != nil || !equalFileOffers(got, offer) {
		t.Fatal("disconnect erased host offer", got, e)
	}
}
func TestFileClipboardInvalidMetadataAndRawWire(t *testing.T) {
	bad := []string{"", "..", ".", "../x", "/x", "x\\y", "C:x", "x:ads", "a\x00b", "\u202Eevil.txt", "x.", "   ", "x ", "CON.txt", "NUL", "LPT1.bin", "a|b", string([]byte{0xff})}
	for _, name := range bad {
		if e := validateFileEntries([]FileEntry{{name, 0}}); e == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	for _, entries := range [][]FileEntry{{{"A.txt", 0}, {"a.TXT", 1}}, {{"x", -1}}, {{"x", MaxClipboardFileBytes}, {"y", 1}}} {
		if e := validateFileEntries(entries); e == nil {
			t.Fatal(entries)
		}
	}
	var callbacks atomic.Int32
	f := NewFileClipboard(FileClipboardOptions{AcceptUpload: func(context.Context, FileOffer) (FileSink, error) { callbacks.Add(1); return nil, ErrFileUnauthorized }})
	c, ctx, _ := startFilePeer(t, fileServer(t, f), FeatureFileClipboard, 0)
	valid, e := encodeFileOffer(FileOffer{Files: []FileEntry{{"safe", 10}}}, true)
	if e != nil {
		t.Fatal(e)
	}
	mutations := [][]byte{nil, valid[:9], append(bytes.Clone(valid), 0), bytes.Clone(valid), bytes.Clone(valid), bytes.Clone(valid), bytes.Clone(valid)}
	binary.BigEndian.PutUint32(mutations[3][8:], 0xffffffff)
	binary.BigEndian.PutUint64(mutations[4], 1) // nonzero proposed gen
	binary.BigEndian.PutUint64(mutations[5][12:], ^uint64(0))
	copy(mutations[6][22:], []byte("../x"))
	for i, b := range mutations {
		if _, e = c.call(ctx, FeatureFileClipboard, putFileOffer, b); e == nil {
			t.Fatal("accepted wire mutation", i)
		}
	}
	if callbacks.Load() != 0 {
		t.Fatal("malformed metadata reached authorization callback")
	}
}

type contextFileReader struct {
	started chan struct{}
	release chan struct{}
}

func (*contextFileReader) ReadAt([]byte, int64) (int, error) { return 0, io.ErrUnexpectedEOF }
func (r *contextFileReader) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	select {
	case r.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-r.release:
		for i := range p {
			p[i] = 42
		}
		return len(p), nil
	}
}
func TestFileClipboardReadRevokeAndIndependentFrameLane(t *testing.T) {
	reader := &contextFileReader{started: make(chan struct{}, 1), release: make(chan struct{})}
	f := NewFileClipboard(FileClipboardOptions{AllowDownload: true})
	o, e := f.Publish([]FileSource{{Entry: FileEntry{"data", 32}, Reader: reader}})
	if e != nil {
		t.Fatal(e)
	}
	c, ctx, _ := startFilePeer(t, fileServer(t, f), FeatureFrames|FeatureFileClipboard, 0)
	done := make(chan error, 1)
	go func() { _, e := c.ReadFileChunk(ctx, o.Generation, 0, 0, 10); done <- e }()
	select {
	case <-reader.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// The host's slow source does not occupy control or frame credit.
	if _, e = c.NextFrame(ctx); e != nil {
		t.Fatal(e)
	}
	f.Revoke()
	close(reader.release)
	select {
	case e = <-done:
		if !errors.Is(e, ErrFileStale) {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
func TestFileClipboardCanceledWriteAborts(t *testing.T) {
	sink := &fileTestSink{data: make([][]byte, 1), started: make(chan struct{}, 1), block: true}
	f := NewFileClipboard(FileClipboardOptions{AcceptUpload: func(context.Context, FileOffer) (FileSink, error) { return sink, nil }})
	c, ctx, closePeer := startFilePeer(t, fileServer(t, f), FeatureFileClipboard, 0)
	o, e := c.BeginFileUpload(ctx, []FileEntry{{"file", 4}})
	if e != nil {
		t.Fatal(e)
	}
	q, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.WriteFileChunk(q, o.Generation, 0, 0, []byte{1, 2, 3, 4}) }()
	select {
	case <-sink.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	select {
	case e = <-done:
		if !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	closePeer()
	if commits, aborts := sink.status(); commits != 0 || aborts != 1 {
		t.Fatal(commits, aborts)
	}
}
func TestFileClipboardSinglePeerBinding(t *testing.T) {
	sink := &fileTestSink{data: make([][]byte, 1)}
	f := NewFileClipboard(FileClipboardOptions{AcceptUpload: func(context.Context, FileOffer) (FileSink, error) { return sink, nil }})
	s1, s2 := fileServer(t, f), fileServer(t, f)
	c, ctx, closePeer := startFilePeer(t, s1, FeatureFileClipboard, 0)
	offer, e := c.BeginFileUpload(ctx, []FileEntry{{"test.bin", 2}})
	if e != nil {
		t.Fatal(e)
	}
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- s2.ServeConn(ctx, fragmentedConn{a}) }()
	if other, e := Connect(ctx, fragmentedConn{b}, ClientConfig{TrustedStream: true, Requested: FeatureFileClipboard}); e == nil {
		other.Close()
		t.Fatal("concurrent peer bound same file clipboard")
	}
	select {
	case e := <-done:
		if !errors.Is(e, ErrFileBusy) {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if e = c.WriteFileChunk(ctx, offer.Generation, 0, 0, []byte{1, 2}); e != nil {
		t.Fatal("foreign peer interfered", e)
	}
	if e = c.FinishFileUpload(ctx, offer.Generation); e != nil {
		t.Fatal(e)
	}
	sink.verify(t, [][]byte{{1, 2}})
	closePeer()
	// The first connection released its binding.
	_, _, _ = startFilePeer(t, s2, FeatureFileClipboard, 0)
}
func TestFileClipboardSinkFailureAbortsAndSanitizes(t *testing.T) {
	sink := &fileTestSink{data: make([][]byte, 1), fail: true}
	f := NewFileClipboard(FileClipboardOptions{AcceptUpload: func(context.Context, FileOffer) (FileSink, error) { return sink, nil }})
	c, ctx, _ := startFilePeer(t, fileServer(t, f), FeatureFileClipboard, 0)
	o, e := c.BeginFileUpload(ctx, []FileEntry{{"safe.bin", 1}})
	if e != nil {
		t.Fatal(e)
	}
	if e = c.WriteFileChunk(ctx, o.Generation, 0, 0, []byte{1}); e == nil || bytes.Contains([]byte(e.Error()), []byte("secret")) {
		t.Fatal(e)
	}
	if e = c.FinishFileUpload(ctx, o.Generation); !errors.Is(e, ErrFileStale) {
		t.Fatal(e)
	}
	if commits, aborts := sink.status(); commits != 0 || aborts != 1 {
		t.Fatal(commits, aborts)
	}
}
func TestFileClipboardUploadReadFailureAborts(t *testing.T) {
	sink := &fileTestSink{data: make([][]byte, 1)}
	f := NewFileClipboard(FileClipboardOptions{AcceptUpload: func(context.Context, FileOffer) (FileSink, error) { return sink, nil }})
	c, ctx, _ := startFilePeer(t, fileServer(t, f), FeatureFileClipboard, 0)
	// The host declared a longer immutable source than the reader can supply.
	e := c.UploadFiles(ctx, []FileSource{{Entry: FileEntry{"short.bin", 5}, Reader: bytes.NewReader([]byte{1, 2})}})
	if !errors.Is(e, ErrFileIO) {
		t.Fatal(e)
	}
	if commits, aborts := sink.status(); commits != 0 || aborts != 1 {
		t.Fatal(commits, aborts)
	}
}
