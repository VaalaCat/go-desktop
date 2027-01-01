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
	"github.com/VaalaCat/go-desktop/internal/visual"
	"github.com/VaalaCat/go-desktop/media"
)

type testPreviewLane struct {
	mu               sync.Mutex
	limit            int
	blocked          bool
	drop             bool
	dropEvery, sends int
	dropped          chan struct{}
	changed          chan struct{}
	packets          chan []byte
	done             chan struct{}
	once             sync.Once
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
	l.sends++
	if l.drop || l.dropEvery > 0 && l.sends%l.dropEvery == 1 {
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
	binary.BigEndian.PutUint16(raw[laneNonceBytes+20:], previewSide)
	binary.BigEndian.PutUint32(raw[laneNonceBytes+22:], 1)
	for _, o := range os {
		raw = binary.BigEndian.AppendUint16(raw, uint16(o.X))
		raw = binary.BigEndian.AppendUint16(raw, uint16(o.Y))
		var b bytes.Buffer
		if err := jpeg.Encode(&b, image.NewGray(g.cell(o)), nil); err != nil {
			t.Fatal(err)
		}
		raw = append(raw, byte(RasterJPEG))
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

// TestPreviewLaneNegotiation checks the wire offer and fallback without preview.
func TestPreviewLaneNegotiation(t *testing.T) {
	const oldPreview, typedPreview = uint64(1 << 37), uint64(1 << 46)
	for _, tc := range []struct {
		name   string
		legacy bool
	}{
		{"typed preview", false},
		{"both offers prefer typed preview", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			base := solid(t, 32, 24, 7)
			source, err := memory.New(base)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			a, b := net.Pipe()
			newLane := func() *testPreviewLane {
				return &testPreviewLane{done: make(chan struct{}), changed: make(chan struct{})}
			}
			serverLane, clientLane := newLane(), newLane()
			offer := make(chan uint64, 1)
			conn := previewHelloConn{Conn: b, features: func(bits uint64) uint64 {
				offer <- bits
				if tc.legacy {
					return bits | oldPreview
				}
				return bits
			}}
			done := make(chan error, 1)
			go func() {
				done <- NewServer(source, ServerConfig{TrustedStream: true, AllowJPEG: true}).ServeLanes(ctx, Lanes{Control: a, Preview: serverLane})
			}()
			defer func() { _ = a.Close(); <-done }()
			c, err := ConnectLanes(ctx, Lanes{Control: conn, Preview: clientLane}, ClientConfig{TrustedStream: true, Requested: FeatureHybridVisual | FeatureVisualRaster})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if bits := <-offer & (oldPreview | typedPreview); bits != typedPreview {
				t.Fatalf("wire preview offer %x", bits)
			}
			if bits := uint64(c.Features()) & (oldPreview | typedPreview); bits != typedPreview {
				t.Fatalf("negotiated preview %x", bits)
			}
			v, err := c.NextVisual(ctx)
			if err != nil || v.Size() != base.Bounds().Size() {
				t.Fatalf("first visual: %v, %v", v.Size(), err)
			}

		})
	}
}

// TestLegacyPreviewReliablePictures exercises the framing used by released Web clients.
func TestLegacyPreviewReliablePictures(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	src, err := memory.New(solid(t, 32, 24, 0))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	a, b := net.Pipe()
	lane := &testPreviewLane{limit: 1200, changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 16)}
	done := make(chan error, 1)
	go func() {
		done <- NewServer(src, ServerConfig{TrustedStream: true, AllowJPEG: true}).ServeLanes(ctx, Lanes{Control: a, Preview: lane})
	}()
	defer func() { b.Close(); <-done }()
	context.AfterFunc(ctx, func() { b.Close() })
	sw := &stream{ReadWriteCloser: b, limit: MaxPayloadBytes}
	const legacy = Features(1 << 37)
	n := normalized(FeatureHybridVisual|FeatureVisualRaster|FeatureRetainedExact, 0, 0)
	n.features |= legacy
	if err := sw.send(hello, 0, n.marshal()); err != nil {
		t.Fatal(err)
	}
	m, err := sw.read(false)
	if err != nil {
		t.Fatal(err)
	}
	n, err = parseHello(m.body)
	if err != nil || !n.features.Has(legacy) || n.features.Has(FeaturePreviewLane) {
		t.Fatalf("legacy hello: %+v, %v", n, err)
	}
	if _, err := bindClientPicture(sw, nil); err != nil {
		t.Fatal(err)
	}
	var dec FrameDecoder
	for i := uint32(1); i <= 12; i++ {
		if i > 1 {
			if err := src.Publish(solid(t, 32, 24, byte(i))); err != nil {
				t.Fatal(err)
			}
		}
		if err := sw.send(getVisual, i, nil); err != nil {
			t.Fatal(err)
		}
		m, err := sw.read(false)
		if err != nil {
			t.Fatal(err)
		}
		if m.k != answer || m.id != i || len(m.body) < previewReliableHeader+visualHeader || binary.BigEndian.Uint64(m.body) != uint64(i) || m.body[previewReliableHeader] != byte(VisualLossless) {
			t.Fatalf("invalid reliable picture %d: kind=%d id=%d len=%d", i, m.k, m.id, len(m.body))
		}
		if _, err := dec.Apply(m.body[previewReliableHeader+visualHeader:]); err != nil {
			t.Fatal(err)
		}
		if err := sw.send(ackVisual, 0, binary.BigEndian.AppendUint64(nil, uint64(i))); err != nil {
			t.Fatal(err)
		}
	}
	if len(lane.packets) != 0 {
		t.Fatal("legacy peer received preview datagrams")
	}
}

type previewHelloConn struct {
	net.Conn
	features func(uint64) uint64
}

func (c previewHelloConn) Write(p []byte) (int, error) {
	if len(p) == 60 && p[0] == byte(hello) {
		p = bytes.Clone(p)
		binary.BigEndian.PutUint64(p[44:], c.features(binary.BigEndian.Uint64(p[44:])))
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
					_ = NewServer(src, ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true, DisablePacing: true}).ServeLanes(ctx, Lanes{Control: a, Preview: lane})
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
			_ = NewServer(src, ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true, DisablePacing: true}).ServeLanes(ctx, Lanes{Control: a, Preview: lane})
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

// A real colored glyph-like pattern is intentionally lossless-friendly and
// a neighboring photo-like region has high color diversity.
func previewMixedFixture(t *testing.T, width, height, textWidth int) *frame.Buffer {
	b := noisyVisual(solid(t, width, height, 0), image.Rect(0, 0, width, height), 21)
	for y := 0; y < height; y++ {
		for x := 0; x < textWidth; x++ {
			p := []byte{24, 32, 40, 255}
			if y%13 < 8 && x%11 < 3 {
				p = []byte{210, 130, 34, 255}
			}
			copy(b.Row(y, x, 1), p)
		}
	}
	return b
}

func TestPreviewRasterFitsMTUAndDoesNotStarveText(t *testing.T) {
	f := frame.PixelFrame{Buffer: previewMixedFixture(t, 64, 32, 32), Sequence: 2, Generation: 1}
	g := geometryOf(f)
	photo, text := image.Pt(32, 0), image.Pt(0, 0)
	seen := map[image.Point]previewCell{photo: {content: visual.Continuous}, text: {content: visual.Structured}}
	// Narrow message budget cannot fit random JPEG even at low quality,
	// but should still deliver the smaller structured tile behind it.
	raw, processed, painted := packPreview(f, g, 32, 1, [laneNonceBytes]byte{}, 650, []image.Point{photo, text}, seen)
	if processed != 2 || len(painted) != 1 || painted[0] != text || len(raw) > 650 {
		t.Fatal(processed, painted, len(raw))
	}
	r := newPreviewReceiver()
	r.confirm(g, 1)
	r.feed(raw, [laneNonceBytes]byte{})
	u := r.take()
	if u == nil || len(u.Rects) != 1 || u.Rects[0].Codec != RasterPNG {
		t.Fatal(u)
	}
	img, err := u.Rects[0].Decode()
	if err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			want := f.Buffer.Row(y, x, 1)
			r, g, b, a := img.At(x, y).RGBA()
			if byte(r>>8) != want[2] || byte(g>>8) != want[1] || byte(b>>8) != want[0] || byte(a>>8) != 255 {
				t.Fatal("text was not exact", x, y)
			}
		}
	}
	raw, _, painted = packPreview(f, g, 32, 1, [laneNonceBytes]byte{}, 1200, []image.Point{photo}, seen)
	if len(painted) != 1 || len(raw) > 1200 {
		t.Fatal("photo could not fit ordinary QUIC MTU", len(raw))
	}
	t.Logf("650-byte message kept colored text exact; photo fits 1200-byte message (%d bytes)", len(raw))
}

