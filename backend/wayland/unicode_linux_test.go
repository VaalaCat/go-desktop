//go:build linux && !android

package wayland

import (
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/desktop"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestUnicodeVirtualKeymapRealXKB(t *testing.T) {
	k, e := newKeyboard()
	if e != nil {
		t.Skipf("libxkbcommon unavailable: %v", e)
	}
	defer k.close()
	original := string(k.text)
	b, e := k.unicodeBatches("a中😀a")
	if e != nil || len(b) != 1 || len(b[0].keys) != 4 {
		t.Fatal(b, e)
	}
	if b[0].keys[0] != b[0].keys[3] || b[0].keys[0] == b[0].keys[1] {
		t.Fatal(b[0].keys)
	}
	for _, want := range []string{"0x00000061", "0x01004e2d", "0x0101f600"} {
		if !strings.Contains(string(b[0].keymap), want) {
			t.Fatal(want)
		}
	}
	if string(k.text) != original {
		t.Fatal("physical virtual keyboard remapped")
	}
	if _, e = k.unicodeBatches("中\n"); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal(e)
	}
	var many strings.Builder
	for r := rune(0x4e00); r < 0x4e00+textKeyCount+3; r++ {
		many.WriteRune(r)
	}
	b, e = k.unicodeBatches(many.String())
	if e != nil || len(b) != 2 || len(b[0].keys) != textKeyCount || len(b[1].keys) != 3 {
		t.Fatal(len(b), e)
	}
	t.Log("real libxkbcommon validated ASCII, Chinese, supplementary Unicode, multiple batches, and unchanged physical keymap")
}

func TestUnicodeTextPrivateKeyboardWire(t *testing.T) {
	k, e := newKeyboard()
	if e != nil {
		t.Skip(e)
	}
	defer k.close()
	pair, e := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if e != nil {
		t.Skip(e)
	}
	file := os.NewFile(uintptr(pair[0]), "client")
	a, e := net.FileConn(file)
	file.Close()
	if e != nil {
		unix.Close(pair[1])
		t.Fatal(e)
	}
	file = os.NewFile(uintptr(pair[1]), "peer")
	b, e := net.FileConn(file)
	file.Close()
	if e != nil {
		a.Close()
		t.Fatal(e)
	}
	w := newWire(a.(*net.UnixConn))
	defer w.close()
	peer := b.(*net.UnixConn)
	defer peer.Close()
	c := &controller{d: &captured{registry: &registry{wire: w}}, keyboard: k, textID: 71, kbdID: 70, keys: make(map[uint32]bool), start: time.Now()}
	if e = c.text(context.Background(), "a中😀"); e != nil {
		t.Fatal(e)
	}
	if e = peer.SetReadDeadline(time.Now().Add(time.Second)); e != nil {
		t.Fatal(e)
	}
	var raw []byte
	var keymap string
	for len(raw) < 160 {
		buf, oob := make([]byte, 4096), make([]byte, 128)
		n, m, _, _, e := peer.ReadMsgUnix(buf, oob)
		if e != nil {
			t.Fatal(e)
		}
		raw = append(raw, buf[:n]...)
		msgs, e := unix.ParseSocketControlMessage(oob[:m])
		if e != nil {
			t.Fatal(e)
		}
		for _, msg := range msgs {
			fds, e := unix.ParseUnixRights(&msg)
			if e != nil {
				t.Fatal(e)
			}
			for _, fd := range fds {
				f := os.NewFile(uintptr(fd), "keymap")
				v, e := io.ReadAll(f)
				f.Close()
				if e != nil {
					t.Fatal(e)
				}
				keymap = string(v)
			}
		}
	}
	if !strings.Contains(keymap, "0x01004e2d") || !strings.Contains(keymap, "0x0101f600") {
		t.Fatal("wrong memfd map")
	}
	var ops []uint16
	var states []uint32
	for len(raw) > 0 {
		if len(raw) < 8 {
			t.Fatal("truncated request")
		}
		id, header := order.Uint32(raw), order.Uint32(raw[4:])
		n, op := int(header>>16), uint16(header)
		if id != 71 || n < 8 || n > len(raw) {
			t.Fatal(id, n)
		}
		ops = append(ops, op)
		if op == 1 {
			states = append(states, order.Uint32(raw[16:20]))
		}
		raw = raw[n:]
	}
	if len(ops) != 8 || ops[0] != 0 || ops[1] != 2 || len(states) != 6 {
		t.Fatal(ops, states)
	}
	for i, state := range states {
		if state != uint32(1-i%2) {
			t.Fatal(states)
		}
	}
	if len(c.keys) != 0 {
		t.Fatal("physical keyboard polluted")
	}
	t.Log("real socketpair SCM_RIGHTS keymap and three balanced Unicode key events; no compositor/IME claim")
}
