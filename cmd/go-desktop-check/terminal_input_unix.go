//go:build (darwin && !ios) || (linux && !android)

package main

import (
	"context"
	"golang.org/x/sys/unix"
	"os"
	"time"
)

func prepareRawInput() (func(), error) {
	fd := int(os.Stdin.Fd())
	old, e := unix.IoctlGetTermios(fd, terminalGet)
	if e != nil {
		return nil, e
	}
	raw := *old
	raw.Iflag &^= unix.BRKINT | unix.ICRNL | unix.INPCK | unix.ISTRIP | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Cflag |= unix.CS8
	raw.Lflag &^= unix.ECHO | unix.ICANON | unix.IEXTEN | unix.ISIG
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if e = unix.IoctlSetTermios(fd, terminalSet, &raw); e != nil {
		return nil, e
	}
	return func() { _ = unix.IoctlSetTermios(fd, terminalSet, old) }, nil
}
func waitInput(ctx context.Context) error {
	for {
		if e := ctx.Err(); e != nil {
			return e
		}
		timeout := 100
		if d, ok := ctx.Deadline(); ok {
			timeout = min(timeout, max(1, int(time.Until(d)/time.Millisecond)))
		}
		p := []unix.PollFd{{Fd: int32(os.Stdin.Fd()), Events: unix.POLLIN}}
		n, e := unix.Poll(p, timeout)
		if e == unix.EINTR {
			continue
		}
		if e != nil {
			return e
		}
		if n > 0 {
			return nil
		}
	}
}
