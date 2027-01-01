//go:build linux && !android

package x11

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
)

func TestSHMDisplayTrustBoundary(t *testing.T) {
	for _, d := range []string{":0", "unix:0", "unix/:0"} {
		if !localUnixDisplay(d) {
			t.Fatalf("local Unix display not recognized: %s", d)
		}
	}
	for _, d := range []string{"localhost:0", "127.0.0.1:0", "remote.example:0", "tcp/localhost:0"} {
		if localUnixDisplay(d) {
			t.Fatalf("SHM may disclose id to remote display: %s", d)
		}
	}
}

// Dedicated X fixture only. Probe MIT-SHM directly even if the fixture uses
// TCP because the sandbox cannot bind Unix sockets. Never do this against a
// caller's forwarded or arbitrary X server. Actual provider restricts to Unix.
func TestOwnedX11MITSHMReadback(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires an explicitly test-owned X fixture")
	}
	c, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	root := xproto.Setup(c).DefaultScreen(c)
	if root.WidthInPixels != 800 || root.HeightInPixels != 600 {
		t.Fatal("wrong fixture dimensions")
	}
	if e = shm.Init(c); e != nil {
		t.Skipf("MIT-SHM not advertised: %v", e)
	}
	if _, e = shm.QueryVersion(c).Reply(); e != nil {
		t.Skipf("MIT-SHM query unavailable: %v", e)
	}
	r := &shmReadback{c: c, available: true}
	defer r.release(true)
	box := image.Rect(0, 0, 128, 64)
	if e := r.ensure(box.Dx() * box.Dy() * 4); e != nil {
		t.Skipf("MIT-SHM attachment unavailable: %v", e)
	}
	pix, ok := r.read(root.Root, box)
	if !ok {
		t.Fatal("MIT-SHM image after successful attach unavailable")
	}
	normal, e := xproto.GetImage(c, xproto.ImageFormatZPixmap, xproto.Drawable(root.Root), 0, 0, 128, 64, ^uint32(0)).Reply()
	if e != nil || normal == nil {
		t.Fatal("GetImage comparison failed", e)
	}
	for i := 0; i < len(pix); i += 4 {
		if !bytes.Equal(pix[i:i+3], normal.Data[i:i+3]) {
			t.Fatalf("shared memory pixels mismatch at %d", i/4)
		}
	}
	t.Log("actual MIT-SHM shared bytes RGB-match normal GetImage")
}

func TestProviderConnectLocalDisplay(t *testing.T) {
	for i, tc := range []struct {
		name            string
		abstract, stale bool
	}{
		{"missing file", true, false},
		{"stale file", true, true},
		{"file only", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const setupSize = 40
			display := 10000000 + os.Getpid()*10 + i
			path := fmt.Sprintf("/tmp/.X11-unix/X%d", display)
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("test display path already in use: %s", path)
			}
			listen := func(address string) *net.UnixListener {
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = listener.Close() })
				return listener
			}
			if tc.stale {
				listener := listen(path)
				listener.SetUnlinkOnClose(false)
				_ = listener.Close()
				t.Cleanup(func() { _ = os.Remove(path) })
			}
			address := path
			if tc.abstract {
				address = "@" + address
			}
			listener := listen(address)
			host, err := os.Hostname()
			if err != nil {
				t.Fatal(err)
			}
			const cookie = "fixture-test-123"
			var auth bytes.Buffer
			_ = binary.Write(&auth, binary.BigEndian, uint16(256))
			for _, field := range []string{host, strconv.Itoa(display), "MIT-MAGIC-COOKIE-1", cookie} {
				_ = binary.Write(&auth, binary.BigEndian, uint16(len(field)))
				auth.WriteString(field)
			}
			authority := filepath.Join(t.TempDir(), "authority")
			if err := os.WriteFile(authority, auth.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("XAUTHORITY", authority)
			go func() {
				conn, err := listener.AcceptUnix()
				if err != nil {
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				var setupRequest [48]byte
				if _, err := io.ReadFull(conn, setupRequest[:]); err != nil {
					return
				}
				if string(setupRequest[12:30]) != "MIT-MAGIC-COOKIE-1" || string(setupRequest[32:]) != cookie {
					return
				}
				var setup [setupSize]byte
				setup[0], setup[2], setup[6] = 1, 11, (setupSize-8)/4
				binary.LittleEndian.PutUint32(setup[12:16], 0x200000)
				binary.LittleEndian.PutUint32(setup[16:20], 0x1fffff)
				_, _ = conn.Write(setup[:])
				_, _ = io.Copy(io.Discard, conn)
			}()
			x, err := NewProvider(Options{Display: fmt.Sprintf(":%d.1", display)}).connect(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer x.Close()
			if x.DisplayNumber != display || x.DefaultScreen != 1 {
				t.Fatalf("display=%d screen=%d", x.DisplayNumber, x.DefaultScreen)
			}
		})
	}
}
