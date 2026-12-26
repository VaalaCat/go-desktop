//go:build darwin && !ios

package main

import (
	"bufio"
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/desktop"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Independent OS clipboard process -> SDK watcher -> SDK writer -> OS read.
// The caller has already obtained explicit read/write consent. Only fixed
// fixture equality is recorded; clipboard content is never printed/saved.
func extendedClipboard(ctx context.Context, _ *bufio.Reader, d desktop.Desktop, r *report) error {
	src, ok := d.(desktop.ClipboardSource)
	sink, sok := d.(desktop.ClipboardSink)
	if !ok || !sok {
		r.Clipboard = "unsupported"
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	const before = "go-desktop clipboard A 中文"
	const after = "go-desktop clipboard B 中文"
	cmd := exec.CommandContext(ctx, "/usr/bin/pbcopy")
	cmd.Stdin = strings.NewReader(before)
	if e := cmd.Run(); e != nil {
		r.Clipboard = "FAIL OS fixture write"
		return e
	}
	for {
		v, ch, e := src.ClipboardSnapshot(ctx)
		if e != nil {
			r.Clipboard = "FAIL native read"
			return e
		}
		if v.Content.Text == before {
			break
		}
		select {
		case <-ctx.Done():
			r.Clipboard = "FAIL watcher did not observe OS fixture"
			return ctx.Err()
		case <-ch:
		}
	}
	if e := sink.SetClipboard(ctx, desktop.ClipboardContent{Text: after}); e != nil {
		r.Clipboard = "FAIL native write"
		return e
	}
	read := exec.CommandContext(ctx, "/usr/bin/pbpaste")
	pipe, e := read.StdoutPipe()
	if e != nil {
		return e
	}
	if e = read.Start(); e != nil {
		return e
	}
	b, e := io.ReadAll(io.LimitReader(pipe, int64(len(after)+1)))
	if len(b) > len(after) {
		_ = pipe.Close()
	}
	e = errors.Join(e, read.Wait())
	if e != nil || string(b) != after {
		r.Clipboard = "FAIL OS readback"
		return errors.New("clipboard OS readback did not equal fixture")
	}
	r.Clipboard = "PASS OS write -> SDK event -> SDK write -> OS readback"
	return nil
}
