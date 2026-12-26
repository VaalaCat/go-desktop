package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/jpeg"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

type testPreviewLane struct {
	mu      sync.Mutex
	limit   int
	blocked bool
	drop    bool
	dropped chan struct{}
	changed chan struct{}
	packets chan []byte
	done    chan struct{}
	once    sync.Once
}

func (l *testPreviewLane) MaxDatagramSize() int { l.mu.Lock(); defer l.mu.Unlock(); return l.limit }
func (l *testPreviewLane) set(limit int, blocked bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit, l.blocked = limit, blocked
	close(l.changed)
	l.changed = make(chan struct{})
}
func (l *testPreviewLane) WaitSend(ctx context.Context) error {
	for {
		l.mu.Lock()
		ok, ch := l.limit > 0 && !l.blocked, l.changed
		l.mu.Unlock()
		if ok {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.done:
			return ErrClosed
		case <-ch:
		}
	}
}
func (l *testPreviewLane) TrySend(p []byte) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blocked || len(p) > l.limit {
		return false
	}
	if l.drop {
		select {
		case l.dropped <- struct{}{}:
		default:
		}
		return true
	}
	select {
	case l.packets <- bytes.Clone(p):
		return true
	case <-l.done:
		return false
	}
}
func (l *testPreviewLane) Receive(ctx context.Context) ([]byte, error) {
	select {
	case p := <-l.packets:
		return p, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.done:
		return nil, ErrClosed
	}
}
func (l *testPreviewLane) Close() error { l.once.Do(func() { close(l.done) }); return nil }

func previewPacket(t *testing.T, g previewGeometry, seq uint64, os ...image.Point) []byte {
	t.Helper()
	raw := make([]byte, previewHeader)
	binary.BigEndian.PutUint64(raw[laneNonceBytes:], seq)
	binary.BigEndian.PutUint64(raw[laneNonceBytes+8:], g.generation)
	binary.BigEndian.PutUint16(raw[laneNonceBytes+16:], uint16(g.size.X))
	binary.BigEndian.PutUint16(raw[laneNonceBytes+18:], uint16(g.size.Y))
	for _, o := range os {
		raw = binary.BigEndian.AppendUint16(raw, uint16(o.X))
		raw = binary.BigEndian.AppendUint16(raw, uint16(o.Y))
		var b bytes.Buffer
		if err := jpeg.Encode(&b, image.NewGray(g.cell(o)), nil); err != nil {
			t.Fatal(err)
		}
		raw = binary.BigEndian.AppendUint32(raw, uint32(b.Len()))
		raw = append(raw, b.Bytes()...)
	}
	return raw
}
func TestPreviewOrderingAndGeometry(t *testing.T) {
	a, b := image.Pt(0, 0), image.Pt(128, 0)
	g := previewGeometry{1, image.Pt(200, 128)}
	for _, tc := range []struct {
		name    string
		confirm bool
		newGen  bool
		want    int
	}{
		{"late disjoint cell survives", false, false, 1},
		{"exact clears matching cell before delivery", true, false, 0},
		{"same sized source change", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPreviewReceiver()
			p.confirm(g, 1)
			p.feed(previewPacket(t, g, 4, a), [laneNonceBytes]byte{})
			if u := p.take(); u == nil || len(u.Rects) != 1 {
				t.Fatal(u)
			}
			p.feed(previewPacket(t, g, 3, a, b), [laneNonceBytes]byte{})
			if tc.confirm {
				next := g
				if tc.newGen {
					next.generation++
				}
				u := p.confirm(next, 3)
				if tc.newGen && (u == nil || !u.Reset) {
					t.Fatal(u)
				}
			}
			u := p.take()
			if tc.want == 0 && u != nil || tc.want != 0 && (u == nil || len(u.Rects) != tc.want || u.Rects[0].Rect.Min != b) {
				t.Fatal(u)
			}
		})
	}
}

type previewDelayedConn struct {
	net.Conn
	delay *bool
}

func (c previewDelayedConn) Write(p []byte) (int, error) {
	if *c.delay {
		time.Sleep(300 * time.Millisecond)
	}
	return c.Conn.Write(p)
}

