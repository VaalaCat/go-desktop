package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

func clipboardFixture(phase int) desktop.ClipboardContent {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 16; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: byte(phase*73 + x*3), G: byte(phase*51 + y*4), B: 40, A: 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return desktop.ClipboardContent{Text: fmt.Sprintf("go-desktop clipboard %d 中文", phase), PNG: b.Bytes()}
}
func sameClipboard(a, b desktop.ClipboardContent) bool {
	return a.Text == b.Text && bytes.Equal(a.PNG, b.PNG)
}
func waitClipboard(ctx context.Context, src desktop.ClipboardSource, want desktop.ClipboardContent) error {
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for {
		v, ch, e := src.ClipboardSnapshot(c)
		if e != nil {
			return e
		}
		if sameClipboard(v.Content, want) {
			return nil
		}
		select {
		case <-c.Done():
			return c.Err()
		case <-ch:
		case <-time.After(40 * time.Millisecond):
		}
	}
}
