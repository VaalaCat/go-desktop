//go:build linux

package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

func TestDirectSessionFixtureCreditsAndExactPixels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	first, e := frame.New(64, 64, 0)
	if e != nil {
		t.Fatal(e)
	}
	for i := 3; i < len(first.Pix); i += 4 {
		first.Pix[i] = 255
	}
	d, e := memory.New(first)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	tok := bytes.Repeat([]byte{42}, sessionFixtureTokenSize)
	path := filepath.Join(t.TempDir(), "pin")
	if e = os.WriteFile(path, tok, 0600); e != nil {
		t.Fatal(e)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	done := make(chan error, 1)
	go func() {
		got := make([]byte, len(tok))
		if _, e := io.ReadFull(b, got); e != nil {
			done <- e
			return
		}
		if !bytes.Equal(got, tok) {
			done <- session.ErrUntrusted
			return
		}
		done <- session.NewServer(d, session.ServerConfig{TrustedStream: true}).ServeConn(ctx, b)
	}()
	stream := &counter{Conn: a}
	sc, e := connectSession(ctx, stream, path)
	if e != nil {
		t.Fatal(e)
	}
	v := &viewer{ses: sc, stream: stream, sessionCtx: ctx}
	defer v.close()
	if e = v.request(first.Bounds(), false); e != nil {
		t.Fatal(e)
	}
	got, e := v.read()
	if e != nil || !exact(got, first) {
		t.Fatalf("initial exact: %v", e)
	}
	if e = v.request(first.Bounds(), true); e != nil {
		t.Fatal(e)
	}
	if e = v.request(first.Bounds(), true); e == nil {
		t.Fatal("duplicate pull accepted")
	}
	before := stream.read.Load()
	select {
	case <-v.sessionPending:
		t.Fatal("idle source generated frame despite pending credit")
	case <-time.After(20 * time.Millisecond):
	}
	if stream.read.Load() != before {
		t.Fatal("unexpected idle server bytes")
	}
	second := first.Clone()
	second.Pix[0] = 123
	if e = d.Publish(second); e != nil {
		t.Fatal(e)
	}
	got, e = v.read()
	if e != nil || !exact(got, second) {
		t.Fatalf("updated exact: %v", e)
	}
	if e = v.request(second.Bounds(), true); e != nil {
		t.Fatal(e)
	}
	v.close()
	select {
	case <-v.sessionPending:
	case <-ctx.Done():
		t.Fatal("abandoned pending credit leaked")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server didn't stop")
	}
}