func TestPreviewIndependentWithEightCredits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		base := solid(t, 480, 320, 0)
		src, _ := memory.New(base)
		defer src.Close()
		a, b := net.Pipe()
		delay := false
		lane := &testPreviewLane{changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 64)}
		done := make(chan error, 1)
		go func() {
			done <- NewServer(src, ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true}).ServeLanes(ctx, Lanes{Control: previewDelayedConn{a, &delay}, Preview: lane})
		}()
		defer func() { cancel(); a.Close(); <-done }()
		c, err := ConnectLanes(ctx, Lanes{Control: b, Preview: lane}, ClientConfig{TrustedStream: true, PictureWindow: 8, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if c.PictureWindow() != 8 || !c.Features().Has(FeaturePreviewLane) || c.Features().Has(FeaturePictureLane) {
			t.Fatal(c.Features(), c.PictureWindow())
		}
		v, err := c.NextVisual(ctx)
		if err != nil || v.Sequence() != 1 {
			t.Fatal(v.Sequence(), err)
		}
		synctest.Wait()
		delay = true
		next := noisyVisual(base, base.Bounds(), 999)
		if err := src.Publish(next); err != nil {
			t.Fatal(err)
		}
		result := make(chan VisualUpdate, 1)
		go func() {
			v, err := c.NextVisual(ctx)
			if err != nil {
				t.Error(err)
			}
			result <- v
		}()
		synctest.Wait()
		if n := len(c.pendingSlots); n != 8 {
			t.Fatalf("%d outstanding", n)
		}
		// A connection appears after hello; first it is busy, then wakes sender.
		lane.set(32<<10, true)
		synctest.Wait()
		if len(lane.packets) != 0 {
			t.Fatal("sent while blocked")
		}
		lane.set(32<<10, false)
		v = <-result
		if v.Mode != VisualPreview || v.Preview == nil || len(v.Preview.Rects) < 2 || v.Sequence() != 1 {
			t.Fatalf("preview=%+v", v)
		}
		lane.set(0, true)
		for {
			v, err = c.NextVisual(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if v.Mode != VisualPreview {
				break
			}
		}
		if v.Mode != VisualLossless || v.Sequence() != 2 || v.Preview == nil || len(v.Preview.Clear) == 0 || !bytes.Equal(v.Frame.Buffer.Pix, next.Pix) {
			t.Fatalf("did not restore exact, mode=%v seq=%d overlay=%+v", v.Mode, v.Sequence(), v.Preview)
		}
	})
}

func TestPreviewLostStaticCellWhileMotionContinues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		base := solid(t, 480, 320, 0)
		src, _ := memory.New(base)
		defer src.Close()
		a, b := net.Pipe()
		delay := false
		lane := &testPreviewLane{limit: 32 << 10, drop: true, changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 64), dropped: make(chan struct{}, 1)}
		done := make(chan error, 1)
		go func() {
			done <- NewServer(src, ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true}).ServeLanes(ctx, Lanes{Control: previewDelayedConn{a, &delay}, Preview: lane})
		}()
		defer func() { stop(); a.Close(); <-done }()
		c, err := ConnectLanes(ctx, Lanes{Control: b, Preview: lane}, ClientConfig{TrustedStream: true, PictureWindow: 8, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		first, err := c.NextVisual(ctx)
		if err != nil || first.Mode != VisualLossless {
			t.Fatal(err, first.Mode)
		}
		synctest.Wait()
		delay = true
		changed := noisyVisual(base, base.Bounds(), 100)
		pinned := bytes.Clone(changed.Row(0, 0, 1))
		if err := src.Publish(changed); err != nil {
			t.Fatal(err)
		}
		changedAt := time.Now()
		producerDone := make(chan struct{})
		go func() {
			defer close(producerDone)
			tick := time.NewTicker(40 * time.Millisecond)
			defer tick.Stop()
			for seed := uint64(1); ; seed++ {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if e := src.PublishOwned(noisyVisual(changed, image.Rect(128, 0, 480, 320), seed)); e != nil {
						return
					}
				}
			}
		}()
		defer func() { stop(); <-producerDone }()
		var v VisualUpdate
		for {
			v, err = c.NextVisual(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if v.Mode == VisualLossless && v.Sequence() >= 2 && bytes.Equal(v.Frame.Buffer.Row(0, 0, 1), pinned) {
				break
			}
		}
		select {
		case <-lane.dropped:
		default:
			t.Fatal("fixture sent no dropped preview")
		}
		t.Logf("lost stationary cell recovered reliably after %s with %d requested credits", time.Since(changedAt), c.PictureWindow())
	})
}

