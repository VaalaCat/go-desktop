package session

import (
	"bytes"
	"context"
	"errors"
	"image"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

type nativeClassFixture struct {
	mu                            sync.Mutex
	buf                           *frame.Buffer
	seq                           uint64
	stamp                         frame.D3D11CaptureEvidence
	tm                            time.Time
	fresh                         chan struct{}
	cpu, native, released, leases atomic.Int32
}

func newNativeClassFixture(b *frame.Buffer) *nativeClassFixture {
	d := &nativeClassFixture{fresh: make(chan struct{})}
	d.publish(b, frame.D3D11CaptureEvidence{CaptureID: 1, Sequence: 1})
	return d
}
func (d *nativeClassFixture) publish(b *frame.Buffer, stamp frame.D3D11CaptureEvidence) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.buf, d.stamp, d.tm = b, stamp, time.Now()
	d.seq++
	close(d.fresh)
	d.fresh = make(chan struct{})
}
func (d *nativeClassFixture) SnapshotModesCoherent() bool { return true }
func (d *nativeClassFixture) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cpu.Add(1)
	return frame.Frame{Buffer: d.buf, Sequence: d.seq, Time: d.tm}, d.fresh, ctx.Err()
}
func (d *nativeClassFixture) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	snap, ch, err := d.SnapshotFrame(ctx, frame.SnapshotNative)
	return snap.TakeSurfaceFrame(), ch, err
}
func (d *nativeClassFixture) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return frame.Snapshot{}, nil, err
	}
	snap := frame.Snapshot{Size: d.buf.Bounds().Size(), Sequence: d.seq, Time: d.tm}
	if mode == frame.SnapshotNative {
		d.native.Add(1)
	} else {
		d.cpu.Add(1)
		snap.Pixels = d.buf
	}
	if mode != frame.SnapshotCPU {
		d.leases.Add(1)
		s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceBGRA, Size: snap.Size}, frame.D3D11TextureHandle{Capture: d.stamp}, nil, func() { d.released.Add(1) })
		if e != nil {
			return frame.Snapshot{}, nil, e
		}
		snap.Surface = s
	}
	return snap, d.fresh, nil
}

type nativeReplyStats struct{ cpu, acquired, released int32 }

// The server writes each small visual reply in one packet. Sample before the
// write, before the worker can acquire another snapshot for the next request.
type nativeReplyObserver struct {
	net.Conn
	source  *nativeClassFixture
	replies chan nativeReplyStats
}

func (o nativeReplyObserver) Write(b []byte) (int, error) {
	if len(b) >= 12 && kind(b[0]) == answer {
		o.replies <- nativeReplyStats{o.source.cpu.Load(), o.source.leases.Load(), o.source.released.Load()}
	}
	return o.Conn.Write(b)
}

type nativeClassEncoder struct {
	key, delta           []byte
	calls, reset, closed *atomic.Int32
	failAt               *atomic.Uint64
}

