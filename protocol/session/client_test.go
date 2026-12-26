package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// Each direction queues independent writes with absolute delivery times.
type delayedSessionWrite struct {
	bytes []byte
	due   time.Time
}

type delayedSessionStream struct {
	io.Reader
	io.Closer
	writes chan<- delayedSessionWrite
	delay  time.Duration
	done   <-chan struct{}
}

func (s delayedSessionStream) Write(p []byte) (int, error) {
	write := delayedSessionWrite{bytes: append([]byte(nil), p...), due: time.Now().Add(s.delay)}
	select {
	case s.writes <- write:
		return len(p), nil
	case <-s.done:
		return 0, io.ErrClosedPipe
	}
}

func delayedSessionPipe(t *testing.T, rtt time.Duration) (io.ReadWriteCloser, io.ReadWriteCloser) {
	t.Helper()
	if rtt == 0 {
		a, b := net.Pipe()
		return a, b
	}
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	closePipe := func() error { cancel(); a.Close(); b.Close(); return nil }
	var wg sync.WaitGroup
	pump := func(conn net.Conn) chan<- delayedSessionWrite {
		writes := make(chan delayedSessionWrite, 128)
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case write := <-writes:
					if d := time.Until(write.due); d > 0 {
						timer := time.NewTimer(d)
						select {
						case <-ctx.Done():
							timer.Stop()
							return
						case <-timer.C:
						}
					}
					if _, err := conn.Write(write.bytes); err != nil {
						return
					}
				}
			}
		})
		return writes
	}
	t.Cleanup(func() { closePipe(); wg.Wait() })
	return delayedSessionStream{a, closerFunc(closePipe), pump(a), rtt / 2, ctx.Done()}, delayedSessionStream{b, closerFunc(closePipe), pump(b), rtt / 2, ctx.Done()}
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

