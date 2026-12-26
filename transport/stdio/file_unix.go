//go:build unix

package stdio

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// pollFile adopts file-backed pipes and sockets into Go's poller, including
// inherited standard streams opened before the program started.
func pollFile(f *os.File) (*os.File, io.Closer, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if st.Mode()&(os.ModeNamedPipe|os.ModeSocket) == 0 {
		return f, f, nil
	}
	raw, err := f.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var fd int
	var dupErr error
	if err = raw.Control(func(original uintptr) {
		fd, dupErr = unix.FcntlInt(original, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return nil, nil, err
	}
	if dupErr != nil {
		return nil, nil, dupErr
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, nil, err
	}
	pollable := os.NewFile(uintptr(fd), f.Name())
	return pollable, filePair{pollable, f}, nil
}

type filePair struct{ pollable, original *os.File }

func (p filePair) Close() error { return errors.Join(p.pollable.Close(), p.original.Close()) }
