package rfb

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

func TestActualNoVNCDesktopSizeWire(t *testing.T) {
	root := os.Getenv("GO_DESKTOP_NOVNC_ROOT")
	if root == "" {
		t.Skip("set GO_DESKTOP_NOVNC_ROOT to unchanged noVNC npm package")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	m, e := memory.New(picture(64, 40))
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	d := &resizeFixture{Desktop: m}
	cmd := exec.CommandContext(ctx, "node", "testdata/novnc-desktop-size.mjs", root)
	in, e := cmd.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	var logs bytes.Buffer
	cmd.Stderr = &logs
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	conn, e := stdio.New(out, in)
	if e != nil {
		cancel()
		_ = cmd.Wait()
		t.Fatal(e)
	}
	defer conn.Close()
	done := make(chan error, 1)
	go func() {
		done <- NewServer(d, ServerConfig{AllowNone: true, ReadOnly: true, AllowResize: true, DisableZRLE: true, DisableTight: true}).ServeConn(ctx, fragmented{conn, 7})
	}()
	e = cmd.Wait()
	_ = conn.Close()
	<-done
	if e != nil {
		t.Fatalf("noVNC fixture: %v %s", e, logs.String())
	}
	if d.calls.Load() != 2 {
		t.Fatalf("expected actual successful and invalid mode calls: %d", d.calls.Load())
	}
	t.Log(logs.String())
}
