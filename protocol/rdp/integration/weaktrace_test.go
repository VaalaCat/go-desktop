package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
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

type rdpTraceSample struct {
	Sequence, Latest int
	Phase            string
	AgeMS, ReceiveMS float64
}

type rdpTraceInput struct {
	Index     int
	Phase     string
	LatencyMS float64
}

type rdpTraceReport struct {
	FinalAlreadyExact                                   bool // confirmed matching static final canvas without a new wire update
	Mode                                                string
	Width, Height, Produced, OfferedInputs              int
	Frames                                              []rdpTraceSample
	Inputs                                              []rdpTraceInput
	PartialUpdates                                      int
	DownBytes, UpBytes, DownQueuePeak, UpQueuePeak      int64
	FinalAgeMS, FreshAfterRecoveryMS, RecoveryToFinalMS float64
}

func rdpTracePhase(seq int) string {
	switch {
	case seq <= 30:
		return "good"
	case seq <= 75:
		return "weak"
	case seq <= 85:
		return "stall"
	default:
		return "recovery"
	}
}

func rdpTraceProfiles(seq int) (testlink.Profile, testlink.Profile) {
	if seq <= 30 || seq >= 86 {
		return testlink.Profile{BitsPerSecond: 20_000_000, Delay: 15 * time.Millisecond, Jitter: 3 * time.Millisecond}, testlink.Profile{BitsPerSecond: 5_000_000, Delay: 15 * time.Millisecond, Jitter: 3 * time.Millisecond}
	}
	return testlink.Profile{BitsPerSecond: 1_000_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}, testlink.Profile{BitsPerSecond: 256_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}
}