func TestPreviewClearsOnScaledGeometry(t *testing.T) {
	g := previewGeometry{1, image.Pt(256, 256)}
	p := newPreviewReceiver()
	p.confirm(g, 1)
	p.feed(previewPacket(t, g, 3, image.Point{}), [laneNonceBytes]byte{})
	if p.take() == nil {
		t.Fatal("missing current preview")
	}
	newSize := previewGeometry{2, image.Pt(128, 128)}
	if u := p.confirm(newSize, 2); u == nil || !u.Reset {
		t.Fatal(u)
	}
	p.feed(previewPacket(t, g, 3, image.Point{}), [laneNonceBytes]byte{})
	if u := p.take(); u != nil {
		t.Fatal("stale scaled geometry", u)
	}
}

// Slow the upstream ACKs while continuing to carry controls and requests.
type previewAckGate struct {
	net.Conn
	drop  bool
	delay time.Duration
}

func (c previewAckGate) Write(p []byte) (int, error) {
	if len(p) == 20 && kind(p[0]) == ackVisual {
		if c.drop {
			return len(p), nil
		}
		if binary.BigEndian.Uint64(p[12:]) == 2 {
			time.Sleep(c.delay)
		}
	}
	return c.Conn.Write(p)
}

type previewGenerationSource struct {
	*memory.Desktop
	generation atomic.Uint64
}

func (s *previewGenerationSource) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	ordinary, ch, err := s.Desktop.Snapshot(ctx)
	f := frame.AsPixelFrame(ordinary)
	f.Generation = s.generation.Load()
	return f, ch, err
}

func TestPreviewCongestionRelease(t *testing.T) {
	for _, event := range []string{"idle", "no connection", "disconnect", "resize", "switch source", "cancel", "close"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
				defer stop()
				base := solid(t, 480, 320, 0)
				mem, _ := memory.New(base)
				src := &previewGenerationSource{Desktop: mem}
				defer src.Close()
				a, b := net.Pipe()
				done := make(chan struct{})
				lane := &testPreviewLane{limit: 32 << 10, changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 64)}
				if event == "no connection" {
					lane.set(0, true)
				}
				go func() {
					defer close(done)
					_ = NewServer(src, ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true}).ServeLanes(ctx, Lanes{Control: a, Preview: lane})
				}()
				defer func() { stop(); a.Close(); <-done }()
				c, err := ConnectLanes(ctx, Lanes{Control: previewAckGate{Conn: b, drop: true}, Preview: lane}, ClientConfig{TrustedStream: true, PictureWindow: 8, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact})
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if v, e := c.NextVisual(ctx); e != nil || v.Sequence() != 1 {
					t.Fatal(v.Sequence(), e)
				}
				publish := func(f *frame.Buffer) {
					t.Helper()
					if e := src.PublishOwned(f); e != nil {
						t.Fatal(e)
					}
					synctest.Wait()
				}
				first := noisyVisual(base, base.Bounds(), 41)
				publish(first)
				if len(c.pictureReplies[0]) != 1 {
					t.Fatal("did not receive first changed picture")
				}
				last := noisyVisual(base, base.Bounds(), 42)
				if event == "idle" {
					// A final small change over a textured desktop must stay a
					// small exact delta even if the previous answer is still in flight.
					last = first.Clone()
					last.Pix[0] ^= 0xff
				}
				publish(last)
				if event != "no connection" && len(c.pictureReplies[1]) != 0 {
					t.Fatal("sent another reliable reply while the capture was changing and the reliable stream was backlogged")
				}
				switch event {
				case "idle":
					time.Sleep(70 * time.Millisecond)
					publish(last.Clone())
					time.Sleep(99 * time.Millisecond)
					synctest.Wait()
					if len(c.pictureReplies[1]) != 0 {
						t.Fatal("sent before latest capture was idle")
					}
					time.Sleep(time.Millisecond)
					synctest.Wait()
				case "disconnect":
					lane.set(0, true)
					time.Sleep(25 * time.Millisecond)
					synctest.Wait()
				case "resize":
					last = solid(t, 240, 160, 3)
					publish(last)
				case "switch source":
					src.generation.Add(1)
					publish(last)
				case "cancel", "close":
					if event == "cancel" {
						stop()
					} else {
						c.Close()
					}
					select {
					case <-done:
					case <-time.After(time.Millisecond):
						t.Fatal("session did not stop while holding a reply")
					}
					return
				}
				select {
				case m := <-c.pictureReplies[0]:
					if _, e := c.applyVisual(m.body[previewReliableHeader:]); e != nil {
						t.Fatal(e)
					}
				default:
					t.Fatal("no preceding picture")
				}
				select {
				case m := <-c.pictureReplies[1]:
					if event == "idle" && len(m.body) > 1024 {
						t.Fatalf("idle release sent %d bytes for a one-pixel change", len(m.body))
					}
					v, e := c.applyVisual(m.body[previewReliableHeader:])
					if e != nil || v.Mode != VisualLossless || !bytes.Equal(v.Frame.Buffer.Pix, last.Pix) {
						t.Fatalf("expected latest exact picture: mode=%v seq=%v err=%v", v.Mode, v.Sequence(), e)
					}
				default:
					t.Fatal("reliable picture did not resume")
				}
			})
		})
	}
}

