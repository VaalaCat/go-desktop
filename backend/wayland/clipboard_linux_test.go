//go:build linux && !android

package wayland

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"golang.org/x/sys/unix"
)

func TestClipboardFDCancellation(t *testing.T) {
	var fds [2]int
	if e := unix.Pipe2(fds[:], unix.O_CLOEXEC|unix.O_NONBLOCK); e != nil {
		t.Fatal(e)
	}
	defer unix.Close(fds[1])
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	budget := &atomic.Int64{}
	budget.Store(8)
	if _, e := clipRead(ctx, fds[0], budget); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	if _, e := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFD, 0); e != unix.EBADF {
		t.Fatal("read fd not closed", e)
	}
	if e := unix.Pipe2(fds[:], unix.O_CLOEXEC|unix.O_NONBLOCK); e != nil {
		t.Fatal(e)
	}
	defer unix.Close(fds[0])
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if e := clipWrite(ctx, fds[1], make([]byte, 1<<20)); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	if _, e := unix.FcntlInt(uintptr(fds[1]), unix.F_GETFD, 0); e != unix.EBADF {
		t.Fatal("write fd not closed", e)
	}
}
func TestHeadlessWLRootsClipboard(t *testing.T) {
	bin := os.Getenv("GO_DESKTOP_WLROOTS_FIXTURE")
	if bin == "" {
		t.Skip("requires disposable real wlroots data-control fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	socket := func() (*os.File, *wire) {
		pair, e := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if e != nil {
			t.Fatal(e)
		}
		server := os.NewFile(uintptr(pair[0]), "clipboard-server")
		client := os.NewFile(uintptr(pair[1]), "clipboard-client")
		conn, e := net.FileConn(client)
		client.Close()
		if e != nil {
			server.Close()
			t.Fatal(e)
		}
		return server, newWire(conn.(*net.UnixConn))
	}
	serverA, wA := socket()
	defer wA.close()
	serverB, wB := socket()
	defer wB.close()
	var log bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "clipboard")
	cmd.ExtraFiles = []*os.File{serverA, serverB}
	cmd.Stdout = &log
	cmd.Stderr = &log
	if e := cmd.Start(); e != nil {
		serverA.Close()
		serverB.Close()
		t.Fatal(e)
	}
	serverA.Close()
	serverB.Close()
	waited := false
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
			t.Log(log.String())
		}
	}()
	open := func(w *wire) *captured {
		r, e := discoverWire(ctx, Options{OpenTimeout: 3 * time.Second}, w)
		if e != nil {
			t.Fatal(e)
		}
		cb, e := newDataControlRegistry(ctx, r)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(cb.close)
		// Captured desktop's actual SDK clipboard entry point delegates to
		// this independent, authentic compositor data-control connection.
		return &captured{clipboard: cb}
	}
	a, b := open(wA), open(wB)
	if e := (&captured{}).SetClipboard(ctx, desktop.ClipboardContent{Text: "never"}); !errors.Is(e, desktop.ErrUnsupportedClipboard) {
		t.Fatal(e)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 256, 256))
	rand.New(rand.NewSource(27)).Read(img.Pix)
	var encoded bytes.Buffer
	if e := png.Encode(&encoded, img); e != nil {
		t.Fatal(e)
	}
	large := desktop.ClipboardContent{Text: strings.Repeat("中文😀", 20000), PNG: encoded.Bytes()}
	wait := func(d *captured, want desktop.ClipboardContent) desktop.ClipboardSnapshot {
		t.Helper()
		for {
			s, ch, e := d.ClipboardSnapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if s.Sequence > 0 && s.Content.Text == want.Text && bytes.Equal(s.Content.PNG, want.PNG) {
				return s
			}
			select {
			case <-ctx.Done():
				t.Fatalf("clipboard timeout, got %d text bytes/%d png bytes", len(s.Content.Text), len(s.Content.PNG))
			case <-ch:
			}
		}
	}
	if e := a.SetClipboard(ctx, large); e != nil {
		t.Fatal(e)
	}
	s := wait(b, large)
	wait(a, large)
	s.Content.PNG[0] ^= 255
	if copy := wait(b, large); copy.Sequence != s.Sequence {
		t.Fatal("mutated store")
	}
	if e := a.SetClipboard(ctx, large); e != nil {
		t.Fatal(e)
	}
	time.Sleep(150 * time.Millisecond)
	if same := wait(b, large); same.Sequence != s.Sequence {
		t.Fatal("duplicate notification")
	}
	back := desktop.ClipboardContent{Text: "returned 中文"}
	if e := b.SetClipboard(ctx, back); e != nil {
		t.Fatal(e)
	}
	wait(a, back)
	wait(b, back)
	b.clipboard.close()
	a.clipboard.close()
	if e := cmd.Wait(); e != nil {
		t.Fatalf("fixture: %v %s", e, log.String())
	}
	waited = true
	t.Logf("real wlroots clipboard: %d UTF-8 bytes + %d PNG bytes over SCM_RIGHTS, independent clients, reverse write and dedup; no host clipboard", len(large.Text), len(large.PNG))
}