func rdpTraceMS(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// TestRDPWeakDesktopTrace exercises the real TLS/RDP codec over the same
// profiles and 120-frame RGB24 trace used by the Native/RFB benchmark.
// Standard RDP may present partial surface updates without a source sequence.
// Report unmatched partial canvases explicitly rather than inferring their
// timestamp or requiring every update to be a complete acquisition.
func TestRDPWeakDesktopTrace(t *testing.T) {
	path := os.Getenv("GO_DESKTOP_WEAKNET_RGB")
	if path == "" {
		t.Skip("set GO_DESKTOP_WEAKNET_RGB to RGB24 trace")
	}
	const count, pairs = 120, 49
	w, h := 640, 360
	if size := os.Getenv("GO_DESKTOP_WEAKNET_SIZE"); size != "" {
		if _, e := fmt.Sscanf(size, "%dx%d", &w, &h); e != nil || w < 32 || h < 32 || int64(w)*int64(h) > frame.DefaultMaxPixels {
			t.Fatal("invalid trace size", size)
		}
	}
	for _, gfx := range []bool{false, true} {
		mode := "rdp-bitmap"
		if gfx {
			mode = "rdp-gfx"
		}
		t.Run(mode, func(t *testing.T) {
			raw, e := os.Open(path)
			if e != nil {
				t.Fatal(e)
			}
			defer raw.Close()
			st, e := raw.Stat()
			if e != nil || st.Size() != int64(w)*int64(h)*3*count {
				t.Fatal("unexpected trace byte count", e)
			}
			rgb := make([]byte, w*h*3)
			read := func() (*frame.Buffer, error) {
				if _, e := io.ReadFull(raw, rgb); e != nil {
					return nil, e
				}
				f, e := frame.New(w, h, 0)
				if e != nil {
					return nil, e
				}
				for i, j := 0, 0; i < len(rgb); i, j = i+3, j+4 {
					f.Pix[j], f.Pix[j+1], f.Pix[j+2], f.Pix[j+3] = rgb[i+2], rgb[i+1], rgb[i], 255
				}
				return f, nil
			}
			first, e := read()
			if e != nil {
				t.Fatal(e)
			}
			d, e := memory.NewOwned(first)
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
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
			down, up := rdpTraceProfiles(1)
			a, b, link := testlink.Pair(ctx, down, up)
			defer link.Close()
			done := make(chan error, 1)
			go func() { done <- s.ServeConn(ctx, a) }()
			c, e := client.Connect(ctx, b, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: w, Height: h, DisableGFX: !gfx, Timeout: 10 * time.Second})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			sum := sha256.Sum256(first.Pix)
			initialUpdates := 0
			for {
				f, e := c.ReadFrame(250 * time.Millisecond)
				if errors.Is(e, client.ErrNoUpdate) && ctx.Err() == nil {
					continue
				}
				if e != nil {
					t.Fatalf("initial RDP picture (%d updates): %v", initialUpdates, e)
				}
				initialUpdates++
				if f.Buffer != nil && sha256.Sum256(f.Buffer.Pix) == sum {
					break
				}
			}
			if c.GFXActive() != gfx {
				t.Fatal("graphics mismatch")
			}
			t.Logf("initial RDP picture exact after %d updates", initialUpdates)
			start := time.Now()
			report := rdpTraceReport{Mode: mode, Width: w, Height: h, Produced: count, OfferedInputs: pairs * 2, FreshAfterRecoveryMS: -1}
			type observation struct {
				at   time.Time
				hash [32]byte
			}
			var obs [count + 1]observation
			obs[1] = observation{start, sum}
			var produced atomic.Bool
			var finalBuffer *frame.Buffer
			var latest atomic.Int32
			latest.Store(1)
			var mu sync.Mutex
			producer := make(chan error, 1)
			go func() {
				tick := time.NewTicker(50 * time.Millisecond)
				defer tick.Stop()
				for seq := 2; seq <= count; seq++ {
					select {
					case <-ctx.Done():
						producer <- ctx.Err()
						return
					case <-tick.C:
					}
					if seq == 31 || seq == 76 || seq == 86 {
						down, up := rdpTraceProfiles(seq)
						if seq == 76 {
							down.StallUntil = time.Now().Add(500 * time.Millisecond)
						}
						link.Set(down, up)
					}
					f, e := read()
					if e != nil {
						producer <- e
						return
					}
					mu.Lock()
					obs[seq] = observation{time.Now(), sha256.Sum256(f.Pix)}
					latest.Store(int32(seq))
					mu.Unlock()
					if seq == count {
						finalBuffer = f
					}
					if e = d.PublishOwned(f); e != nil {
						producer <- e
						return
					}
				}
				produced.Store(true)
				producer <- nil
			}()
			type offered struct {
				at    time.Time
				phase string
			}
			var offers [pairs * 2]offered
			jobs := make(chan desktop.Event, pairs*2)
			generated, sent := make(chan error, 1), make(chan error, 1)
			go func() {
				defer close(jobs)
				tick := time.NewTicker(120 * time.Millisecond)
				defer tick.Stop()
				for i := 0; i < pairs; i++ {
					select {
					case <-ctx.Done():
						generated <- ctx.Err()
						return
					case <-tick.C:
					}
					for j, pressed := range []bool{true, false} {
						// RDP's physical scancode mapping uses ASCII keys, not
						// the arbitrary Unicode keysyms of the Native test.
						mu.Lock()
						offers[i*2+j] = offered{time.Now(), rdpTracePhase(int(latest.Load()))}
						mu.Unlock()
						jobs <- desktop.Event{Kind: desktop.Key, Keysym: uint32('a' + i%26), Down: pressed}
					}
				}
				generated <- nil
			}()
			go func() {
				for ev := range jobs {
					if e := c.SendInput(ev); e != nil {
						sent <- e
						return
					}
				}
				sent <- nil
			}()
			type inputResult struct {
				samples []rdpTraceInput
				err     error
			}
			inputs := make(chan inputResult, 1)
			go func() {
				result := inputResult{}
				for i := 0; i < pairs*2; i++ {
					select {
					case <-ctx.Done():
						result.err = ctx.Err()
						inputs <- result
						return
					case ev := <-d.Events():
						now := time.Now()
						mu.Lock()
						offer := offers[i]
						mu.Unlock()
						if offer.at.IsZero() || ev.Kind != desktop.Key || ev.Keysym != uint32('a'+(i/2)%26) || ev.Down != (i%2 == 0) {
							result.err = fmt.Errorf("unexpected RDP event %d: %v", i, ev)
							inputs <- result
							return
						}
						result.samples = append(result.samples, rdpTraceInput{i, offer.phase, rdpTraceMS(now.Sub(offer.at))})
					}
				}
				inputs <- result
			}()
			previous := 1
			lastHash := sum
			lastBuffer := first
			idle := 0
			for previous < count {
				f, e := c.ReadFrame(250 * time.Millisecond)
				now := time.Now()
				if errors.Is(e, client.ErrNoUpdate) && ctx.Err() == nil {
					idle++
					// If the producer settled on identical static pixels, RDP
					// need not issue an update. Require two idle reads and the
					// exact final hash; don't invent a new received frame.
					if produced.Load() && idle >= 2 && lastHash == obs[count].hash {
						report.FinalAlreadyExact = true
						report.FinalAgeMS = rdpTraceMS(now.Sub(obs[count].at))
						report.RecoveryToFinalMS = rdpTraceMS(now.Sub(obs[86].at))
						previous = count
					}
					continue
				}
				if e != nil {
					if produced.Load() && lastBuffer != nil && finalBuffer != nil && len(lastBuffer.Pix) == len(finalBuffer.Pix) {
						different := 0
						for i := 0; i < len(finalBuffer.Pix); i += 4 {
							if lastBuffer.Pix[i] != finalBuffer.Pix[i] || lastBuffer.Pix[i+1] != finalBuffer.Pix[i+1] || lastBuffer.Pix[i+2] != finalBuffer.Pix[i+2] {
								different++
							}
						}
						t.Logf("final displayed canvas differs in %d/%d pixels", different, w*h)
					}
					t.Fatalf("RDP trace last exact=%d partial=%d latest=%d: %v", previous, report.PartialUpdates, latest.Load(), e)
				}
				if f.Buffer == nil {
					t.Fatal("nil RDP display")
				}
				sum := sha256.Sum256(f.Buffer.Pix)
				lastHash, idle, lastBuffer = sum, 0, f.Buffer
				mu.Lock()
				seq, cur := 0, int(latest.Load())
				for i := cur; i >= previous; i-- {
					if obs[i].hash == sum {
						seq = i
						break
					}
				}
				var captured, recovered time.Time
				if seq > 0 {
					captured = obs[seq].at
				}
				recovered = obs[86].at
				mu.Unlock()
				if seq == 0 {
					report.PartialUpdates++
					continue
				}
				if seq == previous {
					continue
				}
				sample := rdpTraceSample{seq, cur, rdpTracePhase(cur), rdpTraceMS(now.Sub(captured)), rdpTraceMS(now.Sub(start))}
				report.Frames = append(report.Frames, sample)
				if report.FreshAfterRecoveryMS < 0 && cur >= 86 && sample.AgeMS <= 250 && cur-seq <= 3 {
					report.FreshAfterRecoveryMS = rdpTraceMS(now.Sub(recovered))
				}
				if seq == count {
					report.FinalAgeMS = sample.AgeMS
					report.RecoveryToFinalMS = rdpTraceMS(now.Sub(recovered))
				}
				previous = seq
			}
			if e := <-producer; e != nil {
				t.Fatal(e)
			}
			if e := <-generated; e != nil {
				t.Fatal(e)
			}
			if e := <-sent; e != nil {
				t.Fatal(e)
			}
			res := <-inputs
			if res.err != nil || len(res.samples) != pairs*2 {
				t.Fatal("RDP input", len(res.samples), res.err)
			}
			report.Inputs = res.samples
			report.DownBytes, report.UpBytes = link.Bytes()
			report.DownQueuePeak, report.UpQueuePeak = link.QueuePeak()
			if report.DownQueuePeak > testlink.QueueChunks || report.UpQueuePeak > testlink.QueueChunks {
				t.Fatal("queue exceeded bound")
			}
			if dest := os.Getenv("GO_DESKTOP_WEAKNET_JSON"); dest != "" {
				file, e := os.Create(dest + "-" + mode + ".json")
				if e != nil {
					t.Fatal(e)
				}
				e = json.NewEncoder(file).Encode(report)
				file.Close()
				if e != nil {
					t.Fatal(e)
				}
			}
			t.Logf("%s: %d exact matched pictures (%d partial updates), %d input transitions, down %d bytes, final age %.1fms", mode, len(report.Frames)+1, report.PartialUpdates, len(report.Inputs), report.DownBytes, report.FinalAgeMS)
			c.Close()
			cancel()
			link.Close()
			<-done
		})
	}
}
