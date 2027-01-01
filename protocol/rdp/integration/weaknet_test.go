package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

// Actual TLS/RDP over a bounded impaired byte-stream. This isolates input
// during a large exact update; the common desktop trace matrix is separate.
// It does not simulate IP packet loss or prove physical display capture.
func TestRDPWeakLinkInputDuringPicture(t *testing.T) {
	if os.Getenv("GO_DESKTOP_RDP_WEAKNET") != "1" {
		t.Skip("opt-in weak link integration")
	}
	for _, gfx := range []bool{false, true} {
		t.Run(fmt.Sprintf("gfx=%v", gfx), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			const w, h = 640, 360
			initial, _ := frame.New(w, h, 0)
			for i := 3; i < len(initial.Pix); i += 4 {
				initial.Pix[i] = 255
			}
			d, e := memory.NewOwned(initial)
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			tlsCfg, pin := cert(t)
			s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
				if ci.User != "fixture" || ci.Password != "test-only" {
					return fmt.Errorf("fixture authorization")
				}
				return nil
			}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, AllowInput: true, LosslessGFX: gfx, FrameInterval: 50 * time.Millisecond})
			if e != nil {
				t.Fatal(e)
			}
			a, b, link := testlink.Pair(ctx, testlink.Profile{BitsPerSecond: 20_000_000, Delay: 15 * time.Millisecond}, testlink.Profile{BitsPerSecond: 5_000_000, Delay: 15 * time.Millisecond})
			defer link.Close()
			serveDone := make(chan error, 1)
			go func() { serveDone <- s.ServeConn(ctx, a) }()
			c, e := client.Connect(ctx, b, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: w, Height: h, DisableGFX: !gfx, Timeout: 10 * time.Second})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			readExact := func(want *frame.Buffer) error {
				for ctx.Err() == nil {
					f, e := c.ReadFrame(250 * time.Millisecond)
					if errors.Is(e, client.ErrNoUpdate) {
						continue
					}
					if e != nil {
						return e
					}
					if f.Buffer.Bounds() == want.Bounds() && bytes.Equal(f.Buffer.Pix, want.Pix) {
						return nil
					}
				}
				return ctx.Err()
			}
			if e = readExact(initial); e != nil {
				t.Fatal("initial RDP picture", e)
			}
			if c.GFXActive() != gfx {
				t.Fatal("negotiated graphics mismatch", gfx)
			}
			link.Set(testlink.Profile{BitsPerSecond: 1_000_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}, testlink.Profile{BitsPerSecond: 256_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond})
			changed, _ := frame.New(w, h, 0)
			rng := rand.New(rand.NewSource(721))
			rng.Read(changed.Pix)
			for i := 3; i < len(changed.Pix); i += 4 {
				changed.Pix[i] = 255
			}
			start := time.Now()
			if e = d.PublishOwned(changed); e != nil {
				t.Fatal(e)
			}
			type frameResult struct {
				err error
				at  time.Time
			}
			frameDone := make(chan frameResult, 1)
			go func() { e := readExact(changed); frameDone <- frameResult{e, time.Now()} }()
			const pairs = 20
			var mu sync.Mutex
			sent := make([]time.Time, 0, pairs*2)
			events := make(chan desktop.Event, pairs*2)
			generatorDone := make(chan struct{})
			go func() {
				defer close(events)
				defer close(generatorDone)
				tick := time.NewTicker(100 * time.Millisecond)
				defer tick.Stop()
				for i := 0; i < pairs; i++ {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
					}
					for _, down := range []bool{true, false} {
						ev := desktop.Event{Kind: desktop.Key, Keysym: uint32('a' + i%26), Down: down}
						mu.Lock()
						sent = append(sent, time.Now())
						mu.Unlock()
						events <- ev
					}
				}
			}()
			sendDone := make(chan error, 1)
			go func() {
				for ev := range events {
					if e := c.SendInput(ev); e != nil {
						sendDone <- e
						return
					}
				}
				sendDone <- nil
			}()
			var ages []float64
			for i := 0; i < pairs*2; i++ {
				select {
				case ev := <-d.Events():
					if ev.Kind != desktop.Key || ev.Keysym != uint32('a'+(i/2)%26) || ev.Down != (i%2 == 0) {
						t.Fatalf("input %d %v", i, ev)
					}
					mu.Lock()
					if len(sent) <= i {
						mu.Unlock()
						t.Fatal("unexpected input before offered")
					}
					age := time.Since(sent[i])
					mu.Unlock()
					ages = append(ages, float64(age)/float64(time.Millisecond))
				case <-ctx.Done():
					t.Fatalf("only %d/%d events delivered", i, pairs*2)
				}
			}
			<-generatorDone
			if e = <-sendDone; e != nil {
				t.Fatal(e)
			}
			received := <-frameDone
			if received.err != nil {
				t.Fatal("final exact RDP", received.err)
			}
			sort.Float64s(ages)
			p95 := ages[(len(ages)*95+99)/100-1]
			down, up := link.Bytes()
			t.Logf("RDP gfx=%v input %d/%d P95 %.1fms, all exact pixels received by %.1fms; down/up bytes %d/%d", gfx, len(ages), pairs*2, p95, float64(received.at.Sub(start))/float64(time.Millisecond), down, up)
			c.Close()
			cancel()
			link.Close()
			<-serveDone
		})
	}
}
