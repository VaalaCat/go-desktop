package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

type weakFrameSample struct {
	Sequence, Latest   uint64
	Phase              string
	ReceiveMS, AgeMS   float64
	DownBytes, UpBytes int64
	Kind               string
	PSNR               *float64
}
type weakInputSample struct {
	Index     int
	Phase     string
	LatencyMS float64
}
type weakTraceReport struct {
	Pacing                                              []PacingSample
	Mode                                                string
	Width, Height, Produced, OfferedInputs              int
	Frames                                              []weakFrameSample
	Inputs                                              []weakInputSample
	DownBytes, UpBytes, DownQueuePeak, UpQueuePeak      int64
	RecoveryToFinalMS, FreshAfterRecoveryMS, FinalAgeMS float64
}
type weakObservedFrame struct {
	at   time.Time
	hash [32]byte
}

func weakMS(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
func weakPhase(s uint64) string {
	switch {
	case s <= 30:
		return "good"
	case s <= 75:
		return "weak"
	case s <= 85:
		return "stall"
	default:
		return "recovery"
	}
}
func weakProfiles(s uint64) (testlink.Profile, testlink.Profile) {
	switch weakPhase(s) {
	case "good", "recovery":
		return testlink.Profile{BitsPerSecond: 20_000_000, Delay: 15 * time.Millisecond, Jitter: 3 * time.Millisecond}, testlink.Profile{BitsPerSecond: 5_000_000, Delay: 15 * time.Millisecond, Jitter: 3 * time.Millisecond}
	default:
		p := testlink.Profile{BitsPerSecond: 1_000_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}
		return p, testlink.Profile{BitsPerSecond: 256_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}
	}
}

// TestWeakLinkDesktopTrace is an opt-in actual codec and session integration
// benchmark using caller supplied RGB24 trace frames, not a fake video codec.
// Tests run inside one process; throughput and frame/input age include the
// local transport model, producer and receiver contention. No physical RTT,
// packet loss, or OS-capture performance is claimed. Every received frame is
// hash-checked against the source generation; missing intermediate frames
// are allowed because exact delivery of the latest state defines this mode.
// The opt-in hybrid-jpeg mode is separately labeled and evaluates lossy
// rendering quality, then requires exact idle repair of the final frame.
func TestWeakLinkDesktopTrace(t *testing.T) {
	path := os.Getenv("GO_DESKTOP_WEAKNET_RGB")
	if path == "" {
		t.Skip("set GO_DESKTOP_WEAKNET_RGB to RGB24 trace")
	}
	const count = 120
	w, h := 640, 360
	if size := os.Getenv("GO_DESKTOP_WEAKNET_SIZE"); size != "" {
		if _, e := fmt.Sscanf(size, "%dx%d", &w, &h); e != nil || w < 32 || h < 32 || int64(w)*int64(h) > frame.DefaultMaxPixels {
			t.Fatal("invalid trace size", size)
		}
	}
	modes := []string{"pull", "paced"}
	if m := os.Getenv("GO_DESKTOP_WEAKNET_MODE"); m != "" {
		modes = []string{m}
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			raw, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			stat, err := raw.Stat()
			if err != nil || stat.Size() != int64(w)*int64(h)*3*count {
				t.Fatalf("expected 120 RGB24 frames %dx%d: %v %v", w, h, stat, err)
			}
			rgb := make([]byte, w*h*3)
			read := func() (*frame.Buffer, error) {
				if _, e := io.ReadFull(raw, rgb); e != nil {
					return nil, e
				}
				b, e := frame.New(w, h, 0)
				if e != nil {
					return nil, e
				}
				for i, j := 0, 0; i < len(rgb); i, j = i+3, j+4 {
					b.Pix[j], b.Pix[j+1], b.Pix[j+2], b.Pix[j+3] = rgb[i+2], rgb[i+1], rgb[i], 255
				}
				return b, nil
			}
			first, err := read()
			if err != nil {
				t.Fatal(err)
			}
			source, err := memory.NewOwned(first)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			down, up := weakProfiles(1)
			a, b, link := testlink.Pair(ctx, down, up)
			defer link.Close()
			var pacingMu sync.Mutex
			var pacingSamples []PacingSample
			cfg := ServerConfig{TrustedStream: true, AllowInput: true, VideoFPS: 20}
			requested := FeatureFrames | FeatureInput
			hybrid := mode == "hybrid-jpeg" || mode == "hybrid-low-latency"
			isRFB := mode == "rfb"
			if mode == "paced" || hybrid {
				cfg.Pacing = &PacingPolicy{MinFPS: 5, OnSample: func(v PacingSample) { pacingMu.Lock(); pacingSamples = append(pacingSamples, v); pacingMu.Unlock() }}
			} else if mode != "pull" && !isRFB {
				t.Fatal("unknown mode", mode)
			}
			if mode == "hybrid-low-latency" {
				cfg.Pacing.TargetPictureLatency = 120 * time.Millisecond
			}
			if hybrid {
				cfg.Hybrid = &AdaptiveVideoPolicy{}
				cfg.AllowJPEG = true
				requested |= FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact
			}
			serverDone := make(chan error, 1)
			var client *Client
			var vnc *rfb.Client
			var nextVisual func(context.Context) (VisualUpdate, error)
			var sendInput func(context.Context, desktop.Event) error
			bounds := image.Rect(0, 0, w, h)
			if isRFB {
				go func() {
					serverDone <- rfb.NewServer(source, rfb.ServerConfig{AllowNone: true, WriteTimeout: 20 * time.Second}).ServeConn(ctx, a)
				}()
				vnc, err = rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true})
				if err != nil {
					t.Fatal(err)
				}
				defer vnc.Close()
				incremental := false
				nextVisual = func(ctx context.Context) (VisualUpdate, error) {
					if e := vnc.Request(bounds, incremental); e != nil {
						return VisualUpdate{}, e
					}
					incremental = true
					u, e := vnc.ReadUpdate()
					return VisualUpdate{Mode: VisualLossless, Frame: frame.Frame{Buffer: u.Buffer}}, e
				}
				sendInput = func(ctx context.Context, e desktop.Event) error { return vnc.SendInput(e) }
			} else {
				go func() { serverDone <- NewServer(source, cfg).ServeConn(ctx, a) }()
				client, err = Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: requested, BorrowFrameBuffers: true})
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				nextVisual = client.NextVisual
				sendInput = client.Input
			}
			initialVisual, err := nextVisual(ctx)
			initial := initialVisual.Frame
			if err != nil || initialVisual.Mode != VisualLossless || (!isRFB && initial.Sequence != 1) || initial.Buffer == nil || sha256.Sum256(initial.Buffer.Pix) != sha256.Sum256(first.Pix) {
				t.Fatal("initial frame", err)
			}
			start := time.Now()
			const keyPairs = 49 // 5.88 seconds at 120 ms per pair, independent of transport.
			report := weakTraceReport{Mode: mode, Width: w, Height: h, Produced: count, OfferedInputs: keyPairs * 2}
			var display *frame.Buffer
			var qualityRGB []byte
			if hybrid {
				display = initial.Buffer.Clone()
				qualityRGB = make([]byte, w*h*3)
			}
			var latest atomic.Uint64
			latest.Store(1)
			var mu sync.Mutex
			observed := make([]weakObservedFrame, count+1)
			observed[1] = weakObservedFrame{start, sha256.Sum256(first.Pix)}
			producerDone := make(chan error, 1)
			go func() {
				tick := time.NewTicker(50 * time.Millisecond)
				defer tick.Stop()
				for seq := uint64(2); seq <= count; seq++ {
					select {
					case <-ctx.Done():
						producerDone <- ctx.Err()
						return
					case <-tick.C:
					}
					// Change conditions at defined source generations; the duration is
					// reported from actual timestamps, not assumed from tick count.
					if seq == 31 || seq == 86 {
						d, u := weakProfiles(seq)
						link.Set(d, u)
					}
					if seq == 76 {
						d, u := weakProfiles(seq)
						d.StallUntil = time.Now().Add(500 * time.Millisecond)
						link.Set(d, u)
					}
					f, e := read()
					if e != nil {
						producerDone <- e
						return
					}
					capture := weakObservedFrame{time.Now(), sha256.Sum256(f.Pix)}
					mu.Lock()
					observed[seq] = capture
					mu.Unlock()
					latest.Store(seq)
					if e = source.PublishOwned(f); e != nil {
						producerDone <- e
						return
					}
				}
				// A standard VNC incremental request need not emit a frame
				// if the final source pixels match an earlier image. Request
				// a final refresh so the exact final display is observable.
				if isRFB {
					if e := vnc.Request(bounds, false); e != nil {
						producerDone <- e
						return
					}
				}
				producerDone <- nil
			}()
			// Source events are timestamped on arrival, not when the asynchronous
			// client write returns. Both press and release are checked in wire order.
			type sentEvent struct {
				at    time.Time
				phase string
			}
			var sent []sentEvent
			var inputs []weakInputSample
			var inputErr error
			jobs := make(chan desktop.Event, keyPairs*2)
			generatedDone := make(chan error, 1)
			sendDone := make(chan error, 1)
			recvDone := make(chan struct{})
			go func() {
				defer close(recvDone)
				for {
					select {
					case <-ctx.Done():
						return
					case ev := <-source.Events():
						now := time.Now()
						mu.Lock()
						i := len(inputs)
						if i >= len(sent) || ev.Kind != desktop.Key || ev.Keysym != uint32(0x01000041+i/2) || ev.Down != (i%2 == 0) {
							inputErr = fmt.Errorf("unexpected input %d %#v", i, ev)
						} else {
							inputs = append(inputs, weakInputSample{i, sent[i].phase, weakMS(now.Sub(sent[i].at))})
						}
						mu.Unlock()
					}
				}
			}()
			// Input is generated at a fixed offered schedule in an independent,
			// bounded queue. A blocked writer cannot coalesce later key events.
			// Latency includes time spent waiting for client credit.
			go func() {
				defer close(jobs)
				timer := time.NewTimer(time.Until(start.Add(120 * time.Millisecond)))
				defer timer.Stop()
				for i := 0; i < keyPairs; i++ {
					select {
					case <-ctx.Done():
						generatedDone <- ctx.Err()
						return
					case <-timer.C:
					}
					for _, pressed := range []bool{true, false} {
						ev := desktop.Event{Kind: desktop.Key, Keysym: uint32(0x01000041 + i), Down: pressed}
						mu.Lock()
						sent = append(sent, sentEvent{time.Now(), weakPhase(latest.Load())})
						mu.Unlock()
						select {
						case jobs <- ev:
						case <-ctx.Done():
							generatedDone <- ctx.Err()
							return
						}
					}
					if i+1 < keyPairs {
						timer.Reset(time.Until(start.Add(time.Duration(i+2) * 120 * time.Millisecond)))
					}
				}
				generatedDone <- nil
			}()
			go func() {
				for ev := range jobs {
					if e := sendInput(ctx, ev); e != nil {
						sendDone <- e
						return
					}
				}
				sendDone <- nil
			}()
			// A single consumer is representative of a synchronous viewer,
			// with the native session's real negotiated window and exact decoder.
			prior := uint64(1)
			priorMode := VisualLossless
			finalExact := false
			for !finalExact {
				v, e := nextVisual(ctx)
				now := time.Now()
				if e != nil {
					t.Fatal("read trace", e)
				}
				seq := v.Sequence()
				if isRFB {
					// Standard RFB has no source sequence on the wire.
					// Infer freshness from exact visual equality only; if
					// several captures have identical pixels, the display
					// already matches the most recent such acquisition.
					if v.Frame.Buffer == nil {
						t.Fatal("nil RFB framebuffer")
					}
					sum := sha256.Sum256(v.Frame.Buffer.Pix)
					mu.Lock()
					for i := latest.Load(); i >= prior; i-- {
						if observed[i].hash == sum {
							seq = i
							break
						}
						if i == prior {
							break
						}
					}
					mu.Unlock()
					if seq == 0 {
						t.Fatal("RFB frame did not match a source generation", prior)
					}
					if seq == prior && seq < count {
						continue
					}
				}
				repair := seq == prior && priorMode == VisualRaster && v.Mode == VisualLossless && v.Reset
				if seq < prior || seq == prior && !repair || seq > count {
					t.Fatal("sequence", prior, seq, v.Mode)
				}
				mu.Lock()
				want := observed[seq]
				mu.Unlock()
				if want.at.IsZero() {
					t.Fatal("missing source generation", seq)
				}
				sample := weakFrameSample{Sequence: seq, Latest: latest.Load(), Kind: "exact"}
				switch v.Mode {
				case VisualLossless:
					if sha256.Sum256(v.Frame.Buffer.Pix) != want.hash {
						t.Fatal("source generation mismatch", seq)
					}
					if hybrid {
						copy(display.Pix, v.Frame.Buffer.Pix)
					}
					finalExact = seq == count
				case VisualRaster:
					if !hybrid {
						t.Fatal("unexpected JPEG")
					}
					sample.Kind = "jpeg"
					for _, tile := range v.Raster.Rects {
						img, err := tile.Decode()
						if err != nil || img.Bounds().Size() != tile.Rect.Size() {
							t.Fatal("JPEG render", err)
						}
						for y := 0; y < tile.Rect.Dy(); y++ {
							row := display.Row(tile.Rect.Min.Y+y, tile.Rect.Min.X, tile.Rect.Dx())
							for x := 0; x < tile.Rect.Dx(); x++ {
								r, g, b, _ := img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y).RGBA()
								row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = byte(b>>8), byte(g>>8), byte(r>>8), 255
							}
						}
					}
					now = time.Now()
					sample.Latest = latest.Load()
					// Compare the complete reconstructed display, including
					// retained areas, not just the newly sent JPEG rectangles.
					if _, err := raw.ReadAt(qualityRGB, int64(seq-1)*int64(len(qualityRGB))); err != nil {
						t.Fatal(err)
					}
					var sq uint64
					for i, j := 0, 0; i < len(qualityRGB); i, j = i+3, j+4 {
						for k := 0; k < 3; k++ {
							d := int(display.Pix[j+k]) - int(qualityRGB[i+2-k])
							sq += uint64(d * d)
						}
					}
					psnr := 99.0
					if sq != 0 {
						psnr = 10 * math.Log10(255*255/(float64(sq)/float64(len(qualityRGB))))
					}
					sample.PSNR = &psnr
				default:
					t.Fatal("unexpected visual mode", v.Mode)
				}
				// Timing includes JPEG decode/render (but not quality scoring).

				sample.Phase = weakPhase(sample.Latest)
				sample.ReceiveMS = weakMS(now.Sub(start))
				sample.AgeMS = weakMS(now.Sub(want.at))
				sample.DownBytes, sample.UpBytes = link.Bytes()
				report.Frames = append(report.Frames, sample)
				prior, priorMode = seq, v.Mode
			}
			if e := <-producerDone; e != nil {
				t.Fatal(e)
			}
			if e := <-generatedDone; e != nil {
				t.Fatal("input generator", e)
			}
			if e := <-sendDone; e != nil {
				t.Fatal("input sender", e)
			}
			// Allow the independently delivered final input acknowledgement to
			// settle even after the last picture. Never silently ignore a refusal.
			timeout := time.NewTimer(3 * time.Second)
			defer timeout.Stop()
			wait := time.NewTicker(5 * time.Millisecond)
			defer wait.Stop()
			for {
				mu.Lock()
				n, want, e := len(inputs), len(sent), inputErr
				mu.Unlock()
				if e != nil {
					t.Fatal(e)
				}
				pendingInput := 0
				if client != nil {
					client.mu.Lock()
					for _, reply := range client.pending {
						if reply.reply == nil {
							pendingInput++
						}
					}
					client.mu.Unlock()
				}
				if n == want && want == report.OfferedInputs && pendingInput == 0 {
					break
				}
				select {
				case <-timeout.C:
					t.Fatalf("input lost %d/%d offered=%d pending acknowledgements=%d", n, want, report.OfferedInputs, pendingInput)
				case <-wait.C:
				}
			}
			if client != nil {
				select {
				case e := <-client.InputErrors():
					if e != nil {
						t.Fatal("input refused", e)
					}
				default:
				}
			}
			pacingMu.Lock()
			report.Pacing = append(report.Pacing, pacingSamples...)
			pacingMu.Unlock()
			report.DownBytes, report.UpBytes = link.Bytes()
			report.DownQueuePeak, report.UpQueuePeak = link.QueuePeak()
			mu.Lock()
			report.Inputs = append(report.Inputs, inputs...)
			recoveredAt := weakMS(observed[86].at.Sub(start))
			last := report.Frames[len(report.Frames)-1]
			report.RecoveryToFinalMS = last.ReceiveMS - recoveredAt
			report.FinalAgeMS = last.AgeMS
			report.FreshAfterRecoveryMS = -1
			for _, r := range report.Frames {
				if r.Phase == "recovery" && r.AgeMS <= 250 && r.Latest-r.Sequence <= 3 {
					report.FreshAfterRecoveryMS = r.ReceiveMS - recoveredAt
					break
				}
			}
			mu.Unlock()
			if report.DownQueuePeak > testlink.QueueChunks || report.UpQueuePeak > testlink.QueueChunks {
				t.Fatal("link queue bound")
			}
			if dest := os.Getenv("GO_DESKTOP_WEAKNET_JSON"); dest != "" {
				f, e := os.Create(dest + "-" + mode + ".json")
				if e != nil {
					t.Fatal(e)
				}
				e = json.NewEncoder(f).Encode(report)
				f.Close()
				if e != nil {
					t.Fatal(e)
				}
			}
			t.Logf("%s: %d/%d pictures received, %d input transitions, down=%d bytes, recovery-to-final=%.1fms", mode, len(report.Frames)+1, count, len(report.Inputs), report.DownBytes, report.RecoveryToFinalMS)
			cancel()
			<-recvDone
			link.Close()
			<-serverDone
		})
	}
}
