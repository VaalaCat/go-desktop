//go:build unix

package stdio

import (
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCloseInterruptsInheritedPipes(t *testing.T) {
	for _, direction := range []string{"read", "write"} {
		t.Run(direction, func(t *testing.T) {
			in, input, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			output, out, err := os.Pipe()
			if err != nil {
				in.Close()
				t.Fatal(err)
			}
			defer output.Close()
			// Adopt blocking descriptors as a new process would adopt stdin/stdout.
			inherit := func(f *os.File) *os.File {
				t.Helper()
				fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
				_ = f.Close()
				return os.NewFile(uintptr(fd), f.Name())
			}
			in, out = inherit(in), inherit(out)
			defer in.Close()
			defer out.Close()
			stream, err := New(in, out)
			if err != nil {
				t.Fatal(err)
			}
			if direction == "write" {
				// Fill the pipe before blocking the tested write, without a draining peer.
				for {
					if _, err := unix.Write(int(out.Fd()), make([]byte, 4096)); err == unix.EAGAIN {
						break
					} else if err != nil {
						t.Fatal(err)
					}
				}
			}
			ioDone := make(chan error, 1)
			go func() {
				var err error
				if direction == "read" {
					_, err = stream.Read(make([]byte, 1))
				} else {
					_, err = stream.Write([]byte{1})
				}
				ioDone <- err
			}()
			select {
			case err := <-ioDone:
				t.Fatalf("I/O did not block: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			closed := make(chan error, 1)
			go func() { closed <- stream.Close() }()
			select {
			case err := <-closed:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("Close blocked behind pipe I/O")
			}
			select {
			case err := <-ioDone:
				if err == nil {
					t.Fatal("I/O unexpectedly succeeded")
				}
			case <-time.After(time.Second):
				t.Fatal("Close did not unblock pipe I/O")
			}
		})
	}
}

func TestRegularFiles(t *testing.T) {
	in, err := os.CreateTemp(t.TempDir(), "in")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString("test"); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stream, err := New(in, out)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(stream, stream); n != 4 || err != nil {
		t.Fatalf("copied %d: %v", n, err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
}
