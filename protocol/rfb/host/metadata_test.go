package host

import (
	"bytes"
	"errors"
	"testing/synctest"

	"github.com/VaalaCat/go-desktop/transport/queue"
	"testing"
	"time"
)

func TestMetadataWithoutFrameCopy(t *testing.T) {
	synctest.Test(t, testMetadataWithoutFrameCopy)
}

func testMetadataWithoutFrameCopy(t *testing.T) {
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
	wake := make(chan struct{}, 1)
	notify := func() {
		// Status and transport are safe to inspect from a callback.
		client.State()
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	server.OnChange(notify)
	client.OnChange(notify)
	var pendingAB, pendingBA []byte
	temp := make([]byte, 37)
	transfer := func(a, b *Session, p *[]byte) bool {
		if len(*p) == 0 {
			n := a.Drain(temp)
			*p = append((*p)[:0], temp[:n]...)
		}
		if len(*p) == 0 {
			return false
		}
		n, err := b.Feed(*p)
		if err != nil && !errors.Is(err, queue.ErrFull) {
			t.Fatal(err)
		}
		*p = (*p)[n:]
		return n != 0
	}
	until := func(label string, fn func() bool) {
		t.Helper()
		deadline := time.NewTimer(time.Second)
		defer deadline.Stop()
		for !fn() {
			ab := transfer(server, client, &pendingAB)
			ba := transfer(client, server, &pendingBA)
			if !ab && !ba {
				select {
				case <-wake:
				case <-deadline.C:
					t.Fatalf("no notification for %s", label)
				}
			}
		}
	}
	until("ready and first frame", func() bool { st, _, _ := client.State(); return st == Ready && client.FrameInfo().Sequence != 0 })
	seq := client.FrameInfo().Sequence
	shape := bytes.Repeat([]byte{0, 120, 240, 255}, 4)
	if e = server.PublishCursor(shape, 2, 2, 10, 12, 1, 0, true); e != nil {
		t.Fatal(e)
	}
	until("cursor shape", func() bool { c, ok := client.Cursor(); return ok && c.Visible && c.Position.X == 10 })
	first, _ := client.Cursor()
	if !bytes.Equal(first.Shape.Pix, shape) || first.Hotspot.X != 1 {
		t.Fatal("incorrect cursor")
	}
	if e = server.PublishCursor(nil, 0, 0, 30, 32, 0, 0, true); e != nil {
		t.Fatal(e)
	}
	until("cursor movement", func() bool { c, _ := client.Cursor(); return c.Position.X == 30 })
	second, _ := client.Cursor()
	if first.ShapeID != second.ShapeID || first.Shape != second.Shape {
		t.Fatal("movement changed immutable shape")
	}
	if e = server.PublishClipboard("fixture 中文"); e != nil {
		t.Fatal(e)
	}
	until("clipboard", func() bool { c, ok := client.Clipboard(); return ok && c.Content.Text == "fixture 中文" })
	if got := client.FrameInfo().Sequence; got != seq {
		t.Fatalf("metadata advanced framebuffer: %d -> %d", seq, got)
	}
	if err := client.SendInput(Key(97, true)); err != nil {
		t.Fatal(err)
	}
	until("server input", func() bool { e, ok := server.NextInput(); return ok && e.Keysym == 97 && e.Down })
	for transfer(server, client, &pendingAB) || transfer(client, server, &pendingBA) {
		synctest.Wait()
	}
	synctest.Wait()
	select {
	case <-wake:
	default:
	}
	time.Sleep(time.Second)
	select {
	case <-wake:
		t.Fatal("idle desktop woke the host")
	default:
	}
	// Block the protocol writer to isolate command dequeue from transport writes.
	server.OnChange(nil)
	if _, err := client.stream.Write(make([]byte, 127)); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	select {
	case <-wake:
	default:
	}
	if err := client.SendInput(Key(97, false)); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	select {
	case <-wake:
	default:
		t.Fatal("input dequeue did not wake client while transport output was blocked")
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
