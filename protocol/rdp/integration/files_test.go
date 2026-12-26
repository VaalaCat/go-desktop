package integration_test

import (
	"bytes"
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	files "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
	"image"
	"image/png"
	"net"
	"os"
	"testing"
	"time"
)

func TestRealRDPFileClipboard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	fromServer := bytes.Repeat([]byte("godesktop-host-文件\n"), 4096)
	fromClient := bytes.Repeat([]byte("godesktop-client-数据\n"), 2048)
	exchange := files.NewFileExchange()
	if e := exchange.SetFiles([]files.OfferedFile{{FileInfo: files.FileInfo{Name: "host.txt", Size: int64(len(fromServer))}, Reader: bytes.NewReader(fromServer)}}); e != nil {
		t.Fatal(e)
	}
	d, e := memory.New(gfxFixture(t, 1))
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	cfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: cfg, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return errors.New("fixture auth")
		}
		return nil
	}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, FileClipboard: func(context.Context, *server.ConnInfo) (*files.FileExchange, error) { return exchange, nil }})
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		conn, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(ctx, conn)
		}
		done <- e
	}()
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	c, e := client.Connect(ctx, conn, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 640, Height: 360, EnableClipboard: true, EnableFileClipboard: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	var last *frame.Buffer
	until := func(check func() bool) {
		t.Helper()
		for !check() {
			if ctx.Err() != nil {
				t.Fatal("timed out")
			}
			f, e := c.ReadFrame(30 * time.Millisecond)
			if e != nil && !errors.Is(e, client.ErrNoUpdate) {
				t.Fatal(e)
			}
			if f.Buffer != nil && os.Getenv("GO_DESKTOP_RDP_FILE_SCREENSHOT") != "" {
				last = f.Buffer.Clone()
			}
		}
	}
	until(func() bool { x, _, e := c.ClipboardFormats(); return e == nil && x.Files })
	manifest, e := c.RequestClipboardFiles()
	if e != nil {
		t.Fatal(e)
	}
	var list client.FileListResult
	until(func() bool {
		select {
		case list = <-manifest:
			return true
		default:
			return false
		}
	})
	if list.Err != nil || len(list.Files) != 1 || list.Files[0].Name != "host.txt" || list.Files[0].Size != int64(len(fromServer)) {
		t.Fatalf("manifest: %+v", list)
	}
	var got []byte
	for pos := 0; pos < len(fromServer); {
		chunk, e := c.ReadClipboardFile(list.Sequence, 0, int64(pos), 8192)
		if e != nil {
			t.Fatal(e)
		}
		var r client.FileChunkResult
		until(func() bool {
			select {
			case r = <-chunk:
				return true
			default:
				return false
			}
		})
		if r.Err != nil || len(r.Data) == 0 {
			t.Fatal(r.Err)
		}
		got = append(got, r.Data...)
		pos += len(r.Data)
	}
	if !bytes.Equal(got, fromServer) {
		t.Fatal("host file bytes differ")
	}

	// Start a second copy of A and pause after exactly one chunk.
	paused, e := c.ReadClipboardFile(list.Sequence, 0, 0, 8192)
	if e != nil {
		t.Fatal(e)
	}
	var first client.FileChunkResult
	until(func() bool {
		select {
		case first = <-paused:
			return true
		default:
			return false
		}
	})
	if first.Err != nil || !bytes.Equal(first.Data, fromServer[:8192]) {
		t.Fatal("paused transfer prefix mismatch", first.Err)
	}
	// Files are not locked by this implementation. An old manifest must fail
	// cleanly after a new clipboard generation, even with the same filename.
	if e = exchange.SetFiles(nil); e != nil {
		t.Fatal(e)
	}
	until(func() bool {
		f, _, err := c.ClipboardFormats()
		return err == nil && f.Sequence > list.Sequence && !f.Files
	})
	bData := bytes.Repeat([]byte("different-content"), int(len(fromServer)/len("different-content"))+1)[:len(fromServer)]
	if e = exchange.SetFiles([]files.OfferedFile{{FileInfo: files.FileInfo{Name: "host.txt", Size: int64(len(bData))}, Reader: bytes.NewReader(bData)}}); e != nil {
		t.Fatal(e)
	}
	until(func() bool {
		f, _, err := c.ClipboardFormats()
		return err == nil && f.Sequence > list.Sequence && f.Files
	})
	if _, e = c.ReadClipboardFile(list.Sequence, 0, 8192, 8192); !errors.Is(e, files.ErrOfferChanged) {
		t.Fatalf("old same-name clipboard generation: %v", e)
	}
	m2, e := c.RequestClipboardFiles()
	if e != nil {
		t.Fatal(e)
	}
	var next client.FileListResult
	until(func() bool {
		select {
		case next = <-m2:
			return true
		default:
			return false
		}
	})
	if next.Err != nil || next.Sequence == list.Sequence || len(next.Files) != 1 || next.Files[0].Name != "host.txt" {
		t.Fatalf("new offer: %+v", next)
	}
	bChunk, e := c.ReadClipboardFile(next.Sequence, 0, 0, 8192)
	if e != nil {
		t.Fatal(e)
	}
	var replacement client.FileChunkResult
	until(func() bool {
		select {
		case replacement = <-bChunk:
			return true
		default:
			return false
		}
	})
	if replacement.Err != nil || !bytes.Equal(replacement.Data, bData[:8192]) {
		t.Fatal("replacement data does not match new manifest", replacement.Err)
	}
	if e = c.SetClipboardFiles([]files.OfferedFile{{FileInfo: files.FileInfo{Name: "客户端.txt", Size: int64(len(fromClient))}, Reader: bytes.NewReader(fromClient)}}); e != nil {
		t.Fatal(e)
	}
	var remote files.FileManifest
	until(func() bool { remote, _, e = exchange.RemoteFiles(); return e == nil && len(remote.Files) == 1 })
	if remote.Files[0].Name != "客户端.txt" || remote.Files[0].Size != int64(len(fromClient)) {
		t.Fatal(remote)
	}
	recv := make(chan error, 1)
	var received []byte
	go func() {
		size, e := exchange.RemoteSize(ctx, remote.Sequence, 0)
		if e != nil || size != int64(len(fromClient)) {
			recv <- errors.New("size mismatch")
			return
		}
		for pos := 0; pos < len(fromClient); {
			b, e := exchange.ReadRemote(ctx, remote.Sequence, 0, int64(pos), 4096)
			if e != nil {
				recv <- e
				return
			}
			received = append(received, b...)
			pos += len(b)
		}
		recv <- nil
	}()
	until(func() bool {
		select {
		case e = <-recv:
			if e != nil {
				t.Fatal(e)
			}
			return true
		default:
			return false
		}
	})
	if !bytes.Equal(received, fromClient) {
		t.Fatal("peer file bytes differ")
	}
	if path := os.Getenv("GO_DESKTOP_RDP_FILE_SCREENSHOT"); path != "" {
		if last == nil {
			t.Fatal("no actual display update during file transfer")
		}
		img := image.NewRGBA(last.Bounds())
		for i := 0; i < len(last.Pix); i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = last.Pix[i+2], last.Pix[i+1], last.Pix[i], 255
		}
		f, e := os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		e = png.Encode(f, img)
		f.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("server still open")
	}
	t.Logf("PASS actual standard CLIPRDR file lists and range streams over TLS, both directions %d + %d bytes; no filesystem access", len(fromServer), len(fromClient))
}
