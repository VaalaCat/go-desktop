//go:build linux && !android

package portal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func dbusSocketPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	pair, e := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if e != nil {
		t.Fatal(e)
	}
	var out [2]*net.UnixConn
	for i, fd := range pair {
		f := os.NewFile(uintptr(fd), "portal-fixture-dbus")
		conn, e := net.FileConn(f)
		f.Close()
		if e != nil {
			t.Fatal(e)
		}
		out[i] = conn.(*net.UnixConn)
		t.Cleanup(func() { _ = out[i].Close() })
	}
	return out[0], out[1]
}
func peerAuth(conn *net.UnixConn, r *bufio.Reader) error {
	z, e := r.ReadByte()
	if e != nil || z != 0 {
		return fmt.Errorf("auth null %d %v", z, e)
	}
	exchange := func(want, response string) error {
		line, e := r.ReadString('\n')
		if e != nil {
			return e
		}
		if strings.TrimSpace(line) != want {
			return fmt.Errorf("auth expected %q got %q", want, line)
		}
		if response != "" {
			_, e = io.WriteString(conn, response+"\r\n")
		}
		return e
	}
	if e = exchange("AUTH", "REJECTED ANONYMOUS"); e != nil {
		return e
	}
	if e = exchange("AUTH ANONYMOUS", "OK 00112233445566778899aabbccddeeff"); e != nil {
		return e
	}
	if e = exchange("NEGOTIATE_UNIX_FD", "AGREE_UNIX_FD"); e != nil {
		return e
	}
	return exchange("BEGIN", "")
}
func peerReply(conn *net.UnixConn, request *dbus.Message, serial uint32, body ...any) error {
	headers := map[dbus.HeaderField]dbus.Variant{dbus.FieldReplySerial: dbus.MakeVariant(request.Serial()), dbus.FieldSender: dbus.MakeVariant(busName)}
	if len(body) > 0 {
		headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(body...))
	}
	if len(body) == 1 {
		if _, ok := body[0].(dbus.UnixFD); ok {
			headers[dbus.FieldUnixFDs] = dbus.MakeVariant(uint32(1))
		}
	}
	msg := dbus.Message{Type: dbus.TypeMethodReply, Headers: headers, Body: body}
	var wire bytes.Buffer
	fds, e := msg.EncodeToWithFDs(&wire, binary.LittleEndian)
	if e != nil {
		return e
	}
	// Public dbus.Message API does not expose a serial setter for servers.
	// Fixture stamps the standard fixed-header serial field explicitly.
	data := wire.Bytes()
	binary.LittleEndian.PutUint32(data[8:], serial)
	if len(fds) > 0 {
		n, on, e := conn.WriteMsgUnix(data, unix.UnixRights(fds...), nil)
		if e != nil {
			return e
		}
		if n != len(data) || on == 0 {
			return io.ErrShortWrite
		}
		return nil
	}
	_, e = conn.Write(data)
	return e
}
func peerFD(data []byte) (int, error) {
	fd, e := unix.MemfdCreate("godesktop-portal-reply-test", unix.MFD_CLOEXEC)
	if e != nil {
		return -1, e
	}
	if _, e = unix.Write(fd, data); e != nil {
		unix.Close(fd)
		return -1, e
	}
	if _, e = unix.Seek(fd, 0, 0); e != nil {
		unix.Close(fd)
		return -1, e
	}
	return fd, nil
}
func fdReplyCount(t *testing.T) int {
	t.Helper()
	files, e := os.ReadDir("/proc/self/fd")
	if e != nil {
		t.Fatal(e)
	}
	n := 0
	for _, f := range files {
		p, e := os.Readlink("/proc/self/fd/" + f.Name())
		if e == nil && strings.Contains(p, "godesktop-portal-reply-test") {
			n++
		}
	}
	return n
}
func mockFDPeer(conn *net.UnixConn, delayedFDClosed chan<- struct{}) error {
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	r := bufio.NewReader(conn)
	if e := peerAuth(conn, r); e != nil {
		return e
	}
	hello, e := dbus.DecodeMessage(r)
	if e != nil {
		return e
	}
	if hello.Headers[dbus.FieldMember].Value() != "Hello" {
		return fmt.Errorf("expected Hello")
	}
	if e = peerReply(conn, hello, 1, ":1.99"); e != nil {
		return e
	}
	var readPipe = -1
	defer func() {
		if readPipe >= 0 {
			_ = unix.Close(readPipe)
		}
	}()
	for serial := uint32(2); ; serial++ {
		req, e := dbus.DecodeMessage(r)
		if e != nil {
			return e
		}
		member, _ := req.Headers[dbus.FieldMember].Value().(string)
		switch member {
		case "SelectionRead", "Delayed":
			if member == "Delayed" {
				time.Sleep(60 * time.Millisecond)
			}
			fd, e := peerFD([]byte("portal FD 内容"))
			if e != nil {
				return e
			}
			e = peerReply(conn, req, serial, dbus.UnixFD(fd))
			_ = unix.Close(fd)
			if member == "Delayed" {
				close(delayedFDClosed)
			}
			if e != nil {
				return e
			}
		case "SelectionWrite":
			var p [2]int
			if e = unix.Pipe2(p[:], unix.O_CLOEXEC); e != nil {
				return e
			}
			readPipe = p[0]
			e = peerReply(conn, req, serial, dbus.UnixFD(p[1]))
			_ = unix.Close(p[1])
			if e != nil {
				return e
			}
		case "SelectionWriteDone":
			if readPipe < 0 {
				return fmt.Errorf("no write transfer")
			}
			data, e := readClipboardFD(context.Background(), readPipe, 128)
			readPipe = -1
			if e != nil || string(data) != "outgoing UTF8 你好" {
				return fmt.Errorf("wrong clipboard write fd data %q %v", data, e)
			}
			if e = peerReply(conn, req, serial); e != nil {
				return e
			}
		case "Never":
			// Keep the request unanswered. The SDK must close its own private
			// connection rather than discard a hypothetical future FD reply.
			_, e = r.ReadByte()
			if e == io.EOF {
				return nil
			}
			return fmt.Errorf("expected private connection closure, got %v", e)
		default:
			return fmt.Errorf("unexpected D-Bus method %s", member)
		}
	}
}
func TestDBusNativeFDRepliesAndCancellation(t *testing.T) {
	baseline := fdReplyCount(t)
	client, server := dbusSocketPair(t)
	done := make(chan error, 1)
	delayedFDClosed := make(chan struct{})
	go func() { done <- mockFDPeer(server, delayedFDClosed) }()
	conn, e := dbus.ConnectUnix(client, dbus.WithAuth(dbus.AuthAnonymous()))
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	s := &session{conn: conn, bus: conn.Object(busName, objectPath), handle: "/org/freedesktop/portal/desktop/session/mock/clip"}
	api := dbusClipboard{s}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fd, e := api.read(ctx, mimeUTF8)
	if e != nil {
		t.Fatal(e)
	}
	data, e := readClipboardFD(ctx, fd, 128)
	if e != nil || string(data) != "portal FD 内容" {
		t.Fatal(data, e)
	}
	fd, e = api.write(ctx, 10)
	if e != nil {
		t.Fatal(e)
	}
	if e = writeClipboardFD(ctx, fd, []byte("outgoing UTF8 你好")); e != nil {
		t.Fatal(e)
	}
	if e = api.done(ctx, 10, true); e != nil {
		t.Fatal(e)
	}
	// The late native FD must be received and closed even after ctx expires.
	short, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	if _, e = s.callFD(short, ifaceClipboard+".Delayed"); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	stop()
	// Both socket peers live in this test process. A successful SCM_RIGHTS
	// transfer can wake the receiver before the mock sender executes its
	// close; count only after sender ownership has actually ended.
	select {
	case <-delayedFDClosed:
	case e = <-done:
		t.Fatalf("mock FD peer stopped before closing the delayed descriptor: %v", e)
	case <-ctx.Done():
		t.Fatal("mock FD peer did not close its delayed descriptor")
	}
	if n := fdReplyCount(t); n != baseline {
		t.Fatalf("late FD reply leaked %d→%d", baseline, n)
	}
	short, stop = context.WithTimeout(ctx, 10*time.Millisecond)
	if _, e = s.callFD(short, ifaceClipboard+".Never"); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	stop()
	select {
	case e = <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal("unanswered FD request did not close private bus")
	}
	t.Log("real Unix D-Bus auth + SCM_RIGHTS: clipboard SelectionRead/Write/WriteDone, late reply drained/closed and hung request disconnect verified")
}
