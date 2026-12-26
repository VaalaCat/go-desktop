//go:build linux && !android

package portal

import (
	"context"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func clipboardSignalHandle(sig *dbus.Signal) (dbus.ObjectPath, bool) {
	if sig == nil || len(sig.Body) == 0 {
		return "", false
	}
	h, ok := sig.Body[0].(dbus.ObjectPath)
	return h, ok
}

// A canceled godbus CallWithContext can drop a late method reply containing
// SCM_RIGHTS before the owner sees the descriptor. Keep FD-returning calls
// tracked until their actual response. If cancellation wins, consume/close
// the reply during a short grace period; if the service remains hung, close
// this private bus connection (portal revokes its session on disconnect).
// We never abandon an untracked FD-returning request or spawn a detached
// goroutine per timeout.
func (s *session) callFD(ctx context.Context, method string, args ...any) (int, error) {
	if e := ctx.Err(); e != nil {
		return -1, e
	}
	if !s.conn.SupportsUnixFDs() {
		return -1, fmt.Errorf("portal: session bus cannot transfer Unix FDs")
	}
	call := s.bus.Go(method, 0, make(chan *dbus.Call, 1), args...)
	var result *dbus.Call
	select {
	case result = <-call.Done:
	case <-ctx.Done():
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case result = <-call.Done:
		case <-timer.C:
			_ = s.conn.Close()
			result = <-call.Done // godbus deterministically finalizes tracked calls on Close
		}
	}
	if result == nil {
		return -1, fmt.Errorf("portal: missing FD call result")
	}
	if e := ctx.Err(); e != nil {
		closeReplyFDs(result.Body)
		return -1, e
	}
	if result.Err != nil {
		closeReplyFDs(result.Body)
		return -1, result.Err
	}
	if len(result.Body) != 1 {
		closeReplyFDs(result.Body)
		return -1, fmt.Errorf("portal: malformed FD reply")
	}
	fd, ok := result.Body[0].(dbus.UnixFD)
	if !ok || fd < 0 {
		closeReplyFDs(result.Body)
		return -1, fmt.Errorf("portal: invalid FD reply")
	}
	unix.CloseOnExec(int(fd))
	return int(fd), nil
}
func closeReplyFDs(body []any) {
	seen := make(map[int]bool)
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case dbus.UnixFD:
			fd := int(x)
			if fd >= 0 && !seen[fd] {
				seen[fd] = true
				_ = unix.Close(fd)
			}
		case []dbus.UnixFD:
			for _, fd := range x {
				walk(fd)
			}
		case dbus.Variant:
			walk(x.Value())
		case []any:
			for _, item := range x {
				walk(item)
			}
		case map[string]dbus.Variant:
			for _, item := range x {
				walk(item)
			}
		}
	}
	for _, item := range body {
		walk(item)
	}
}
