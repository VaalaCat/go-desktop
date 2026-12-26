//go:build darwin

package accessibility

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"unsafe"
)

func TestAXProcInfoABI(t *testing.T) {
	var info axProcBSDInfo
	if unsafe.Sizeof(info) != 136 || unsafe.Offsetof(info.pid) != 12 || unsafe.Offsetof(info.startSec) != 120 || unsafe.Offsetof(info.startUsec) != 128 {
		t.Fatal("unexpected proc_bsdinfo ABI")
	}
}

// Explicit real-device smoke check, inspection only. No prompt. It is
// deliberately not run on unrelated apps or ordinary test invocation.
func TestAXNativeExplicitPID(t *testing.T) {
	pidstr := os.Getenv("GO_DESKTOP_AX_TEST_PID")
	if pidstr == "" {
		t.Skip("requires explicit disposable application PID")
	}
	pid64, e := strconv.ParseInt(pidstr, 10, 32)
	if e != nil || pid64 <= 0 {
		t.Fatal("invalid PID")
	}
	pid := int(pid64)
	ctx := context.Background()
	s, e := OpenAX(ctx, AXOptions{Enable: true, PID: pid, Limits: Limits{MaxNodes: 32}})
	if errors.Is(e, ErrPermission) {
		t.Fatal("grant Accessibility permission explicitly before native test")
	}
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	tree, e := s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if tree.Root == "" || len(tree.Elements) == 0 || tree.Elements[0].Role != "AXApplication" || s.Capabilities().Actions {
		t.Fatal("invalid scoped root")
	}
	// Do not emit sensitive application titles or metadata into test logs.
}
