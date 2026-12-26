package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"strings"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/checkpattern"
)

// fixtureTargets locates a long freshly introduced magenta run. Only pixels
// introduced by the diagnostic fixture are candidates, never arbitrary desktop
// coordinates. Both clicks/moves stay well inside that run.
func fixtureTargets(before, after frame.PixelReader) (image.Point, image.Point, bool) {
	if before == nil || after == nil || before.Bounds() != after.Bounds() {
		return image.Point{}, image.Point{}, false
	}
	best, x0, y0 := 0, 0, 0
	is := func(p []byte) bool {
		return int(p[2]) > 130 && int(p[0]) > 110 && int(p[2])-int(p[1]) > 65 && int(p[0])-int(p[1]) > 55
	}
	for y := 1; y < after.Bounds().Dy()-1; y++ {
		a, b := before.Row(y, 0, before.Bounds().Dx()), after.Row(y, 0, after.Bounds().Dx())
		run := 0
		for x := 0; x < after.Bounds().Dx(); x++ {
			if !is(a[x*4:]) && is(b[x*4:]) {
				run++
				if run > best {
					best, x0, y0 = run, x-run+1, y
				}
			} else {
				run = 0
			}
		}
	}
	if best < 48 {
		return image.Point{}, image.Point{}, false
	}
	return image.Pt(x0+best/3, y0), image.Pt(x0+2*best/3, y0), true
}
func fixtureVisible(before, after frame.PixelReader, pts ...image.Point) bool {
	if before == nil || after == nil || before.Bounds() != after.Bounds() {
		return false
	}
	matches := func(p []byte) bool {
		return int(p[2]) > 130 && int(p[0]) > 110 && int(p[2])-int(p[1]) > 65 && int(p[0])-int(p[1]) > 55
	}
	for _, p := range pts {
		if !p.In(after.Bounds()) || matches(before.Row(p.Y, p.X, 1)) || !matches(after.Row(p.Y, p.X, 1)) {
			return false
		}
	}
	return true
}
func readFixture(ctx context.Context, in *bufio.Reader, match func([]byte) bool) error {
	var data []byte
	for len(data) < 256 {
		if e := ctx.Err(); e != nil {
			return e
		}
		if in.Buffered() == 0 {
			if e := waitInput(ctx); e != nil {
				return e
			}
		}
		b, e := in.ReadByte()
		if e != nil {
			return e
		}
		if b == 3 || b == 27 && len(data) > 240 {
			return errors.New("fixture cancelled")
		}
		data = append(data, b)
		if match(data) {
			return nil
		}
	}
	return errors.New("fixture input did not match")
}
func waitCursorAt(ctx context.Context, d desktop.Desktop, p image.Point) bool {
	c, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	src, ok := d.(desktop.CursorSource)
	if !ok {
		return false
	}
	for {
		v, ch, e := src.CursorSnapshot(c)
		if e != nil {
			return false
		}
		dx, dy := v.Position.X-p.X, v.Position.Y-p.Y
		if v.Visible && v.Shape != nil && dx >= -4 && dx <= 4 && dy >= -4 && dy <= 4 {
			return true
		}
		select {
		case <-c.Done():
			return false
		case <-ch:
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func terminalAutoInput(ctx context.Context, in *bufio.Reader, d desktop.Desktop, r *report) error {
	sink, ok := d.(desktop.InputSink)
	if !ok {
		r.Input = "unsupported or permission unavailable"
		return nil
	}
	before, _, e := desktop.ReadPixels(ctx, d)
	if e != nil {
		return e
	}
	restore, e := prepareRawInput()
	if e != nil {
		r.Input = "not tested: raw terminal unavailable"
		return nil
	}
	defer restore()
	checkpattern.Begin(os.Stdout)
	defer checkpattern.End(os.Stdout)
	fmt.Fprint(os.Stdout, "\x1b[?1000h\x1b[?1006h")
	defer fmt.Fprint(os.Stdout, "\x1b[?1006l\x1b[?1000l")
	checkpattern.Paint(os.Stdout, checkpattern.Magenta)
	defer func() {
		if reset, ok := d.(desktop.InputResetter); ok {
			c, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = reset.ResetInput(c)
		}
	}()
	var a, b image.Point
	fixtureCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		f, _, err := desktop.ReadPixels(fixtureCtx, d)
		if err == nil {
			var ok bool
			a, b, ok = fixtureTargets(before.Buffer, f.Buffer)
			if ok && fixtureVisible(before.Buffer, f.Buffer, a, b) {
				break
			}
		}
		select {
		case <-fixtureCtx.Done():
			r.Input = "not tested: own fixture not visible on selected display"
			return nil
		case <-time.After(75 * time.Millisecond):
		}
	}
	original := autoCursor(ctx, d)
	defer func() {
		if original.Shape != nil && waitCursorAt(ctx, d, b) {
			c, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = sink.Input(c, desktop.Event{Kind: desktop.Pointer, Position: original.Position})
		}
	}()
	move := func(p image.Point, buttons uint8) error {
		return sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: p, Buttons: buttons})
	}
	if e = move(a, 0); e != nil {
		return e
	}
	first := waitCursorAt(ctx, d, a)
	if e = move(b, 0); e != nil {
		return e
	}
	second := waitCursorAt(ctx, d, b)
	if first && second {
		r.Cursor = "PASS independent shape and two injected positions"
	} else if r.Cursor == "" || strings.Contains(r.Cursor, "not tested") {
		r.Cursor = "position verification unavailable"
	}
	// Before clicking, freshly verify both targets still belong to our fixture.
	f, _, e := desktop.ReadPixels(ctx, d)
	if e != nil || !fixtureVisible(before.Buffer, f.Buffer, a, b) {
		r.Input = "not tested: fixture obscured before click"
		return nil
	}
	if e = move(b, 1); e != nil {
		return e
	}
	if e = move(b, 0); e != nil {
		return e
	}
	// No keyboard injection until the terminal itself observed the click. It
	// runs in raw alternate-screen mode, never a shell command prompt.
	clickCtx, cancelClick := context.WithTimeout(ctx, 2*time.Second)
	e = readFixture(clickCtx, in, func(v []byte) bool {
		return bytes.Contains(v, []byte("\x1b[<0;")) && bytes.Contains(v, []byte("M")) && bytes.Contains(v, []byte("m"))
	})
	cancelClick()
	if e != nil {
		r.Input = "not tested: terminal did not acknowledge click; no keys injected"
		return nil
	}
	r.Input = "PASS mouse click and move"
	fresh, _, err := desktop.ReadPixels(ctx, d)
	if err != nil || !fixtureVisible(before.Buffer, fresh.Buffer, b) {
		return nil
	}
	if e = sink.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'v', Down: true}); e == nil {
		e = sink.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'v'})
	}
	if e != nil {
		return e
	}
	k, kok := d.(desktop.PhysicalKeySink)
	t, tok := d.(desktop.TextSink)
	if !kok || !tok {
		r.NativeInput = "unsupported physical/Unicode interface"
		return nil
	}
	if e = k.KeyPhysical(ctx, desktop.KeyUsageA, true); e == nil {
		e = k.KeyPhysical(ctx, desktop.KeyUsageA, false)
	}
	if e != nil {
		return e
	}
	text := " ABC 中文测试"
	e = t.TypeText(ctx, text)
	expected := []byte("va" + text)
	if errors.Is(e, desktop.ErrUnsupportedInput) {
		text = " ABC"
		e = t.TypeText(ctx, text)
		expected = []byte("va" + text)
	}
	if e != nil {
		return e
	}
	keyCtx, cancelKey := context.WithTimeout(ctx, 3*time.Second)
	defer cancelKey()
	if e = readFixture(keyCtx, in, func(b []byte) bool { return bytes.Contains(b, expected) }); e != nil {
		r.NativeInput = "FAIL: terminal did not observe expected physical/Unicode sequence (check keyboard layout/focus)"
		return e
	}
	r.Input = "PASS automatic terminal mouse click and key"
	if strings.Contains(text, "中文") {
		r.NativeInput = "PASS physical HID A + Unicode Chinese observed by terminal"
	} else {
		r.NativeInput = "PASS physical HID A + mapped text; Chinese unsupported"
	}
	return nil
}
