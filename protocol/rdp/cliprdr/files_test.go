package cliprdr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

func TestBoundedFileListAndRanges(t *testing.T) {
	data := []byte("go-desktop 文件 fixture")
	files := []OfferedFile{{FileInfo: FileInfo{Name: "目录", Dir: true}}, {FileInfo: FileInfo{Name: "目录/test.txt", Size: int64(len(data))}, Reader: bytes.NewReader(data)}}
	list, e := EncodeFileList(files)
	if e != nil {
		t.Fatal(e)
	}
	got, e := DecodeFileList(list)
	if e != nil || len(got) != 2 || got[1].Name != "目录/test.txt" {
		t.Fatal(got, e)
	}
	b, e := ReadRange(files, 1, 2, 5)
	if e != nil || !bytes.Equal(b, data[2:7]) {
		t.Fatal(b, e)
	}
	for _, name := range []string{"../escape", "C:\\test", "/absolute", "dir/../test", "CON.txt", "dir//bad", "hidden. ", "bad\x00file"} {
		bad := []OfferedFile{{FileInfo: FileInfo{Name: name, Size: 1}, Reader: bytes.NewReader([]byte("x"))}}
		if _, e := EncodeFileList(bad); !errors.Is(e, ErrFileOffer) {
			t.Fatal("accepted unsafe name", name)
		}
	}
	binary.LittleEndian.PutUint32(list, MaxFiles+1)
	if _, e := DecodeFileList(list); e == nil {
		t.Fatal("malformed count")
	}
	if _, e := ReadRange(files, 1, 0, MaxFileChunk+1); e == nil {
		t.Fatal("large range accepted")
	}
}

func TestFileExchangeStaleAndBounded(t *testing.T) {
	e := NewFileExchange()
	defer e.Close()
	sent := make(chan FileRequest, 1)
	if err := e.AttachWire(func(r FileRequest) error { sent <- r; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := e.PublishRemote([]FileInfo{{Name: "hello.txt", Size: 10}}); err != nil {
		t.Fatal(err)
	}
	m, _, _ := e.RemoteFiles()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := e.ReadRemote(ctx, m.Sequence, 0, 0, 5); done <- err }()
	req := <-sent
	if err := e.PublishRemote([]FileInfo{{Name: "new.txt", Size: 10}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrOfferChanged) {
		t.Fatal("stale not rejected", err)
	}
	e.CompleteWire(req.StreamID, []byte("stale"), true)
	m, _, _ = e.RemoteFiles()
	go func() { _, err := e.ReadRemote(ctx, m.Sequence, 0, 0, 5); done <- err }()
	req2 := <-sent
	if req2.StreamID == req.StreamID {
		t.Fatal("reused stream ID")
	}
	e.CompleteWire(req.StreamID, []byte("stale"), true)
	e.CompleteWire(req2.StreamID, []byte("bad"), true)
	if err := <-done; !errors.Is(err, ErrFileOffer) {
		t.Fatal("short response accepted", err)
	}
}