func connectRTTSession(t *testing.T, source desktop.Source, rtt time.Duration, requested Features) (context.Context, *Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	serverStream, clientStream := delayedSessionPipe(t, rtt)
	done := make(chan error, 1)
	go func() {
		done <- NewServer(source, ServerConfig{TrustedStream: true, AllowInput: true}).ServeConn(ctx, serverStream)
	}()
	t.Cleanup(func() { clientStream.Close(); <-done })
	c, err := Connect(ctx, clientStream, ClientConfig{TrustedStream: true, Requested: requested, BorrowFrameBuffers: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return ctx, c
}

type timedSessionInput struct {
	event desktop.Event
	when  time.Time
}

type rttInputSource struct {
	*alternatingPictureSource
	events chan timedSessionInput
}

func (s *rttInputSource) Input(_ context.Context, e desktop.Event) error {
	s.events <- timedSessionInput{e, time.Now()}
	if e.Kind == desktop.Pointer && e.Position.X == 5 {
		return desktop.ErrUnsupportedInput
	}
	return nil
}
func (s *rttInputSource) KeyPhysical(_ context.Context, key desktop.KeyUsage, down bool) error {
	s.events <- timedSessionInput{desktop.Event{Kind: desktop.Key, Keysym: uint32(key), Down: down}, time.Now()}
	return nil
}
func (s *rttInputSource) TypeText(_ context.Context, text string) error {
	s.events <- timedSessionInput{desktop.Event{Text: text}, time.Now()}
	return nil
}

type alternatingPictureSource struct {
	pixels   [2]*frame.Buffer
	sequence atomic.Uint64
}

func (s *alternatingPictureSource) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	seq := s.sequence.Add(1)
	return frame.Frame{Sequence: seq, Buffer: s.pixels[(seq-1)%2]}, nil, nil
}

func TestInputPipelineRTT(t *testing.T) {
	source := &rttInputSource{events: make(chan timedSessionInput, 210)}
	ctx, client := connectRTTSession(t, source, 100*time.Millisecond, FeatureInput|FeatureTypeText|FeaturePhysicalKeys)
	await := func(want desktop.Event) time.Time {
		t.Helper()
		select {
		case got := <-source.events:
			if got.event != want {
				t.Fatalf("input = %+v, want %+v", got.event, want)
			}
			return got.when
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return time.Time{}
		}
	}
	warm := desktop.Event{Kind: desktop.Pointer}
	if err := client.Input(ctx, warm); err != nil {
		t.Fatal(err)
	}
	await(warm)
	const interval = 25 * time.Millisecond
	const count = 200
	first := time.Now().Add(interval)
	var finalLag time.Duration
	for i := 0; i < count; i++ {
		time.Sleep(time.Until(first.Add(time.Duration(i) * interval)))
		if err := client.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 65, Down: i%2 == 0}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < count; i++ {
		when := await(desktop.Event{Kind: desktop.Key, Keysym: 65, Down: i%2 == 0})
		if i == count-1 {
			finalLag = when.Sub(first.Add(time.Duration(i) * interval))
		}
	}
	t.Logf("100ms RTT: %d ordered events in 5s, final release lag %v", count, finalLag)
	if finalLag > 300*time.Millisecond {
		t.Fatal("last release missed its deadline")
	}

	pointer := desktop.Event{Kind: desktop.Pointer, Position: image.Pt(5, 1)}
	if err := client.Input(ctx, pointer); err != nil {
		t.Fatal(err)
	}
	if err := client.KeyPhysical(ctx, desktop.KeyUsageA, true); err != nil {
		t.Fatal(err)
	}
	if err := client.TypeText(ctx, "直接中文"); err != nil {
		t.Fatal(err)
	}
	if err := client.KeyPhysical(ctx, desktop.KeyUsageA, false); err != nil {
		t.Fatal(err)
	}
	await(pointer)
	await(desktop.Event{Kind: desktop.Key, Keysym: uint32(desktop.KeyUsageA), Down: true})
	await(desktop.Event{Text: "直接中文"})
	await(desktop.Event{Kind: desktop.Key, Keysym: uint32(desktop.KeyUsageA), Down: false})
	select {
	case err := <-client.InputErrors():
		if !errors.Is(err, desktop.ErrUnsupportedInput) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// A synchronous answer fences the input replies on the same server loop.
	if _, err := client.call(ctx, FeatureInput, input, []byte(fmt.Sprintf(`{"Kind":%d}`, desktop.Pointer))); err != nil {
		t.Fatal(err)
	}
	await(warm)
	select {
	case err := <-client.InputErrors():
		t.Fatalf("unexpected additional failure: %v", err)
	case event := <-source.events:
		t.Fatalf("unexpected extra input: %+v", event)
	default:
	}
}

func TestVisualWindowRTT(t *testing.T) {
	pixels := [2]*frame.Buffer{solid(t, 1280, 720, 12), solid(t, 1280, 720, 80)}
	const rtt = 100 * time.Millisecond
	const duration = 2 * time.Second
	measure := func(t *testing.T, pipelined bool) float64 {
		ctx, c := connectRTTSession(t, &alternatingPictureSource{pixels: pixels}, rtt, FeatureFrames)
		next := func() (frame.Frame, error) {
			if pipelined {
				v, err := c.NextVisual(ctx)
				return v.Frame, err
			}
			b, err := c.call(ctx, FeatureFrames, getFrame, nil)
			if err != nil {
				return frame.Frame{}, err
			}
			return c.decoder.Apply(b)
		}
		if _, err := next(); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		deadline := start.Add(duration)
		count := 0
		for time.Now().Before(deadline) {
			f, err := next()
			if err != nil {
				t.Fatal(err)
			}
			if want := pixels[(f.Sequence-1)%2].Pix[0]; f.Buffer.Pix[0] != want {
				t.Fatalf("frame %d pixel = %d, want %d", f.Sequence, f.Buffer.Pix[0], want)
			}
			if time.Now().Before(deadline) {
				count++
			}
		}
		return float64(count) / duration.Seconds()
	}
	var serial, window float64
	t.Run("serial", func(t *testing.T) { serial = measure(t, false) })
	t.Run("two", func(t *testing.T) { window = measure(t, true) })
	if t.Failed() {
		return
	}
	t.Logf("RTT %v: serial %.2f fps; two %.2f fps; ratio %.3fx", rtt, serial, window, window/serial)
	if window < 1.8*serial {
		t.Fatal("two-picture window below 1.8x")
	}
}

func TestInputPendingLimit(t *testing.T) {
	for _, tc := range []string{"reply releases slot", "cancel wakes sender", "disconnect wakes sender", "input errors overflow closes"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				a, b := net.Pipe()
				defer b.Close()
				peer := &stream{ReadWriteCloser: a, limit: MaxControlBytes}
				received := make(chan message, 64)
				serve := make(chan error, 1)
				go func() {
					if _, err := peer.read(true); err != nil {
						serve <- err
						return
					}
					if err := peer.send(hello, 0, normalized(FeatureInput, 0, 0).marshal()); err != nil {
						serve <- err
						return
					}
					for {
						m, err := peer.read(true)
						if err != nil {
							serve <- err
							return
						}
						received <- m
					}
				}()
				defer func() { a.Close(); <-serve }()
				c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureInput})
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				key := desktop.Event{Kind: desktop.Key, Keysym: 65, Down: true}
				var first message
				for i := 0; i < 32; i++ {
					if err = c.Input(ctx, key); err != nil {
						t.Fatal(err)
					}
					m := <-received
					if i == 0 {
						first = m
					}
					if tc == "input errors overflow closes" {
						if err := peer.send(failure, m.id, failureBody(desktop.ErrUnsupportedInput)); err != nil {
							t.Fatal(err)
						}
					}
				}
				if tc == "input errors overflow closes" {
					if err := c.Input(ctx, key); err != nil {
						t.Fatal(err)
					}
					if err := peer.send(failure, (<-received).id, failureBody(desktop.ErrUnsupportedInput)); err != nil {
						t.Fatal(err)
					}
					<-c.Done()
					if err := c.Err(); !errors.Is(err, desktop.ErrUnsupportedInput) {
						t.Fatal(err)
					}
					n := 0
					for err := range c.InputErrors() {
						if !errors.Is(err, desktop.ErrUnsupportedInput) {
							t.Fatal(err)
						}
						n++
					}
					if n != 32 {
						t.Fatalf("queued failures = %d, want 32", n)
					}
					return
				}
				key.Down = false
				waitCtx, stop := context.WithCancel(ctx)
				defer stop()
				result := make(chan error, 1)
				go func() { result <- c.Input(waitCtx, key) }()
				synctest.Wait()
				select {
				case err := <-result:
					t.Fatalf("33rd input returned despite full window: %v", err)
				case <-received:
					t.Fatal("33rd input reached peer despite full window")
				default:
				}
				switch tc {
				case "reply releases slot":
					if err := peer.send(answer, first.id, nil); err != nil {
						t.Fatal(err)
					}
					m := <-received
					var got desktop.Event
					if err := parseJSON(m.body, &got); err != nil || got != key {
						t.Fatalf("released input = %+v, %v", got, err)
					}
					if err := <-result; err != nil {
						t.Fatal(err)
					}
				case "cancel wakes sender":
					stop()
					if err := <-result; !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
					select {
					case <-c.Done():
						t.Fatal("cancel before sending ended the connection")
					default:
					}
				case "disconnect wakes sender":
					a.Close()
					if err := <-result; !errors.Is(err, io.EOF) {
						t.Fatal(err)
					}
				}
			})
		})
	}
}

