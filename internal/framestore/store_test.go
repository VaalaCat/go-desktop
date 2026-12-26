package framestore

import (
	"bytes"
	"context"
	"errors"
	"image"
	"testing"
	"time"
)

func TestPaddedBorrowedFrameIsCopiedAndOpaque(t *testing.T) {
	s := NewStore(100)
	defer s.Close()
	p := []byte{1, 2, 3, 0, 4, 5, 6, 0, 99, 99, 99, 99, 7, 8, 9, 0, 10, 11, 12, 0, 88, 88, 88, 88}
	if e := s.PublishBGRA(p, 12, 2, 2, time.Now()); e != nil {
		t.Fatal(e)
	}
	f, ch, e := s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	want := []byte{1, 2, 3, 255, 4, 5, 6, 255, 7, 8, 9, 255, 10, 11, 12, 255}
	if !bytes.Equal(f.Buffer.Pix, want) {
		t.Fatal(f.Buffer.Pix)
	}
	for i := range p {
		p[i] = 0
	} // native buffer returned to pool / reused
	if !bytes.Equal(f.Buffer.Pix, want) {
		t.Fatal("retained borrowed bytes")
	}
	if e = s.PublishBGRA(p, 12, 2, 2, time.Now()); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	default:
		t.Fatal("notifier did not close")
	}
	newFrame, _, e := s.Snapshot(context.Background())
	if e != nil || newFrame.Sequence != f.Sequence+1 {
		t.Fatal(newFrame, e)
	}
	if !bytes.Equal(f.Buffer.Pix, want) {
		t.Fatal("old snapshot mutated")
	}
}
func TestFirstFrameWaitAndFailure(t *testing.T) {
	s := NewStore(10)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, _, e := s.Snapshot(ctx); done <- e }()
	fail := errors.New("stream stopped")
	s.Fail(fail)
	if e := <-done; !errors.Is(e, fail) {
		t.Fatal(e)
	}
	if e := s.PublishBGRA(make([]byte, 4), 4, 1, 1, time.Now()); !errors.Is(e, fail) {
		t.Fatal(e)
	}
}
func TestInvalidLayoutAndLimit(t *testing.T) {
	s := NewStore(4)
	for _, x := range []struct {
		pix          []byte
		stride, w, h int
	}{{nil, 4, 1, 1}, {make([]byte, 8), 3, 2, 1}, {make([]byte, 64), 16, 4, 4}, {make([]byte, 4), 4, 1, 0}} {
		if e := s.PublishBGRA(x.pix, x.stride, x.w, x.h, time.Now()); e == nil {
			t.Fatal("accepted invalid layout", x)
		}
	}
}

func TestDuplicateVisualFrameDoesNotPublish(t *testing.T) {
	s := NewStore(20)
	defer s.Close()
	p := []byte{1, 2, 3, 0, 4, 5, 6, 0, 9, 9, 9, 9}
	if e := s.PublishBGRA(p, 12, 2, 1, time.Now()); e != nil {
		t.Fatal(e)
	}
	a, ch, e := s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	p[3] = 255
	p[7] = 7
	p[8] = 1
	if e = s.PublishBGRA(p, 12, 2, 1, time.Now()); e != nil {
		t.Fatal(e)
	}
	b, ch2, e := s.Snapshot(context.Background())
	if e != nil || b.Sequence != a.Sequence || b.Buffer != a.Buffer || ch != ch2 {
		t.Fatal("identical visible frame published", e)
	}
	p[6] = 7
	if e = s.PublishBGRA(p, 12, 2, 1, time.Now()); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	default:
		t.Fatal("change missed")
	}
}
func BenchmarkStoreIdle1080p(b *testing.B) {
	s := NewStore(0)
	defer s.Close()
	p := make([]byte, 1920*1080*4)
	for i := 3; i < len(p); i += 4 {
		p[i] = 255
	}
	s.PublishBGRA(p, 1920*4, 1920, 1080, time.Now())
	b.ReportAllocs()
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if e := s.PublishBGRA(p, 1920*4, 1920, 1080, time.Now()); e != nil {
			b.Fatal(e)
		}
	}
}

func TestPatchIsImmutableAndHintRelative(t *testing.T) {
	s := NewStore(100)
	defer s.Close()
	p := make([]byte, 4*4*4)
	if e := s.PublishBGRA(p, 16, 4, 4, time.Now()); e != nil {
		t.Fatal(e)
	}
	a, ch, e := s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	r := image.Rect(1, 1, 3, 2)
	patch := []byte{1, 2, 3, 0, 4, 5, 6, 0}
	if e = s.PublishPatch(patch, 8, r, time.Now()); e != nil {
		t.Fatal(e)
	}
	b, _, e := s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if b.DamageBase != a.Sequence || len(b.Damage) != 1 || b.Damage[0] != r || b.Sequence != a.Sequence+1 {
		t.Fatal(b)
	}
	if !bytes.Equal(b.Buffer.Row(1, 1, 2), []byte{1, 2, 3, 255, 4, 5, 6, 255}) || !bytes.Equal(a.Buffer.Row(1, 1, 2), []byte{0, 0, 0, 255, 0, 0, 0, 255}) {
		t.Fatal("patch or ownership invalid")
	}
	select {
	case <-ch:
	default:
		t.Fatal("no notification")
	}
	patch[0] = 99
	if b.Buffer.Row(1, 1, 1)[0] != 1 {
		t.Fatal("borrowed patch retained")
	}
}

