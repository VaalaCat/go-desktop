package main

import (
	"context"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestActualRFBCheckPNG(t *testing.T) {
	b, _ := frame.New(8, 5, 0)
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = 32, 70, 120, 255
	}
	source, e := memory.New(b)
	if e != nil {
		t.Fatal(e)
	}
	defer source.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	server := rfb.NewServer(source, rfb.ServerConfig{AllowNone: true, ReadOnly: true})
	go server.ServeConn(ctx, peer)
	c, e := rfb.Connect(ctx, conn, rfb.ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	dir := t.TempDir()
	a, e := capture(conn, c, dir, "first.png")
	if e != nil {
		t.Fatal(e)
	}
	b.Pix[2] = 200
	if e = source.Publish(b); e != nil {
		t.Fatal(e)
	}
	z, e := capture(conn, c, dir, "second.png")
	if e != nil {
		t.Fatal(e)
	}
	if a.SHA256 == z.SHA256 {
		t.Fatal("hash unchanged")
	}
	f, e := os.Open(filepath.Join(dir, "second.png"))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	im, e := png.Decode(f)
	if e != nil {
		t.Fatal(e)
	}
	r, g, bl, alpha := im.At(0, 0).RGBA()
	if r>>8 != 200 || g>>8 != 70 || bl>>8 != 32 || alpha>>8 != 255 {
		t.Fatalf("unexpected pixel %d %d %d %d", r>>8, g>>8, bl>>8, alpha>>8)
	}
}
