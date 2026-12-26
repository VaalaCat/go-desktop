package rfb

import (
	"context"
	"image"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
)

type clipboardFixture struct {
	*memory.Desktop
	mu sync.Mutex
	v  desktop.ClipboardSnapshot
	ch chan struct{}
}

func (f *clipboardFixture) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return desktop.ClipboardSnapshot{}, nil, e
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.v, f.ch, nil
}
func (f *clipboardFixture) SetClipboard(ctx context.Context, v desktop.ClipboardContent) error {
	if err := v.Validate(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.v.Sequence != 0 && clipEqual(v, f.v.Content) {
		return nil
	}
	f.v.Sequence++
	f.v.Content = v.Clone()
	close(f.ch)
	f.ch = make(chan struct{})
	return nil
}
func TestLegacyClipboardIndependentPush(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			d, e := memory.New(picture(32, 32))
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			f := &clipboardFixture{Desktop: d, ch: make(chan struct{})}
			if e = f.SetClipboard(ctx, desktop.ClipboardContent{Text: "déjà"}); e != nil {
				t.Fatal(e)
			}
			a, b := net.Pipe()
			go NewServer(f, ServerConfig{AllowNone: true, ReadOnly: true, AllowClipboard: enabled}).ServeConn(ctx, a)
			c, e := Connect(ctx, b, ClientConfig{AllowNone: true, EnableClipboard: true, DisableExtendedClipboard: true})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			// Reader waits for a framebuffer response, but clipboard delivery
			// does not depend on any outstanding request.
			reading := make(chan error, 1)
			go func() { _, e := c.ReadUpdate(); reading <- e }()
			wait := func(want string) {
				t.Helper()
				for {
					v, ch, e := c.ClipboardSnapshot(ctx)
					if e != nil {
						t.Fatal(e)
					}
					if v.Sequence != 0 && v.Content.Text == want {
						return
					}
					select {
					case <-ch:
					case <-ctx.Done():
						t.Fatal("clipboard not received", want, ctx.Err())
					}
				}
			}
			if enabled {
				wait("déjà")
				if e = f.SetClipboard(ctx, desktop.ClipboardContent{Text: "café"}); e != nil {
					t.Fatal(e)
				}
				wait("café")
				if e = c.SendInput(desktop.Event{Kind: desktop.Clipboard, Text: "olé"}); e != nil {
					t.Fatal(e)
				}
				for {
					v, ch, e := f.ClipboardSnapshot(ctx)
					if e != nil {
						t.Fatal(e)
					}
					if v.Content.Text == "olé" {
						break
					}
					select {
					case <-ch:
					case <-ctx.Done():
						t.Fatal("remote clipboard not set")
					}
				}
				// An unsupported Unicode local value must not corrupt the
				// existing viewer text or cause the server to disconnect.
				if e = f.SetClipboard(ctx, desktop.ClipboardContent{Text: "中文"}); e != nil {
					t.Fatal(e)
				}
				if e = f.SetClipboard(ctx, desktop.ClipboardContent{Text: "resync"}); e != nil {
					t.Fatal(e)
				}
				wait("resync")
			} else {
				if e = c.SendInput(desktop.Event{Kind: desktop.Clipboard, Text: "remote"}); e != nil {
					t.Fatal(e)
				}
				time.Sleep(40 * time.Millisecond)
				v, _, e := c.ClipboardSnapshot(ctx)
				if e != nil || v.Sequence != 0 {
					t.Fatalf("clipboard leaked with opt-out: %+v %v", v, e)
				}
				orig, _, e := f.ClipboardSnapshot(ctx)
				if e != nil || orig.Content.Text != "déjà" {
					t.Fatalf("clipboard write bypassed opt-in: %+v %v", orig, e)
				}
			}
			if e = c.Request(image.Rect(0, 0, 32, 32), false); e != nil {
				t.Fatal(e)
			}
			select {
			case e := <-reading:
				if e != nil {
					t.Fatal(e)
				}
			case <-ctx.Done():
				t.Fatal("framebuffer blocked")
			}
		})
	}
}
func TestCutTextEncoding(t *testing.T) {
	b, e := encodeCutText("olé", 3)
	if e != nil || string(b) != "ol\xe9" {
		t.Fatalf("Latin1 %x %v", b, e)
	}
	if v, e := decodeCutText(string(b)); e != nil || v != "olé" {
		t.Fatalf("decode %q %v", v, e)
	}
	if _, e = encodeCutText("中文", 8); e == nil {
		t.Fatal("non-Latin1 silently encoded")
	}

}
