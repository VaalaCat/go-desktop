package clipboard

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
)

func TestStoreNotificationDedupAndBounds(t *testing.T) {
	ctx := context.Background()
	s := NewStore()
	state, ch, e := s.Snapshot(ctx)
	if e != nil || state.Sequence != 0 {
		t.Fatal(state, e)
	}
	var buf bytes.Buffer
	if e = png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 2, 2))); e != nil {
		t.Fatal(e)
	}
	content := desktop.ClipboardContent{Text: "你好", PNG: buf.Bytes()}
	if e = s.Publish(content); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	default:
		t.Fatal("change not notified")
	}
	state, ch, e = s.Snapshot(ctx)
	if e != nil || state.Sequence != 1 {
		t.Fatal(state, e)
	}
	state.Content.PNG[0] ^= 0xff
	if e = s.Publish(content); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
		t.Fatal("identical state notified")
	default:
	}
	if e = s.Publish(desktop.ClipboardContent{Text: strings.Repeat("x", desktop.MaxClipboardBytes+1)}); e != desktop.ErrInvalidClipboard {
		t.Fatal(e)
	}
	if e = s.Publish(desktop.ClipboardContent{Text: "\xff"}); e != desktop.ErrInvalidClipboard {
		t.Fatal(e)
	}
	if e = s.Publish(desktop.ClipboardContent{PNG: []byte{1, 2}}); e != desktop.ErrInvalidClipboard {
		t.Fatal(e)
	}
	s.Fail(nil)
	select {
	case <-ch:
	default:
		t.Fatal("close did not wake")
	}
	if _, _, e = s.Snapshot(ctx); e != desktop.ErrUnsupportedClipboard {
		t.Fatal(e)
	}
}
