// Package scrcpy implements a version-pinned client-side adapter for the
// scrcpy-server video and control wire streams. It does not start or discover
// devices, establish tunnels, authenticate, or render video.
package scrcpy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Version is the exact upstream server version supported by this module.
// scrcpy does not perform in-band negotiation, so the host must know this
// version before passing streams to the adapter.
const Version = "5.2"

var (
	ErrProtocol     = errors.New("scrcpy: malformed or unsupported wire stream")
	ErrDisabled     = errors.New("scrcpy: video stream disabled by server")
	ErrServerConfig = errors.New("scrcpy: server configuration error")
)

func checkVersion(version string) error {
	if version != Version {
		return fmt.Errorf("%w: expected server version %s, got %q", ErrProtocol, Version, version)
	}
	return nil
}

// stream provides terminal cancellation for a non-resumable byte stream.
// The caller's Close must unblock outstanding Read/Write. Read/Write ownership
// transfers to the adapter, never pass a multiplexed underlying connection.
type stream struct {
	closer io.Closer
	once   sync.Once
	closed chan struct{}
	err    error
}

func newStream(c io.Closer) *stream {
	return &stream{closer: c, closed: make(chan struct{})}
}

func (s *stream) Close() error {
	s.once.Do(func() {
		close(s.closed)
		s.err = s.closer.Close()
	})
	return s.err
}

// run performs a single complete logical operation. On any partial I/O or
// cancellation the stream is not recoverable, and is closed. No worker goroutine
// reads on a caller's behalf after run returns.
func (s *stream) run(ctx context.Context, f func() error) error {
	select {
	case <-s.closed:
		return io.ErrClosedPipe
	default:
	}
	if err := ctx.Err(); err != nil {
		// No I/O has started, so cancellation need not close the stream.
		return err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = s.Close()
		close(done)
	})
	err := f()
	if !stop() {
		<-done
		return ctx.Err()
	}
	if err != nil {
		_ = s.Close()
	}
	return err
}