func TestPreviewContinuesAfterAdaptiveCreditShrinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
		defer stop()
		base := solid(t, 480, 320, 0)
		src, _ := memory.New(base)
		defer src.Close()
		a, b := net.Pipe()
		done := make(chan struct{})
		lane := &testPreviewLane{limit: 32 << 10, changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 64)}
		go func() {
			defer close(done)
			_ = NewServer(src, ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true}).ServeLanes(ctx, Lanes{Control: a, Preview: lane})
		}()
		defer func() { stop(); a.Close(); <-done }()
		c, err := ConnectLanes(ctx, Lanes{Control: previewAckGate{Conn: b, delay: 75 * time.Millisecond}, Preview: lane}, ClientConfig{TrustedStream: true, PictureWindow: 8, PictureBytesTarget: 256 << 10, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err = c.SetPictureCredit(8); err != nil {
			t.Fatal(err)
		}
		nextReliable := func() VisualUpdate {
			t.Helper()
			for {
				v, e := c.NextVisual(ctx)
				if e != nil {
					t.Fatal(e)
				}
				if v.Mode != VisualPreview {
					return v
				}
			}
		}
		if v := nextReliable(); v.Sequence() != 1 {
			t.Fatal(v.Sequence())
		}
		// Fill the last slot before change so the ACK writer is the only way
		// to release another picture after the newly measured size lowers credit.
		if err = c.fillPictures(ctx, FeatureHybridVisual, getVisual); err != nil {
			t.Fatal(err)
		}
		if err = src.PublishOwned(noisyVisual(base, base.Bounds(), 101)); err != nil {
			t.Fatal(err)
		}
		since := time.Now()
		if v := nextReliable(); v.Sequence() != 2 || c.PictureCredit() != 2 {
			t.Fatalf("seq=%v credit=%v", v.Sequence(), c.PictureCredit())
		}
		if len(c.pendingSlots) != 7 {
			t.Fatalf("expected 7 remaining requests, got %d", len(c.pendingSlots))
		}
		go func() {
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for seed := uint64(102); ; seed++ {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if src.PublishOwned(noisyVisual(base, base.Bounds(), seed)) != nil {
						return
					}
				}
			}
		}()
		v := nextReliable()
		if elapsed := time.Since(since); v.Sequence() < 3 || elapsed != 75*time.Millisecond {
			t.Fatalf("reliable picture did not resume on ACK: seq=%v elapsed=%v", v.Sequence(), elapsed)
		}
		for i := 0; i < 3; i++ {
			n := nextReliable()
			if n.Sequence() <= v.Sequence() {
				t.Fatal("reliable picture stopped advancing")
			}
			v = n
		}
	})
}

// Legacy and representation-selected readers can have separate sequence domains.
type previewNativeSource struct{ *nativeClassFixture }

func (d previewNativeSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, err := d.nativeClassFixture.Snapshot(ctx)
	f.Sequence += 4
	return f, ch, err
}

