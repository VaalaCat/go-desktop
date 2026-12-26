package memory

import (
	"context"
	"github.com/VaalaCat/go-desktop/frame"
	"testing"
)

func TestPublishOwnership(t *testing.T) {
	a, _ := frame.New(2, 2, 0)
	d, e := New(a)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	b, _ := frame.New(2, 2, 0)
	if e = d.PublishOwned(b); e != nil {
		t.Fatal(e)
	}
	f, _, e := d.Snapshot(context.Background())
	if e != nil || f.Buffer != b {
		t.Fatal("expected explicit ownership transfer", e)
	}
	a.Pix[0] = 123
	if e = d.Publish(a); e != nil {
		t.Fatal(e)
	}
	f, _, e = d.Snapshot(context.Background())
	a.Pix[0] = 99
	if e != nil || f.Buffer.Pix[0] != 123 {
		t.Fatal("borrowed publish retained", e)
	}
}
