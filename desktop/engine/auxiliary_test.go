package engine

import (
	"context"
	"errors"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
)

type auxDesktop struct {
	desktop.Desktop
	clip   desktop.ClipboardContent
	seq    uint64
	notify chan struct{}
	cursor desktop.Cursor
}

func (d *auxDesktop) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return desktop.ClipboardSnapshot{Sequence: d.seq, Content: d.clip.Clone()}, d.notify, nil
}
func (d *auxDesktop) SetClipboard(_ context.Context, content desktop.ClipboardContent) error {
	d.clip = content.Clone()
	d.seq++
	close(d.notify)
	d.notify = make(chan struct{})
	return nil
}
func (d *auxDesktop) CursorSnapshot(context.Context) (desktop.Cursor, <-chan struct{}, error) {
	return d.cursor, d.notify, nil
}
func (d *auxDesktop) Close() error { close(d.notify); return d.Desktop.Close() }

type auxProvider struct{ *provider }

func (p *auxProvider) Open(ctx context.Context, s desktop.Spec) (desktop.Desktop, error) {
	d, err := p.provider.Open(ctx, s)
	if err != nil {
		return nil, err
	}
	return &auxDesktop{Desktop: d, seq: 1, notify: make(chan struct{}), clip: desktop.ClipboardContent{Text: "fixture"}, cursor: desktop.Cursor{ShapeID: 1, Shape: image.NewNRGBA(image.Rect(0, 0, 2, 2)), Visible: true}}, nil
}
func TestAuxiliaryViewOwnershipAndSwitch(t *testing.T) {
	ctx := context.Background()
	p := &auxProvider{&provider{}}
	s, err := Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	read := s.Attach(false)
	write := s.Attach(true)
	other := s.Attach(true)
	defer read.Close()
	defer write.Close()
	defer other.Close()
	if _, ok := read.(desktop.ClipboardSink); ok {
		t.Fatal("read-only view has clipboard mutation")
	}
	first, changed, err := read.(desktop.ClipboardSource).ClipboardSnapshot(ctx)
	if err != nil || first.Sequence != 1 || first.Content.Text != "fixture" {
		t.Fatal(first, err)
	}
	if err := write.(desktop.ClipboardSink).SetClipboard(ctx, desktop.ClipboardContent{Text: "test"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("missing notification")
	}
	if err := other.(desktop.ClipboardSink).SetClipboard(ctx, desktop.ClipboardContent{Text: "conflict"}); !errors.Is(err, ErrControlBusy) {
		t.Fatal(err)
	}
	second, change, err := read.(desktop.ClipboardSource).ClipboardSnapshot(ctx)
	if err != nil || second.Sequence != 2 || second.Content.Text != "test" {
		t.Fatal(second, err)
	}
	cursor, _, err := read.(desktop.CursorSource).CursorSnapshot(ctx)
	if err != nil || !cursor.Visible || cursor.ShapeID == 0 {
		t.Fatal(cursor, err)
	}
	if err := s.Switch(ctx, desktop.Spec{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-change:
	default:
		t.Fatal("switch didn't notify")
	}
	third, _, err := read.(desktop.ClipboardSource).ClipboardSnapshot(ctx)
	if err != nil || third.Sequence <= second.Sequence {
		t.Fatal(third, err)
	}
	newCursor, _, err := read.(desktop.CursorSource).CursorSnapshot(ctx)
	if err != nil || newCursor.ShapeID <= cursor.ShapeID {
		t.Fatal(newCursor, err)
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	if err := other.(desktop.ClipboardSink).SetClipboard(ctx, desktop.ClipboardContent{Text: "new owner"}); err != nil {
		t.Fatal(err)
	}
}
