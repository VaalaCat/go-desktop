package rfb

import (
	"context"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
)

// Delay each write by 40 ms to model a one-way path, not a claim about
// real TCP WAN behavior. Small solid frames fit in one buffered write.
type oneWay struct{ io.ReadWriteCloser }

func (c oneWay) Write(p []byte) (int, error) {
	time.Sleep(40 * time.Millisecond)
	return c.ReadWriteCloser.Write(p)
}
func TestContinuousSimulatedRTT(t *testing.T) {
	if os.Getenv("GO_DESKTOP_SIMULATED_RTT") != "1" {
		t.Skip("explicit simulated latency fixture")
	}
	for _, push := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		b, _ := frame.New(80, 60, 0)
		for i := 3; i < len(b.Pix); i += 4 {
			b.Pix[i] = 255
		}
		source, _ := memory.New(b)
		a, z := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- NewServer(source, ServerConfig{AllowNone: true}).ServeConn(ctx, oneWay{a}) }()
		c, e := Connect(ctx, oneWay{z}, ClientConfig{AllowNone: true, PreferTight: true, ContinuousUpdates: push})
		if e != nil {
			t.Fatal(e)
		}
		first := make(chan struct{})
		last := make(chan struct{})
		var once, finish sync.Once
		var count int
		var lats []time.Duration
		var sentAt [31]time.Time
		var mu sync.Mutex
		go func() {
			_ = c.Run(ctx, func(u frame.Update) error {
				if u.Buffer == nil {
					return nil
				}
				v := int(u.Buffer.Pix[0])
				if v == 0 {
					once.Do(func() { close(first) })
					return nil
				}
				mu.Lock()
				if v < 31 && !sentAt[v].IsZero() {
					count++
					lats = append(lats, time.Since(sentAt[v]))
				}
				if v == 30 {
					finish.Do(func() { close(last) })
				}
				mu.Unlock()
				return nil
			})
		}()
		select {
		case <-ctx.Done():
			t.Fatal("initial frame timeout")
		case <-first:
		}
		for i := 1; i <= 30; i++ {
			next := b.Clone()
			for j := 0; j < len(next.Pix); j += 4 {
				next.Pix[j] = byte(i)
			}
			mu.Lock()
			sentAt[i] = time.Now()
			mu.Unlock()
			source.PublishOwned(next)
			time.Sleep(33 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			t.Fatal("final frame timeout")
		case <-last:
		}
		mu.Lock()
		var avg time.Duration
		for _, d := range lats {
			avg += d
		}
		avg /= time.Duration(len(lats))
		t.Logf("push=%v unique frames %d/30 mean delivered-frame age %v (simulated 80ms RTT)", push, count, avg)
		mu.Unlock()
		c.Close()
		source.Close()
		cancel()
		<-done
	}
}
