package testlink

import (
	"bytes"
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

func TestOrderedBoundedLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		down := Profile{BitsPerSecond: 1_000_000, Delay: 50 * time.Millisecond, Jitter: 10 * time.Millisecond}
		up := Profile{BitsPerSecond: 2_000_000, Delay: 50 * time.Millisecond}
		a, b, l := Pair(ctx, down, up)
		defer l.Close()
		data := bytes.Repeat([]byte("exact ordered byte stream!"), 4096)
		done := make(chan error, 1)
		start := time.Now()
		go func() { _, e := a.Write(data); done <- e }()
		got := make([]byte, len(data))
		if _, e := io.ReadFull(b, got); e != nil || !bytes.Equal(got, data) {
			t.Fatal("stream not exact", e)
		}
		if e := <-done; e != nil {
			t.Fatal(e)
		}
		elapsed := time.Since(start)
		minTime := time.Duration(int64(len(data))*8*int64(time.Second)/down.BitsPerSecond) + down.Delay - down.Jitter
		if elapsed < minTime || elapsed > minTime+100*time.Millisecond {
			t.Fatal("serialization/propagation", elapsed, minTime)
		}
		synctest.Wait()
		if n, _ := l.Bytes(); n != int64(len(data)) {
			t.Fatal("byte count", n)
		}
		if p, _ := l.QueuePeak(); p > QueueChunks {
			t.Fatal("unbounded queue", p)
		}
		// Bidirectional control need not wait for the congested direction.
		go func() { _, e := b.Write([]byte("key")); done <- e }()
		k := make([]byte, 3)
		if _, e := io.ReadFull(a, k); e != nil || string(k) != "key" {
			t.Fatal("control", e)
		}
		if e := <-done; e != nil {
			t.Fatal(e)
		}
	})
}

func TestBoundedOrderedRetransmissionModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p := Profile{Delay: 150 * time.Millisecond, Jitter: 25 * time.Millisecond, BitsPerSecond: 2_000_000, LossPermille: 200, BurstEvery: 11, BurstLength: 3}
		a, b, l := Pair(ctx, p, p)
		defer l.Close()
		data := bytes.Repeat([]byte("loss model preserves order"), 4096)
		done := make(chan error, 1)
		go func() { _, e := a.Write(data); done <- e }()
		dst := make([]byte, len(data))
		if _, e := io.ReadFull(b, dst); e != nil || !bytes.Equal(data, dst) {
			t.Fatal(e)
		}
		if e := <-done; e != nil {
			t.Fatal(e)
		}
		if r, _ := l.Retries(); r == 0 {
			t.Fatal("loss fixture did not lose chunks")
		}
		if q, _ := l.QueuePeak(); q > QueueChunks {
			t.Fatal(q)
		}
	})
}