type pictureWindowSource struct {
	*memory.Desktop
	allowCapture <-chan struct{}
	snapshots    chan frame.PixelFrame
}

func (s pictureWindowSource) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	select {
	case <-s.allowCapture:
	case <-ctx.Done():
		return frame.PixelFrame{}, nil, ctx.Err()
	}
	select {
	case frame := <-s.snapshots:
		return frame, nil, nil
	case <-ctx.Done():
		return frame.PixelFrame{}, nil, ctx.Err()
	}
}

// The native feature is available for negotiation; this test never captures it.
func (s pictureWindowSource) SnapshotSurface(context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
}

func TestVisualWindowTransitions(t *testing.T) {
	t.Run("two requests before first frame, busy third, ordered refill and reset", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			a, b := net.Pipe()
			base := solid(t, 64, 48, 12)
			d, _ := memory.New(base)
			defer d.Close()
			allowCapture := make(chan struct{})
			snapshots := make(chan frame.PixelFrame, 2)
			src := pictureWindowSource{Desktop: d, allowCapture: allowCapture, snapshots: snapshots}
			server := NewServer(src, ServerConfig{TrustedStream: true, AllowInput: true, VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
				return nil, frame.ErrSurfaceUnavailable
			}})
			done := make(chan error, 1)
			go func() { done <- server.ServeConn(ctx, a) }()
			defer func() { b.Close(); <-done }()
			c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, BorrowFrameBuffers: true, Requested: FeatureFrames | FeatureNativeVideo | FeatureFrameAnchor | FeatureInput})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if !c.Features().Has(FeatureFrames | FeatureNativeVideo | FeatureFrameAnchor) {
				t.Fatal(c.Features())
			}
			type nextResult struct {
				frame frame.Frame
				err   error
			}
			first := make(chan nextResult, 1)
			go func() { f, err := c.NextFrame(ctx); first <- nextResult{f, err} }()
			synctest.Wait()
			var remote *remoteFailure
			if _, err := c.call(ctx, FeatureFrames, getFrame, nil); !errors.As(err, &remote) || remote.Message != "session: picture request window full" {
				t.Fatalf("third request = %v, want busy", err)
			}
			// Both old ACK bodies and unsupported picture methods fail without closing the stream.
			if _, err := c.call(ctx, FeatureFrames, getFrame, make([]byte, 8)); !errors.As(err, &remote) || remote.Message != ErrProtocol.Error() {
				t.Fatalf("old ACK = %v", err)
			}
			close(allowCapture)
			second := base.Clone()
			second.Pix[0] ^= 1
			for i, f := range []*frame.Buffer{base, second} {
				snapshots <- frame.PixelFrame{Buffer: f, Sequence: uint64(i + 1), Generation: 1}
			}
			f := <-first
			if f.err != nil || f.frame.Sequence != 1 {
				t.Fatalf("first = %d, %v", f.frame.Sequence, f.err)
			}
			synctest.Wait()
			if seq, _ := c.decoder.Sequence(); seq != 1 || f.frame.Buffer.Pix[0] != base.Pix[0] {
				t.Fatal("prefetched reply changed borrowed frame or advanced decoder")
			}
			if _, err := c.NextVideo(ctx); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("mixed picture requests = %v", err)
			}
			event := desktop.Event{Kind: desktop.Key, Keysym: 65, Down: false}
			if err := c.Input(ctx, event); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-d.Events():
				if got != event {
					t.Fatal(got)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			for seq := 2; seq <= 64; seq++ {
				if seq < 64 {
					next, generation := base, uint64(1)
					if seq >= 3 {
						next, generation = second, 2
					}
					if seq >= 4 {
						next = solid(t, 32, 24, 70)
					}
					snapshots <- frame.PixelFrame{Buffer: next, Sequence: uint64(seq + 1), Generation: generation}
				}
				got, err := c.NextFrame(ctx)
				if err != nil || got.Sequence != uint64(seq) {
					t.Fatalf("NextFrame = %d, %v; want seq %d", got.Sequence, err, seq)
				}
				if seq == 2 && (got.DamageBase != 1 || got.Buffer.Pix[0] != second.Pix[0]) {
					t.Fatal("second frame did not use first sent baseline")
				}
				if (seq == 4 || seq == 5) && (got.DamageBase != 0 || c.decoder.anchor.Sequence != got.Sequence) {
					t.Fatal("generation or size did not reset exact anchor")
				}
			}
		})
	})
	for _, mode := range []VisualMode{VisualVideo, VisualRegion, VisualRaster} {
		t.Run(fmt.Sprintf("idle repair from mode %d", mode), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := solid(t, 640, 384, 10)
				roi := image.Rect(128, 96, 448, 288)
				cfg := ServerConfig{Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 30 * time.Millisecond}}
				requested := FeatureHybridVisual | FeatureRetainedExact
				var codecs []media.Codec
				if mode == VisualRaster {
					cfg.AllowJPEG = true
					requested |= FeatureVisualRaster
				} else {
					cfg.VideoProvider = &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true}}}
					codecs = []media.Codec{media.H265}
					if mode == VisualRegion {
						cfg.Hybrid.Region = &RegionVideoPolicy{EnterFrames: 1, MinSavings: -1}
						requested |= FeatureRegionVisual
					}
				}
				ctx, d, c, _ := connectJPEGTest(t, base, cfg, requested, codecs)
				before := nextJPEGTestVisual(t, ctx, c, VisualLossless)
				var visible VisualUpdate
				var target *frame.Buffer
				switch mode {
				case VisualVideo:
					publishJPEGTestVisual(t, ctx, d, c, solid(t, 640, 384, 100), VisualVideo)
					target = base.Clone()
					target.Pix[0] ^= 23
					visible = publishJPEGTestVisual(t, ctx, d, c, target, VisualVideo)
				case VisualRegion:
					target = noisyVisual(base, roi, 1)
					target.Pix[0] ^= 91
					visible = publishJPEGTestVisual(t, ctx, d, c, target, VisualRegion)
					if !visible.Reset || visible.Region != roi || visible.Frame.Buffer.Pix[0] != target.Pix[0] {
						t.Fatal("reset did not preserve the exterior update")
					}
				case VisualRaster:
					publishJPEGTestVisual(t, ctx, d, c, noisyVisual(base, roi, 1), VisualLossless)
					before = publishJPEGTestVisual(t, ctx, d, c, noisyVisual(base, roi, 2), VisualLossless)
					target = noisyVisual(base, roi, 3)
					visible = publishJPEGTestVisual(t, ctx, d, c, target, VisualRaster)
				}
				repaired := nextJPEGTestVisual(t, ctx, c, VisualLossless)
				if !repaired.Reset || repaired.Sequence() != visible.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, target.Pix) {
					t.Fatal("prefetched same-sequence repair did not restore exact pixels")
				}
				if mode != VisualRegion && repaired.Frame.DamageBase != before.Sequence() {
					t.Fatalf("repair base %d, want %d", repaired.Frame.DamageBase, before.Sequence())
				}
				next := target.Clone()
				next.Pix[4] ^= 11
				u := publishJPEGTestVisual(t, ctx, d, c, next, VisualLossless)
				if u.Frame.DamageBase != repaired.Sequence() || !bytes.Equal(u.Frame.Buffer.Pix, next.Pix) {
					t.Fatal("first delta after repair could not use repaired exact pixels")
				}
			})
		})
	}
}
