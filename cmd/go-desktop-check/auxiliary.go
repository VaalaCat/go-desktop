package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

// Cursor test collects only the independent cursor shape, never composites
// it into the canonical CPU framebuffer. A user can inspect the actual PNG.
func checkCursor(ctx context.Context, in *bufio.Reader, d desktop.Desktop, out string, r *report) error {
	src, ok := d.(desktop.CursorSource)
	if !ok {
		r.Cursor = "unsupported"
		return nil
	}
	if _, err := prompt(ctx, in, "请先把鼠标放到所选显示器，再回车验证独立光标："); err != nil {
		return err
	}
	cctx, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	cur, _, err := src.CursorSnapshot(cctx)
	if errors.Is(err, desktop.ErrCursorUnavailable) {
		r.Cursor = "unsupported"
		return nil
	}
	if err != nil {
		r.Cursor = "FAIL"
		return err
	}
	if err = cur.Validate(); err != nil {
		r.Cursor = "FAIL"
		return err
	}
	if !cur.Visible || cur.Shape == nil {
		r.Cursor = "not confirmed (cursor outside display or hidden)"
		return nil
	}
	f, err := os.OpenFile(filepath.Join(out, "cursor-shape.png"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err = errors.Join(png.Encode(f, cur.Shape), f.Close()); err != nil {
		return err
	}
	fmt.Printf("光标坐标 %v，热点 %v，形状 %v。请移动光标改变位置。\n", cur.Position, cur.Hotspot, cur.Shape.Bounds())
	if _, err = prompt(ctx, in, "移动后回车："); err != nil {
		return err
	}
	next, _, err := src.CursorSnapshot(ctx)
	if err != nil {
		r.Cursor = "FAIL"
		return err
	}
	if next.Position == cur.Position {
		r.Cursor = "not confirmed (position unchanged)"
		return nil
	}
	r.Cursor = "PASS (separate shape and moved position)"
	return nil
}

// Compare only prescribed fixture text. Do not log clipboard payloads, or
// replace arbitrary clipboard contents without a fresh user confirmation.
func checkClipboard(ctx context.Context, in *bufio.Reader, d desktop.Desktop, r *report) error {
	src, ok := d.(desktop.ClipboardSource)
	sink, sok := d.(desktop.ClipboardSink)
	if !ok || !sok {
		r.Clipboard = "unsupported"
		return nil
	}
	if _, err := prompt(ctx, in, "请重新复制 go-desktop clipboard A 中文 并回车验证剪贴板读取："); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	const before = "go-desktop clipboard A 中文"
	for {
		val, ch, e := src.ClipboardSnapshot(cctx)
		if errors.Is(e, desktop.ErrUnsupportedClipboard) {
			r.Clipboard = "unsupported"
			return nil
		}
		if e != nil {
			r.Clipboard = "FAIL read"
			return e
		}
		if val.Content.Text == before {
			break
		}
		select {
		case <-cctx.Done():
			r.Clipboard = "not confirmed (fixture text not observed)"
			return nil
		case <-ch:
		}
	}
	ok, err := ask(ctx, in, "已读取指定测试文字，允许覆盖为 go-desktop clipboard B 中文？")
	if err != nil {
		return err
	}
	if !ok {
		r.Clipboard = "read passed; write skipped"
		return nil
	}
	const after = "go-desktop clipboard B 中文"
	wctx, wcancel := context.WithTimeout(ctx, 4*time.Second)
	defer wcancel()
	if err = sink.SetClipboard(wctx, desktop.ClipboardContent{Text: after}); err != nil {
		r.Clipboard = "FAIL write"
		return err
	}
	ok, err = ask(ctx, in, "请在空白编辑器中粘贴，确认是否得到 go-desktop clipboard B 中文？")
	if err != nil {
		return err
	}
	if !ok {
		r.Clipboard = "FAIL (user observed)"
		return errors.New("clipboard paste did not match fixture")
	}
	r.Clipboard = "PASS (manual native UTF-8 read/write; user observed)"
	return nil
}