func TestPreviewLayoutEpochRejectsReorderingAndOldReliableDoesNotClear(t *testing.T) {
	f := frame.PixelFrame{Buffer: previewMixedFixture(t, 128, 128, 128), Sequence: 4, Generation: 7}
	g := geometryOf(f)
	token := [laneNonceBytes]byte{}
	seen := map[image.Point]previewCell{image.Point{}: {content: visual.Structured}}
	one, _, _ := packPreview(f, g, 128, 1, token, 8192, []image.Point{{}}, seen)
	two, _, _ := packPreview(f, g, 32, 2, token, 1200, []image.Point{{}}, seen)
	r := newPreviewReceiver()
	r.confirm(g, 1)
	r.feed(one, token)
	if u := r.take(); u == nil || !u.Reset || u.Rects[0].Rect.Dx() != 128 {
		t.Fatal(u)
	}
	r.feed(two, token)
	if u := r.take(); u == nil || !u.Reset || u.Rects[0].Rect.Dx() != 32 {
		t.Fatal(u)
	}
	r.feed(one, token)
	if u := r.take(); u != nil {
		t.Fatal("old layout resurfaced", u)
	}
	if u := r.confirm(g, 3); u != nil {
		t.Fatal("older reliable visual cleared new preview", u)
	}
	if u := r.confirm(g, 4); u == nil || len(u.Clear) != 1 || u.Clear[0].Dx() != 32 {
		t.Fatal("exact repair didn't clear current layout", u)
	}
}

