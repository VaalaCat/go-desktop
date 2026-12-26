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
