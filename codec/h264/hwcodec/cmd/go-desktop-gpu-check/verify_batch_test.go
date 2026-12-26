package main

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"image"
	"io"
	"testing"
	"time"
)

type batchMock struct {
	pending                []media.Sample
	delay, flushed, badPTS bool
	accepted               int
}

func (d *batchMock) Send(_ context.Context, s media.Sample) error {
	d.pending = append(d.pending, s)
	d.accepted++
	return nil
}
func (d *batchMock) Receive(context.Context) (*video.Picture, error) {
	if len(d.pending) == 0 {
		if d.flushed {
			return nil, io.EOF
		}
		return nil, video.ErrAgain
	}
	if d.delay && !d.flushed && len(d.pending) < 2 {
		return nil, video.ErrAgain
	}
	s := d.pending[0]
	d.pending = d.pending[1:]
	b, _ := frame.New(16, 16, 0)
	b.Pix[0] = byte(s.PTS / 3000)
	if d.badPTS {
		s.PTS++
	}
	return video.NewPixels(b, s.PTS, s.TimeScale, func() {
		for i := range b.Pix {
			b.Pix[i] = 0
		}
	})
}
func (d *batchMock) Flush(context.Context) error { d.flushed = true; return nil }
func (d *batchMock) Close() error                { return nil }
func TestVerifyVideoBatchBuffered(t *testing.T) {
	for _, delayed := range []bool{false, true} {
		d := &batchMock{delay: delayed}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		pics, buffered, e := verifyVideoBatch(ctx, d, image.Pt(16, 16), [][]byte{{1}, {2}})
		cancel()
		if e != nil || buffered != delayed || len(pics) != 2 || pics[0].Pix[0] != 1 || pics[1].Pix[0] != 2 || d.accepted != 2 {
			t.Fatal(pics, buffered, e)
		}
	}
}
func TestVerifySinglePictureDrained(t *testing.T) {
	d := &batchMock{delay: true}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	pics, buffered, e := verifyVideoBatch(ctx, d, image.Pt(16, 16), [][]byte{{1}})
	if e != nil || !buffered || len(pics) != 1 || d.accepted != 1 {
		t.Fatal(pics, buffered, e)
	}
}
func TestVerifyVideoBatchRejectsStalePTS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, _, e := verifyVideoBatch(ctx, &batchMock{badPTS: true}, image.Pt(16, 16), [][]byte{{1}}); e == nil {
		t.Fatal("accepted stale PTS")
	}
}
