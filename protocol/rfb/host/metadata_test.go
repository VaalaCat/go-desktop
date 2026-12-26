package host

import (
	"bytes"
	"testing"
	"time"
)

func TestMetadataWithoutFrameCopy(t *testing.T) {
	opt := MetadataOptions{Cursor: true, Clipboard: true}
	server, e := NewServerWithOptions(127, 100000, 80, 60, true, opt)
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	client, e := NewClientWithOptions(127, 100000, true, opt)
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	var pendingAB, pendingBA []byte
	temp := make([]byte, 37)
	transfer := func(a, b *Session, p *[]byte) {
		if len(*p) == 0 {
			n := a.Drain(temp)
			*p = append((*p)[:0], temp[:n]...)
		}
		if len(*p) > 0 {
			n, err := b.Feed(*p)
			if n < 0 {
				t.Fatal(err)
			}
			*p = (*p)[n:]
		}
	}
	until := func(fn func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !fn() {
			transfer(server, client, &pendingAB)
			transfer(client, server, &pendingBA)
			if time.Now().After(deadline) {
				t.Fatal("metadata pump timed out")
			}
			time.Sleep(time.Millisecond)
		}
	}
	until(func() bool { return client.FrameInfo().Sequence != 0 })
	seq := client.FrameInfo().Sequence
	shape := bytes.Repeat([]byte{0, 120, 240, 255}, 4)
	if e = server.PublishCursor(shape, 2, 2, 10, 12, 1, 0, true); e != nil {
		t.Fatal(e)
	}
	until(func() bool { c, ok := client.Cursor(); return ok && c.Visible && c.Position.X == 10 })
	first, _ := client.Cursor()
	if !bytes.Equal(first.Shape.Pix, shape) || first.Hotspot.X != 1 {
		t.Fatal("incorrect cursor")
	}
	if e = server.PublishCursor(nil, 0, 0, 30, 32, 0, 0, true); e != nil {
		t.Fatal(e)
	}
	until(func() bool { c, _ := client.Cursor(); return c.Position.X == 30 })
	second, _ := client.Cursor()
	if first.ShapeID != second.ShapeID || first.Shape != second.Shape {
		t.Fatal("movement changed immutable shape")
	}
	if e = server.PublishClipboard("fixture 中文"); e != nil {
		t.Fatal(e)
	}
	until(func() bool { c, ok := client.Clipboard(); return ok && c.Content.Text == "fixture 中文" })
	if got := client.FrameInfo().Sequence; got != seq {
		t.Fatalf("metadata advanced framebuffer: %d -> %d", seq, got)
	}
}

func TestMetadataOptIn(t *testing.T) {
	s, e := NewServerWithOptions(127, 1000, 4, 4, true, MetadataOptions{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.PublishClipboard("disabled"); e == nil {
		t.Fatal("clipboard enabled by default")
	}
	if e = s.PublishCursor([]byte{0, 0, 0, 255}, 1, 1, 0, 0, 0, 0, true); e == nil {
		t.Fatal("cursor enabled by default")
	}
}

func TestDefaultConstructorClipboardDisabled(t *testing.T) {
	server, err := NewServer(127, 1000, 4, 4, true)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := server.PublishClipboard("not authorized"); err == nil {
		t.Fatal("default constructor enabled clipboard")
	}
}
