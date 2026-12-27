package queue

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

func TestDatagramsBoundariesAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, e := NewDatagrams(2400)
		if e != nil {
			t.Fatal(e)
		}
		defer q.Close()
		p := bytes.Repeat([]byte{5}, 1200)
		if !q.TrySend(p) || !q.TrySend(p) || q.TrySend(p) {
			t.Fatal("outbound admission")
		}
		p[0] = 9
		if n, e := q.Drain(make([]byte, 1199)); n != 0 || !errors.Is(e, io.ErrShortBuffer) {
			t.Fatal(n, e)
		}
		o := make([]byte, 1200)
		if n, e := q.Drain(o); e != nil || n != 1200 || o[0] != 5 {
			t.Fatal(n, e, o[0])
		}
		time.Sleep(datagramMaxAge)
		if n, e := q.Drain(o); n != 0 || e != nil {
			t.Fatal("expired packet", n, e)
		}
		if n, e := q.Feed(p); n != 1200 || e != nil {
			t.Fatal(n, e)
		}
		if n, e := q.Feed(p); n != 1200 || e != nil {
			t.Fatal(n, e)
		}
		if n, e := q.Feed(p); n != 0 || !errors.Is(e, ErrFull) {
			t.Fatal(n, e)
		}
		got, e := q.Receive(context.Background())
		if e != nil || !bytes.Equal(p, got) {
			t.Fatal(e)
		}
		time.Sleep(datagramMaxAge)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, e = q.Receive(ctx); !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	})
}

func TestDatagramHostWakeOnlyForProtocolTraffic(t *testing.T) {
	d, err := NewDatagrams(512)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	wake := make(chan struct{}, 1)
	d.SetHostWake(wake)
	p := []byte{42}
	if _, err := d.Feed(p); err != nil {
		t.Fatal(err)
	}
	assertHostWake(t, wake, false)
	if _, err := d.Receive(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertHostWake(t, wake, true)
	if d.StateSnapshot().InputFree != 512 {
		t.Fatal("receive did not free feed space")
	}
	if !d.TrySend(p) {
		t.Fatal("send did not admit packet")
	}
	assertHostWake(t, wake, true)
	if n, err := d.Drain(p); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	assertHostWake(t, wake, false)
}