func TestPreviewNativeSnapshotSequence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
		defer stop()
		base := solid(t, 480, 320, 10)
		src := previewNativeSource{newNativeClassFixture(base)}
		for i := 0; i < 3; i++ {
			src.publish(base, frame.D3D11CaptureEvidence{CaptureID: 1})
			if _, _, err := src.Snapshot(ctx); err != nil {
				t.Fatal(err)
			}
		}
		a, b := net.Pipe()
		done := make(chan struct{})
		lane := &testPreviewLane{limit: 32 << 10, changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 64)}
		codec := &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true, NativeEncode: true}}}
		go func() {
			defer close(done)
			_ = NewServer(src, ServerConfig{TrustedStream: true, AllowJPEG: true, VideoProvider: codec, VideoNative: true, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 250 * time.Millisecond}, Preview: PreviewConfig{BacklogBytes: 1}}).ServeLanes(ctx, Lanes{Control: a, Preview: lane})
		}()
		defer func() { stop(); a.Close(); <-done }()
		c, err := ConnectLanes(ctx, Lanes{Control: previewAckGate{Conn: b, delay: 175 * time.Millisecond}, Preview: lane}, ClientConfig{TrustedStream: true, PictureWindow: 8, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact, VideoCodecs: []media.Codec{media.H265}})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if v, e := c.NextVisual(ctx); e != nil || v.Mode != VisualLossless {
			t.Fatal(v.Mode, e)
		}
		if err := c.fillPictures(ctx, FeatureHybridVisual, getVisual); err != nil {
			t.Fatal(err)
		}
		if err := c.SetPictureCredit(2); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		src.publish(noisyVisual(base, base.Bounds(), 100), frame.D3D11CaptureEvidence{CaptureID: 1})
		v, e := c.NextVisual(ctx)
		if e != nil || v.Mode != VisualVideo {
			t.Fatal(v.Mode, e)
		}
		src.publish(noisyVisual(base, base.Bounds(), 101), frame.D3D11CaptureEvidence{CaptureID: 1})
		painted := map[image.Rectangle]bool{}
		sawPreview := false
		for {
			v, e = c.NextVisual(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if p := v.Preview; p != nil {
				if p.Reset {
					clear(painted)
				}
				for _, r := range p.Clear {
					delete(painted, r)
				}
				for _, r := range p.Rects {
					painted[r.Rect] = true
					sawPreview = true
				}
			}
			if v.Mode == VisualLossless && v.Sequence() == 6 {
				break
			}
		}
		// Let the delayed ACK finish and make sure a late preview cannot
		// resurrect the overlay after the final reliable picture.
		time.Sleep(175 * time.Millisecond)
		synctest.Wait()
		if pending := c.preview.take(); pending != nil {
			t.Errorf("late preview after exact reply: %d cells", len(pending.Rects))
		}
		if !sawPreview || len(painted) != 0 {
			t.Fatalf("preview painted=%v; %d cells survived exact reply", sawPreview, len(painted))
		}
	})
}

func TestPreviewWithoutConnectionKeepsRasterIdleRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
		defer stop()
		base := solid(t, 480, 320, 10)
		src, _ := memory.New(base)
		defer src.Close()
		a, b := net.Pipe()
		done := make(chan struct{})
		lane := &testPreviewLane{changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 64)}
		go func() {
			defer close(done)
			_ = NewServer(src, ServerConfig{TrustedStream: true, AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}}).ServeLanes(ctx, Lanes{Control: a, Preview: lane})
		}()
		defer func() { stop(); a.Close(); <-done }()
		c, err := ConnectLanes(ctx, Lanes{Control: b, Preview: lane}, ClientConfig{TrustedStream: true, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		nextJPEGTestVisual(t, ctx, c, VisualLossless)
		for _, seed := range []uint64{1, 2} {
			publishJPEGTestVisual(t, ctx, src, c, noisyVisual(base, base.Bounds(), seed), VisualLossless)
		}
		last := noisyVisual(base, base.Bounds(), 3)
		jpeg := publishJPEGTestVisual(t, ctx, src, c, last, VisualRaster)
		start := time.Now()
		repair := publishJPEGTestVisual(t, ctx, src, c, last, VisualLossless)
		if time.Since(start) != 250*time.Millisecond || repair.Sequence() != jpeg.Sequence() || !bytes.Equal(repair.Frame.Buffer.Pix, last.Pix) {
			t.Fatalf("idle repair after %v, seq %d (JPEG seq %d)", time.Since(start), repair.Sequence(), jpeg.Sequence())
		}
	})
}
