package rfb

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

func TestActualNoVNCClipboardWire(t *testing.T) {
	root := os.Getenv("GO_DESKTOP_NOVNC_ROOT")
	if root == "" {
		t.Skip("set GO_DESKTOP_NOVNC_ROOT to unchanged noVNC npm package root")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	m, e := memory.New(picture(32, 32))
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	f := &clipboardFixture{Desktop: m, ch: make(chan struct{})}
	if e = f.SetClipboard(ctx, desktop.ClipboardContent{Text: "服务端 noVNC 中文😀\n第二行"}); e != nil {
		t.Fatal(e)
	}
	cmd := exec.CommandContext(ctx, "node", "testdata/novnc-clipboard.mjs", root)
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
	waited := false
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
			t.Log(logs.String())
		}
	}()
	conn, e := stdio.New(out, in)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	done := make(chan error, 1)
	go func() {
		done <- NewServer(f, ServerConfig{AllowNone: true, AllowClipboard: true}).ServeConn(ctx, fragmented{conn, 7})
	}()
	waitClipboardContent(t, ctx, f, desktop.ClipboardContent{Text: "noVNC 客户端🦉\n返回"})
	if e = f.SetClipboard(ctx, desktop.ClipboardContent{Text: "Go 确认双向"}); e != nil {
		t.Fatal(e)
	}
	if e = cmd.Wait(); e != nil {
		t.Fatalf("noVNC fixture: %v: %s", e, logs.String())
	}
	waited = true
	<-done
	t.Log(logs.String())
}