func (e nativeClassEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	err := f.Surface.Use(ctx, func(_ frame.SurfaceDesc, handle any) error {
		stamp, ok := handle.(frame.D3D11TextureHandle)
		if !ok || stamp.Capture.CaptureID == 0 {
			return errors.New("wrong borrowed native evidence")
		}
		if e.failAt != nil && f.Sequence == e.failAt.Load() {
			return errors.New("injected native codec failure")
		}
		e.calls.Add(1)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if reset {
		e.reset.Add(1)
		return e.key, nil
	}
	return e.delta, nil
}
func (e nativeClassEncoder) Close() error { e.closed.Add(1); return nil }

func TestGPUClassifierNativeContinuationThenExactRepair(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		mutate                func(*frame.D3D11CaptureEvidence)
		deny, fail, idle, old bool
	}{
		{name: "idle", idle: true},
		{name: "idle-old-peer", idle: true, old: true},
		{name: "unknown-dirty", mutate: func(e *frame.D3D11CaptureEvidence) { e.DirtyOnly = false }},
		{name: "raw-frame-skipped", mutate: func(e *frame.D3D11CaptureEvidence) { e.Sequence++ }},
		{name: "new-capture", mutate: func(e *frame.D3D11CaptureEvidence) { e.CaptureID++ }},
		{name: "low-coverage", mutate: func(e *frame.D3D11CaptureEvidence) { e.DirtyPixels = 1 }},
		{name: "classifier-denies-text", deny: true},
		{name: "driver-failure", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				first := solid(t, 320, 180, 0)
				d := newNativeClassFixture(first)
				key, delta := testAU(t)
				var calls, resets, closed, classified atomic.Int32
				var deny atomic.Bool
				var failAt atomic.Uint64
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				a, b := net.Pipe()
				done := make(chan error, 1)
				policy := &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 30 * time.Millisecond, NativeClassifier: func(_ context.Context, c NativeVideoCandidate) (bool, error) {
					if c.Frame.Surface == nil || c.DirtyFraction != 1 || c.Size != image.Pt(320, 180) {
						return false, errors.New("invalid classifier candidate")
					}
					classified.Add(1)
					return !deny.Load(), nil
				}}
				cfg := ServerConfig{TrustedStream: true, Hybrid: policy, VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
					return nativeClassEncoder{key, delta, &calls, &resets, &closed, &failAt}, nil
				}}
				replies := make(chan nativeReplyStats, 8)
				go func() { done <- NewServer(d, cfg).ServeConn(ctx, nativeReplyObserver{a, d, replies}) }()
				requested := FeatureHybridVisual | FeatureFrames
				if !tc.old {
					requested |= FeatureRetainedExact
				}
				c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: requested})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					c.Close()
					<-done
					if d.leases.Load() != d.released.Load() {
						t.Fatal("prefetched native lease not released at teardown")
					}
				}()
				f, err := c.NextVisual(ctx)
				if err != nil || f.Mode != VisualLossless {
					t.Fatal(f.Mode, err)
				}
				<-replies
				dense := func(seq uint64) frame.D3D11CaptureEvidence {
					return frame.D3D11CaptureEvidence{CaptureID: 1, Sequence: seq, DirtyOnly: true, DirtyPixels: 320 * 180}
				}
				second := solid(t, 320, 180, 80)
				time.Sleep(time.Nanosecond)
				d.publish(second, dense(2))
				f, err = c.NextVisual(ctx)
				if err != nil || f.Mode != VisualH264 || !f.Reset {
					t.Fatal(f.Mode, err)
				}
				before := <-replies
				third := solid(t, 320, 180, 140)
				time.Sleep(time.Nanosecond)
				d.publish(third, dense(3))
				f, err = c.NextVisual(ctx)
				if err != nil || f.Mode != VisualH264 || f.Reset || f.Sequence() != 3 || !bytes.Equal(f.Video.AnnexB, delta) {
					t.Fatal(f.Mode, f.Sequence(), err)
				}
				native := <-replies
				if native.cpu != before.cpu || classified.Load() != 1 || calls.Load() != 2 || resets.Load() != 1 || native.acquired != native.released {
					t.Fatal("native continuation leaked/CPU readback", before, native, classified.Load(), calls.Load())
				}
				want := third
				if !tc.idle {
					want = solid(t, 320, 180, 170)
					stamp := dense(4)
					if tc.mutate != nil {
						tc.mutate(&stamp)
					}
					deny.Store(tc.deny)
					if tc.fail {
						failAt.Store(4)
					}
					time.Sleep(time.Nanosecond)
					d.publish(want, stamp)
				}
				f, err = c.NextVisual(ctx)
				if err != nil || f.Mode != VisualLossless || !f.Reset || !bytes.Equal(f.Frame.Buffer.Pix, want.Pix) {
					t.Fatal("exact repair failed", f.Mode, f.Reset, err)
				}
				repair := <-replies
				if repair.cpu != before.cpu+1 || closed.Load() != 1 || repair.acquired != repair.released {
					t.Fatal("repair readback/lease", repair, before, closed.Load())
				}
				// Lossless after repair must use the repaired exact substrate.
				next := want.Clone()
				next.Pix[0] ^= 1
				d.publish(next, dense(5))
				f, err = c.NextVisual(ctx)
				if err != nil || f.Mode != VisualLossless || !bytes.Equal(f.Frame.Buffer.Pix, next.Pix) {
					t.Fatal("post-repair baseline broken", f.Mode, err)
				}
				delivered := <-replies
				synctest.Wait()
				if d.leases.Load() <= delivered.acquired {
					t.Fatal("the next prefetched request did not acquire a snapshot")
				}
			})
		})
	}
}

func TestGPUClassifierCancelledBeforeEncode(t *testing.T) {
	d := newNativeClassFixture(solid(t, 320, 180, 0))
	d.publish(solid(t, 320, 180, 2), frame.D3D11CaptureEvidence{CaptureID: 1, Sequence: 2, DirtyOnly: true, DirtyPixels: 320 * 180})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls, resets, closed atomic.Int32
	h := &hybridState{mode: VisualH264, seq: 1, videoSize: image.Pt(320, 180), nativeEvidence: frame.D3D11CaptureEvidence{CaptureID: 1, Sequence: 1}, nativeTime: time.Now().Add(-time.Second), native: nativeClassEncoder{calls: &calls, reset: &resets, closed: &closed}}
	s := NewServer(d, ServerConfig{VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
		return nil, errors.New("unexpected factory")
	}})
	p := AdaptiveVideoPolicy{NativeClassifier: func(context.Context, NativeVideoCandidate) (bool, error) { cancel(); return true, nil }}.normalized()
	_, _, _, err := s.tryNativeContinuation(ctx, h, p, negotiation{pixels: frame.DefaultMaxPixels, limit: MaxPayloadBytes})
	if !errors.Is(err, context.Canceled) || calls.Load() != 0 || d.cpu.Load() != 0 || d.leases.Load() != d.released.Load() {
		t.Fatal(err, calls.Load(), d.cpu.Load(), d.leases.Load(), d.released.Load())
	}
}