// Optional real Provider.Open acceptance; only an explicitly disposable native
// compositor listening on a private temporary runtime directory. Never opens
// the user's WAYLAND_DISPLAY.
func TestHeadlessWLRootsProviderClipboard(t *testing.T) {
	bin := os.Getenv("GO_DESKTOP_WLROOTS_FIXTURE")
	if bin == "" || os.Getenv("GO_DESKTOP_WLROOTS_LISTEN_FIXTURE") != "1" {
		t.Skip("requires isolated Wayland socket fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := dir + "/godesktop-test"
	cmd := exec.CommandContext(ctx, bin, "socket")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+dir)
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	opt := Options{Display: path}
	for {
		if _, e := os.Stat(path); e == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("fixture socket unavailable")
		case <-time.After(20 * time.Millisecond):
		}
	}
	p := NewProvider(opt)
	caps, e := p.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if caps.Clipboard {
		t.Fatal("default clipboard unexpectedly enabled")
	}
	opt.AllowClipboard = true
	p = NewProvider(opt)
	caps, e = p.Capabilities(ctx)
	if e != nil || !caps.Clipboard {
		t.Fatal(caps, e)
	}
	desk, e := p.Open(ctx, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer desk.Close()
	if e = desk.(desktop.ClipboardSink).SetClipboard(ctx, desktop.ClipboardContent{Text: "native SDK 中文"}); e != nil {
		t.Fatal(e)
	}
	cb, e := newDataControl(ctx, opt)
	if e != nil {
		t.Fatal(e)
	}
	defer cb.close()
	for {
		s, ch, e := cb.store.Snapshot(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if s.Sequence != 0 && s.Content.Text == "native SDK 中文" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ch:
		}
	}
	if e = desk.Close(); e != nil {
		t.Fatal(e)
	}
	if _, _, e = desk.(desktop.ClipboardSource).ClipboardSnapshot(ctx); e == nil {
		t.Fatal("clipboard listener not closed with desktop")
	}
	t.Log("actual Provider.Open: disabled default, explicitly enabled capability, independent native clipboard connection and close verified")
}

func TestClipboardMIMEAndByteLimit(t *testing.T) {
	o := &clipOffer{mime: map[string]bool{"text/html": true, "text/uri-list": true}}
	if got := textMIME(o); got != "" {
		t.Fatal("non-whitelisted MIME selected", got)
	}
	o.mime["text/plain"] = true
	o.mime[mimeText] = true
	if got := textMIME(o); got != mimeText {
		t.Fatal(got)
	}
	var fds [2]int
	if e := unix.Pipe2(fds[:], unix.O_CLOEXEC|unix.O_NONBLOCK); e != nil {
		t.Fatal(e)
	}
	if _, e := unix.Write(fds[1], []byte("12345")); e != nil {
		t.Fatal(e)
	}
	unix.Close(fds[1])
	budget := &atomic.Int64{}
	budget.Store(4)
	if _, e := clipRead(context.Background(), fds[0], budget); !errors.Is(e, desktop.ErrInvalidClipboard) {
		t.Fatal(e)
	}
	// Don't trust an arbitrary descriptor as an outbound data pipe.
	path := t.TempDir() + "/sentinel"
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	fd, e := unix.Dup(int(f.Fd()))
	if e != nil {
		t.Fatal(e)
	}
	f.Close()
	(&dataControl{}).send(fd, []byte("never write a regular file"))
	if got, e := os.ReadFile(path); e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
	if _, e := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); e != unix.EBADF {
		t.Fatal("non-pipe FD not closed", e)
	}
}