func TestPreviewMixedRasterUnderLossAndMTU(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		base := solid(t, 480, 320, 0)
		src, _ := memory.New(base)
		defer src.Close()
		a, b := net.Pipe()
		delay := false
		lane := &testPreviewLane{limit: 1200, dropEvery: 3, dropped: make(chan struct{}, 64), changed: make(chan struct{}), done: make(chan struct{}), packets: make(chan []byte, 128)}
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
		if !c.Features().Has(FeaturePreviewLane) {
			t.Fatal("typed preview not negotiated")
		}
		first, err := c.NextVisual(ctx)
		if err != nil || first.Mode != VisualLossless {
			t.Fatal(first.Mode, err)
		}
		synctest.Wait()
		delay = true
		mixed := previewMixedFixture(t, 480, 320, 128)
		if err := src.Publish(mixed); err != nil {
			t.Fatal(err)
		}
		var pngCount, jpegCount int
		for {
			v, err := c.NextVisual(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if v.Preview != nil {
				for _, r := range v.Preview.Rects {
					if r.Rect.Dx() > 32 || r.Rect.Dy() > 32 {
						t.Fatal("MTU grid didn't shrink", r.Rect)
					}
					if r.Codec == RasterPNG {
						pngCount++
						img, err := r.Decode()
						if err != nil {
							t.Fatal(err)
						}
						for y := 0; y < r.Rect.Dy(); y++ {
							for x := 0; x < r.Rect.Dx(); x++ {
								want := mixed.Row(r.Rect.Min.Y+y, r.Rect.Min.X+x, 1)
								rr, gg, bb, _ := img.At(x, y).RGBA()
								if byte(rr>>8) != want[2] || byte(gg>>8) != want[1] || byte(bb>>8) != want[0] {
									t.Fatal("nonexact PNG")
								}
							}
						}
					} else if r.Codec == RasterJPEG {
						jpegCount++
					}
				}
			}
			if v.Mode == VisualLossless && v.Sequence() >= 2 {
				if !bytes.Equal(v.Frame.Buffer.Pix, mixed.Pix) {
					t.Fatal("loss damaged reliable exact reference")
				}
				break
			}
		}
		if pngCount == 0 || jpegCount == 0 || len(lane.dropped) == 0 {
			t.Fatal("missing mixed/loss coverage", pngCount, jpegCount, len(lane.dropped))
		}
		t.Logf("1200B datagrams, deterministic 1-in-3 loss: %d exact structured tiles and %d photo tiles received; final pixel-exact", pngCount, jpegCount)
	})
}
