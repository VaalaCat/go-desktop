//go:build linux && !android

package portal

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

type clipAck struct {
	serial uint32
	ok     bool
}
type clipWrite struct {
	serial uint32
	data   []byte
	e      error
}
type fakeClipboard struct {
	mu     sync.Mutex
	values map[string][]byte
	reads  []string
	sets   [][]string
	writes chan clipWrite
	acks   chan clipAck
}

func (f *fakeClipboard) set(ctx context.Context, m []string) error {
	f.mu.Lock()
	f.sets = append(f.sets, append([]string(nil), m...))
	f.mu.Unlock()
	return ctx.Err()
}
func (f *fakeClipboard) read(ctx context.Context, m string) (int, error) {
	f.mu.Lock()
	f.reads = append(f.reads, m)
	v := bytes.Clone(f.values[m])
	f.mu.Unlock()
	var p [2]int
	if e := unix.Pipe2(p[:], unix.O_CLOEXEC); e != nil {
		return -1, e
	}
	go func() { _ = writeClipboardFD(ctx, p[1], v) }()
	return p[0], nil
}
func (f *fakeClipboard) write(ctx context.Context, serial uint32) (int, error) {
	var p [2]int
	if e := unix.Pipe2(p[:], unix.O_CLOEXEC); e != nil {
		return -1, e
	}
	// The portal receives the byte stream through pipe and closes when write FD
	// is closed; use independent context so caller cancellation after EOF does
	// not race the mock reader's final byte.
	receiver, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	go func() {
		defer cancel()
		data, e := readClipboardFD(receiver, p[0], desktop.MaxClipboardBytes)
		f.writes <- clipWrite{serial, data, e}
	}()
	return p[1], nil
}
func (f *fakeClipboard) done(_ context.Context, serial uint32, ok bool) error {
	f.acks <- clipAck{serial, ok}
	return nil
}
func clipPNG(t *testing.T) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 91, 57))
	for y := 0; y < 57; y++ {
		for x := 0; x < 91; x++ {
			im.SetRGBA(x, y, color.RGBA{uint8(x * 17), uint8(y * 13), uint8(x * y), 255})
		}
	}
	var b bytes.Buffer
	if e := png.Encode(&b, im); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func ownerSignal(h dbus.ObjectPath, self bool, m ...string) *dbus.Signal {
	return &dbus.Signal{Name: ifaceClipboard + ".SelectionOwnerChanged", Body: []any{h, map[string]dbus.Variant{"session_is_owner": dbus.MakeVariant(self), "mime_types": dbus.MakeVariant(m)}}}
}
func transferSignal(h dbus.ObjectPath, mime string, serial uint32) *dbus.Signal {
	return &dbus.Signal{Name: ifaceClipboard + ".SelectionTransfer", Body: []any{h, mime, serial}}
}
func TestClipboardFDStreamsAndOwnership(t *testing.T) {
	pngData := clipPNG(t)
	text := bytes.Repeat([]byte("你好 portal "), 18000)
	f := &fakeClipboard{values: map[string][]byte{mimeUTF8: text, mimePNG: pngData}, writes: make(chan clipWrite, 8), acks: make(chan clipAck, 8)}
	handle := dbus.ObjectPath("/org/freedesktop/portal/desktop/session/mock/clip")
	b := newClipboardAPI(f, handle)
	defer b.close()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	start, ch, e := b.snapshot(ctx)
	if e != nil || start.Sequence != 0 {
		t.Fatal(start, e)
	}
	b.signal(ownerSignal("/another/session", false, mimeUTF8))
	b.signal(ownerSignal(handle, false, mimePlain, mimeUTF8, mimePNG, "text/uri-list", "application/vnd.portal.filetransfer"))
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal("owner event did not publish")
	}
	got, ch, e := b.snapshot(ctx)
	if e != nil || got.Content.Text != string(text) || !bytes.Equal(got.Content.PNG, pngData) {
		t.Fatal("text/PNG read mismatch", e)
	}
	f.mu.Lock()
	reads := append([]string(nil), f.reads...)
	f.mu.Unlock()
	if len(reads) != 2 || reads[0] != mimeUTF8 || reads[1] != mimePNG {
		t.Fatalf("unsupported MIME read: %v", reads)
	}
	b.signal(ownerSignal(handle, false, mimeUTF8, mimePNG))
	// Wait until mock saw both repeated requests, then verify no echo event.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		n := len(f.reads)
		f.mu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-ch:
		t.Fatal("equal owner content generated echo")
	case <-time.After(50 * time.Millisecond):
	}
	outgoing := desktop.ClipboardContent{Text: "远端文本", PNG: bytes.Clone(pngData)}
	if e = b.set(ctx, outgoing); e != nil {
		t.Fatal(e)
	}
	outgoing.PNG[0] ^= 0xff // backend owns immutable copy
	local, echo, e := b.snapshot(ctx)
	if e != nil || local.Content.Text != "远端文本" || !bytes.Equal(local.Content.PNG, pngData) {
		t.Fatal("set content was not owned")
	}
	b.signal(ownerSignal(handle, true, mimeUTF8, mimePNG))
	select {
	case <-echo:
		t.Fatal("self owner echo")
	default:
	}
	b.signal(transferSignal(handle, mimeUTF8, 101))
	b.signal(transferSignal(handle, mimePNG, 102))
	b.signal(transferSignal(handle, "application/vnd.portal.filetransfer", 103))
	results := map[uint32][]byte{}
	for range 2 {
		select {
		case w := <-f.writes:
			if w.e != nil {
				t.Fatal(w.e)
			}
			results[w.serial] = w.data
		case <-ctx.Done():
			t.Fatal("write transfer missing")
		}
	}
	if string(results[101]) != "远端文本" || !bytes.Equal(results[102], pngData) {
		t.Fatal("write FD content mismatch")
	}
	ack := map[uint32]bool{}
	for range 3 {
		select {
		case a := <-f.acks:
			ack[a.serial] = a.ok
		case <-ctx.Done():
			t.Fatal("transfer acknowledgement missing")
		}
	}
	if !ack[101] || !ack[102] || ack[103] {
		t.Fatal("wrong transfer acknowledgements", ack)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) != 1 || len(f.sets[0]) != 3 {
		t.Fatal("advertised MIME scope", f.sets)
	}
}
func TestClipboardFDLimitAndCancellation(t *testing.T) {
	var p [2]int
	if e := unix.Pipe2(p[:], unix.O_CLOEXEC); e != nil {
		t.Fatal(e)
	}
	fd := p[0]
	if _, e := unix.Write(p[1], []byte("123456")); e != nil {
		t.Fatal(e)
	}
	_ = unix.Close(p[1])
	if _, e := readClipboardFD(context.Background(), fd, 4); !errors.Is(e, desktop.ErrInvalidClipboard) {
		t.Fatal(e)
	}
	if _, e := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); e != unix.EBADF {
		t.Fatal("oversized FD not closed", e)
	}
	if e := unix.Pipe2(p[:], unix.O_CLOEXEC); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	fd = p[0]
	if _, e := readClipboardFD(ctx, fd, 64); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	_ = unix.Close(p[1])
	if _, e := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); e != unix.EBADF {
		t.Fatal("canceled read FD not closed", e)
	}
	if e := unix.Pipe2(p[:], unix.O_CLOEXEC); e != nil {
		t.Fatal(e)
	}
	writeCtx, writeCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer writeCancel()
	fd = p[1]
	if e := writeClipboardFD(writeCtx, fd, bytes.Repeat([]byte{1}, 1<<20)); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("blocked write not canceled", e)
	}
	_ = unix.Close(p[0])
	if _, e := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); e != unix.EBADF {
		t.Fatal("canceled write FD not closed", e)
	}
}
func TestClipboardDisabled(t *testing.T) {
	d := &captured{}
	if _, _, e := d.ClipboardSnapshot(context.Background()); !errors.Is(e, desktop.ErrUnsupportedClipboard) {
		t.Fatal(e)
	}
	if e := d.SetClipboard(context.Background(), desktop.ClipboardContent{Text: "x"}); !errors.Is(e, desktop.ErrUnsupportedClipboard) {
		t.Fatal(e)
	}
}

func TestClipboardRejectNamedFileFD(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-clipboard.txt")
	if e := os.WriteFile(path, []byte("leave unchanged"), 0600); e != nil {
		t.Fatal(e)
	}
	fd, e := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = readClipboardFD(context.Background(), fd, 128); e == nil {
		t.Fatal("read arbitrary named file")
	}
	fd, e = unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if e != nil {
		t.Fatal(e)
	}
	if e = writeClipboardFD(context.Background(), fd, []byte("overwrite")); e == nil {
		t.Fatal("wrote arbitrary named file")
	}
	data, e := os.ReadFile(path)
	if e != nil || string(data) != "leave unchanged" {
		t.Fatal(data, e)
	}
}
