package client

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	grdp "github.com/VaalaCat/go-desktop/protocol/rdp/internal/clientwire"
)

func TestClipboardOfferOwnership(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	img.Set(0, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	var b bytes.Buffer
	if e := png.Encode(&b, img); e != nil {
		t.Fatal(e)
	}
	content := desktop.ClipboardContent{Text: "文字 🙂", PNG: b.Bytes()}
	offer, e := prepareOffer(content)
	if e != nil || offer.Text != content.Text || offer.Image.At(0, 0) != img.At(0, 0) || len(offer.Files) != 0 {
		t.Fatalf("offer: %v", e)
	}
	want := offer.PNG[0]
	content.PNG[0] ^= 255
	if offer.PNG[0] != want {
		t.Fatal("caller mutation reached pending offer")
	}
	if _, e = prepareOffer(content); e == nil {
		t.Fatal("malformed PNG accepted")
	}
}
func TestClipboardAnnouncementAndClose(t *testing.T) {
	s := newClipboardState()
	before := s.changed
	s.announce(grdp.ClipboardFormats{Text: true, Image: true, Files: true})
	select {
	case <-before:
	default:
		t.Fatal("notification not closed")
	}
	if s.formats.Sequence != 1 || !s.formats.Text || !s.formats.Image {
		t.Fatal("missing format announcement")
	}
	ch := make(chan ClipboardResult, 1)
	s.pending = ch
	s.close()
	if v := <-ch; v.Err == nil {
		t.Fatal("pending request not cancelled")
	}
}

func TestClosePendingFileSizeDoesNotBlockOnNilChunk(t *testing.T) {
	s := newClipboardState()
	size := make(chan FileSizeResult, 1)
	s.fileSize = size
	done := make(chan struct{})
	go func() { s.close(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("close blocked on nil file chunk channel")
	}
	if r, ok := <-size; !ok || !errors.Is(r.Err, net.ErrClosed) {
		t.Fatalf("size response %+v %t", r, ok)
	}
	if _, ok := <-size; ok {
		t.Fatal("size channel stayed open")
	}
}
