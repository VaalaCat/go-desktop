// Package stdio joins caller-owned reader/writer pipes into a duplex stream.
// It deliberately does not launch SSH/processes, manage credentials or use
// os.Stdin/Stdout itself. A host can pass local pipes, SSH channel pipes, or
// any other independently closable pair; closing must unblock pending I/O.
package stdio

import (
	"errors"
	"io"
	"os"
	"sync"
)

type Stream struct {
	r                     io.ReadCloser
	w                     io.WriteCloser
	closeRead, closeWrite io.Closer
	once                  sync.Once
	err                   error
}

func New(r io.ReadCloser, w io.WriteCloser) (*Stream, error) {
	if r == nil || w == nil {
		return nil, errors.New("stdio: nil reader or writer")
	}
	s := &Stream{r: r, w: w, closeRead: r, closeWrite: w}
	if f, ok := r.(*os.File); ok {
		pollable, closer, err := pollFile(f)
		if err != nil {
			return nil, err
		}
		s.r, s.closeRead = pollable, closer
	}
	if f, ok := w.(*os.File); ok {
		pollable, closer, err := pollFile(f)
		if err != nil {
			if _, fileBacked := r.(*os.File); fileBacked && s.r != r {
				_ = s.r.Close()
			}
			return nil, err
		}
		s.w, s.closeWrite = pollable, closer
	}
	return s, nil
}
func (s *Stream) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *Stream) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *Stream) Close() error {
	s.once.Do(func() { s.err = errors.Join(s.closeRead.Close(), s.closeWrite.Close()) })
	return s.err
}

var _ io.ReadWriteCloser = (*Stream)(nil)