func TestSparsePixelSnapshotSharesUnchangedRowsAndCachesMaterialization(t *testing.T) {
	s := NewStore(0)
	defer s.Close()
	const w, h = 192, 80
	p := make([]byte, w*h*4)
	if err := s.PublishBGRA(p, w*4, w, h, time.Time{}); err != nil {
		t.Fatal(err)
	}
	a, changed, err := s.PixelSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := image.Rect(3, 17, 6, 33) // overlaps two unrelated row bands
	patch := make([]byte, r.Dx()*r.Dy()*4)
	for i := 0; i < len(patch); i += 4 {
		patch[i] = 9
	}
	if err = s.PublishPatch(patch, r.Dx()*4, r, time.Time{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("missing update")
	}
	b, updated, err := s.PixelSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a.Sequence+1 != b.Sequence || b.DamageBase != a.Sequence {
		t.Fatalf("bad sequence %#v", b)
	}
	oldRow, nextRow := a.Buffer.Row(1, 0, w), b.Buffer.Row(1, 0, w)
	if &oldRow[0] != &nextRow[0] {
		t.Fatal("unrelated row band was copied")
	}
	if a.Buffer.Row(17, 3, 1)[0] != 0 || b.Buffer.Row(17, 3, 1)[0] != 9 {
		t.Fatal("snapshot mutation or patch lost")
	}
	patch[0] = 99
	if b.Buffer.Row(17, 3, 1)[0] != 9 {
		t.Fatal("borrowed patch retained")
	}
	full, ch, err := s.Snapshot(context.Background())
	if err != nil || updated != ch || full.Sequence != b.Sequence {
		t.Fatal("materialization changed snapshot identity")
	}
	if full.Buffer != b.Materialize().Buffer {
		t.Fatal("materialization not cached")
	}
	if full.Buffer.Row(32, 5, 1)[0] != 9 || full.Buffer.Row(33, 5, 1)[0] != 0 {
		t.Fatal("materialized pixels mismatch")
	}
}

func TestOwnedBGRAAdoptsAllocation(t *testing.T) {
	s := NewStore(10)
	defer s.Close()
	p := []byte{1, 2, 3, 0, 4, 5, 6, 0}
	if e := s.PublishOwnedBGRA(p, 2, 1, time.Time{}); e != nil {
		t.Fatal(e)
	}
	f, _, e := s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if &f.Buffer.Pix[0] != &p[0] || p[3] != 255 || p[7] != 255 {
		t.Fatal("owned allocation was copied or alpha incorrect")
	}
}

func TestFullBorrowedSparseCaptureSharesBandsAndExactHints(t *testing.T) {
	s := NewStore(0)
	defer s.Close()
	const w, h = 64, 96
	p := make([]byte, w*h*4)
	if e := s.PublishBGRA(p, w*4, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	a, _, e := s.PixelSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	p[(2*w+3)*4] = 123
	p[(80*w+61)*4+2] = 222
	if e = s.PublishBGRA(p, w*4, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	b, _, e := s.PixelSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if a.Sequence != b.DamageBase || len(b.Damage) != 2 || !image.Pt(3, 2).In(b.Damage[0]) || !image.Pt(61, 80).In(b.Damage[1]) {
		t.Fatalf("invalid hints: %+v", b.Damage)
	}
	o, n := a.Buffer.Row(32, 0, w), b.Buffer.Row(32, 0, w)
	if &o[0] != &n[0] {
		t.Fatal("unchanged full-capture band copied")
	}
	for i := range p {
		p[i] = 0
	}
	if b.Buffer.Row(2, 3, 1)[0] != 123 || b.Buffer.Row(80, 61, 1)[2] != 222 {
		t.Fatal("borrowed source escaped capture store")
	}
	if a.Buffer.Row(2, 3, 1)[0] != 0 {
		t.Fatal("old snapshot changed")
	}
}

func TestDenseOwnedPatchAdoptsWithoutWholeBandClone(t *testing.T) {
	s := NewStore(0)
	defer s.Close()
	const w, h = 128, 64
	if e := s.PublishBGRA(make([]byte, w*h*4), w*4, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	a, _, e := s.PixelSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	r := image.Rect(8, 0, w-8, h)
	p := make([]byte, r.Dx()*r.Dy()*4)
	for i := 0; i < len(p); i += 4 {
		p[i] = 199
	}
	if e = s.PublishOwnedPatch(p, r, time.Time{}); e != nil {
		t.Fatal(e)
	}
	b, _, e := s.PixelSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if &b.Buffer.Row(0, r.Min.X, 1)[0] != &p[0] {
		t.Fatal("owned band payload was copied")
	}
	if a.Buffer.Row(0, r.Min.X, 1)[0] != 0 || b.Buffer.Row(0, r.Min.X, 1)[0] != 199 || b.Buffer.Row(0, 0, 1)[0] != 0 {
		t.Fatal("old snapshot or untouched margin altered")
	}
}
