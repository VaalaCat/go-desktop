package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math/rand/v2"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/protocol/session/host/testdata/multicodecfixture"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

type visualEncoder struct{ key []byte }

func (e visualEncoder) Encode(context.Context, frame.Frame, bool) ([]byte, error) { return e.key, nil }
func (e visualEncoder) Close() error                                              { return nil }
func TestHybridHostFragmentationAndConsumption(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	b, _ := frame.New(320, 180, 0)
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	d, _ := memory.New(b)
	defer d.Close()
	q, err := queue.New(97)
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile("../../../codec/h264/hwcodec/testdata/synthetic-2frames.h264")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+4 < len(key); i++ {
		if key[i] == 0 && key[i+1] == 0 {
			j := i + 2
			if key[j] == 0 {
				j++
			}
			if key[j] == 1 && key[j+1]&31 == 1 {
				key = key[:i]
				break
			}
		}
	}
	if err = h264.ValidateStart(key); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- native.NewServer(d, native.ServerConfig{TrustedStream: true, Hybrid: &native.AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 25 * time.Millisecond}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) { return visualEncoder{key}, nil }}).ServeConn(ctx, q)
	}()
	client, err := NewHybridClient(101, 100000, true, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer func() { q.Close(); cancel(); <-done }()
	var a, z []byte
	pump := func() {
		var tmp [37]byte
		if len(a) == 0 {
			n := client.Drain(tmp[:])
			a = append(a, tmp[:n]...)
		}
		if len(a) != 0 {
			n, _ := q.Feed(a)
			a = a[n:]
		}
		if len(z) == 0 {
			n := q.Drain(tmp[:])
			z = append(z, tmp[:n]...)
		}
		if len(z) != 0 {
			n, _ := client.Feed(z)
			z = z[n:]
		}
	}
	until := func(fn func() bool) {
		t.Helper()
		for !fn() {
			if ctx.Err() != nil {
				t.Fatal("timeout", ctx.Err())
			}
			pump()
			time.Sleep(50 * time.Microsecond)
		}
	}
	until(func() bool { _, ok := client.VisualInfo(); return ok })
	i, err := client.CopyVisual(nil)
	if !errors.Is(err, io.ErrShortBuffer) || i.Mode != native.VisualLossless || i.Bytes != len(b.Pix) {
		t.Fatal(i, err)
	}
	dense := b.Clone()
	for j := 0; j < len(dense.Pix); j += 4 {
		dense.Pix[j] = 100
		dense.Pix[j+1] = 50
	}
	d.Publish(dense)
	// The prefetched reply cannot overwrite the unconsumed exact frame.
	for j := 0; j < 100; j++ {
		pump()
	}
	now, ok := client.VisualInfo()
	if !ok || now != i {
		t.Fatal("pending exact frame overwritten", now, i)
	}
	buf := make([]byte, i.Bytes)
	if _, err = client.CopyVisual(buf); err != nil || !bytes.Equal(buf, b.Pix) {
		t.Fatal(err)
	}
	until(func() bool { i, ok := client.VisualInfo(); return ok && i.Mode == native.VisualH264 })
	v, err := client.CopyVisual(nil)
	if !errors.Is(err, io.ErrShortBuffer) || !v.Reset || v.Bytes != len(key) {
		t.Fatal(v, err)
	}
	for j := 0; j < 100; j++ {
		pump()
	}
	now, ok = client.VisualInfo()
	if !ok || now != v {
		t.Fatal("encoded packet lost", now, v)
	}
	p, err := client.TakeVisual()
	if err != nil || !bytes.Equal(p.Video.AnnexB, key) {
		t.Fatal(err)
	}
	until(func() bool { i, ok := client.VisualInfo(); return ok && i.Mode == native.VisualLossless })
	repair, err := client.TakeVisual()
	if err != nil || !repair.Reset || repair.Sequence() != p.Sequence() || !bytes.Equal(repair.Frame.Buffer.Pix, dense.Pix) {
		t.Fatal(repair.Mode, err)
	}
}

// Supply a new acquisition on every request until all fixture frames have
// been sent, then stay static for the idle exact repair.
type jpegCreditSource struct {
	frames [5]frame.Frame
	reads  atomic.Uint64
	idle   chan struct{}
}

func (s *jpegCreditSource) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	return s.frames[min(s.reads.Add(1), uint64(len(s.frames)))-1], s.idle, nil
}

func newJPEGCreditSource(t *testing.T) *jpegCreditSource {
	t.Helper()
	s := &jpegCreditSource{idle: make(chan struct{})}
	const w, h = 1152, 192
	for i := range s.frames {
		b, err := frame.New(w, h, 0)
		if err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewPCG(uint64(i), 1))
		width := w
		if i == 4 {
			b = s.frames[3].Buffer.Clone()
			width = 512
		}
		for y := range h {
			for x := range width {
				rgb := uint32(0)
				if i != 0 {
					rgb = rng.Uint32()
				}
				copy(b.Row(y, x, 1), []byte{byte(rgb), byte(rgb >> 8), byte(rgb >> 16), 255})
			}
		}
		s.frames[i] = frame.Frame{Buffer: b, Sequence: uint64(i + 1), Time: time.Now().Add(time.Duration(i) * time.Millisecond)}
	}
	return s
}

func TestHostVisualCredit(t *testing.T) {
	encoded, err := os.ReadFile("../../scrcpy/testdata/source.av1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		mode  VisualClientMode
		after native.VisualMode
	}{
		{"exact", ExactClient, native.VisualLossless},
		{"hybrid", HybridClient, native.VisualVideo},
		{"region", RegionClient, native.VisualRegion},
		{"jpeg", HybridClient, native.VisualRaster},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opt := Options{}
				var peer *Session
				var count *atomic.Uint64
				var jpeg *jpegCreditSource
				if tc.after == native.VisualRaster {
					jpeg = newJPEGCreditSource(t)
					// This test pins the capture credit independently of pacing;
					// a real paced virtual-time host test follows below.
					peer = serveHostPeer(t, 1<<20, jpeg, native.ServerConfig{Hybrid: &native.AdaptiveVideoPolicy{}, AllowJPEG: true, DisablePacing: true})
					count = &jpeg.reads
					opt.AllowJPEG = true
				} else {
					region := tc.after == native.VisualRegion
					src := multicodecfixture.NewHybridSource(region)
					cfg := native.ServerConfig{}
					if tc.mode != ExactClient {
						cfg = multicodecfixture.HybridConfig(encoded, region, nil)
						opt.VideoCodecs = []media.Codec{media.AV1}
					}
					peer = serveHostPeer(t, 1<<20, src, cfg)
					count = &src.Reads
				}
				client, err := NewExtendedClient(1<<20, 1<<19, true, tc.mode, opt)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				pumpHost(t, peer, client, func() bool { synctest.Wait(); return client.FrameInfo().Sequence == 1 && count.Load() >= 2 })
				// Flush both directions, including the second raw reply, without advancing idle time.
				flush := func() {
					pumpHost(t, peer, client, func() bool {
						synctest.Wait()
						_, a, _ := peer.State()
						_, b, _ := client.State()
						return a.OutputReady+b.OutputReady == 0
					})
				}
				flush()
				if got := count.Load(); got != 2 {
					t.Fatalf("unconsumed picture: %d captures, want exactly 2", got)
				}
				if tc.mode == ExactClient {
					if _, err := client.CopyFrame(nil); !errors.Is(err, io.ErrShortBuffer) {
						t.Fatal(err)
					}
					flush()
					if count.Load() != 2 {
						t.Fatal("short copy released the first update")
					}
					first := client.FrameInfo()
					got, err := client.CopyFrame(make([]byte, first.Stride*first.Height))
					if err != nil || got != first || got.Sequence != 1 {
						t.Fatal(got, err)
					}
				} else {
					first, err := client.TakeVisual()
					if err != nil || first.Sequence() != 1 || first.Mode != native.VisualLossless || !first.Reset {
						t.Fatal(first.Mode, err)
					}
				}
				take := func() native.VisualUpdate {
					t.Helper()
					pumpHost(t, peer, client, func() bool { _, ok := client.VisualInfo(); return ok })
					v, err := client.TakeVisual()
					if err != nil {
						t.Fatal(err)
					}
					return v
				}
				pumpHost(t, peer, client, func() bool { synctest.Wait(); return count.Load() >= 3 })
				flush()
				if got := count.Load(); got != 3 {
					t.Fatalf("one consumption allowed %d captures, want 3 total", got)
				}
				end := uint64(3)
				if jpeg != nil {
					end = 5
				}
				for seq := uint64(2); seq <= end; seq++ {
					v := take()
					mode := tc.after
					if jpeg != nil && seq < 4 {
						mode = native.VisualLossless
					}
					if v.Sequence() != seq || v.Mode != mode {
						t.Fatal(seq, v.Sequence(), mode, v.Mode)
					}
					if mode == native.VisualRaster {
						if seq == 4 && len(v.Raster.Rects) != 2 || seq == 5 && len(v.Raster.Rects) != 1 {
							t.Fatal("wrong JPEG tile count", seq, len(v.Raster.Rects))
						}
						for _, tile := range v.Raster.Rects {
							if !bytes.HasPrefix(tile.Data, []byte{0xff, 0xd8}) || seq == 5 && tile.Rect.Max.X > 1024 {
								t.Fatal("invalid or unchanged JPEG tile", tile.Rect)
							}
						}
					}
				}
				if tc.mode == ExactClient {
					return
				}
				time.Sleep(250 * time.Millisecond)
				repaired := take()
				if repaired.Mode != native.VisualLossless || repaired.Sequence() != end || !repaired.Reset {
					t.Fatal("missing same-sequence repair", repaired.Mode, repaired.Sequence())
				}
				if jpeg != nil && !bytes.Equal(repaired.Frame.Buffer.Pix, jpeg.frames[end-1].Buffer.Pix) {
					t.Fatal("JPEG repair not exact")
				}
			})
		})
	}
}

func TestVisualCopyRetainsPendingOverlayClear(t *testing.T) {
	for _, mode := range []native.VisualMode{native.VisualLossless, native.VisualRaster} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			f, _ := frame.New(8, 8, 0)
			r := f.Bounds()
			s := &Session{status: Ready, client: &native.Client{}, visualConsumed: make(chan struct{}, 1)}
			if _, err := s.CopyPreview(nil); !errors.Is(err, ErrVisualPending) {
				t.Fatal(err)
			}
			// A reliable visual arrives after the host sampled the separate overlay.
			s.visual = native.VisualUpdate{Mode: mode, Frame: frame.Frame{Buffer: f, Sequence: 2}, Raster: native.RasterUpdate{Sequence: 2, Size: r.Size(), Rects: []native.RasterRect{{Rect: r, Codec: native.RasterJPEG, Data: []byte{1}}}}, Preview: &native.PreviewUpdate{Clear: []image.Rectangle{r}}}
			copyBase := func() error {
				buf := make([]byte, len(f.Pix))
				if mode == native.VisualRaster {
					_, err := s.CopyRaster(buf)
					return err
				}
				_, err := s.CopyVisualV3(buf)
				return err
			}
			if err := copyBase(); !errors.Is(err, ErrVisualPending) {
				t.Fatalf("base consumed before overlay clear: %v", err)
			}
			i, err := s.CopyPreview(make([]byte, RasterTileHeader))
			if err != nil || i.Tiles != 1 || i.Sequence != 2 {
				t.Fatal(i, err)
			}
			if err = copyBase(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Exercise the actual foreign-host queue and default adaptive policy, not
// just net.Conn. Advance synthetic time only when both transport queues are
// quiet, so the paced worker can wake without distorting queue throughput.
func TestHostDefaultAdaptivePacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newJPEGCreditSource(t)
		peer := serveHostPeer(t, 1<<20, src, native.ServerConfig{AllowJPEG: true})
		c, e := NewExtendedClient(1<<20, 1<<19, true, HybridClient, Options{AllowJPEG: true})
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		take := func() native.VisualUpdate {
			t.Helper()
			pumpHost(t, peer, c, func() bool {
				synctest.Wait()
				if _, ok := c.VisualInfo(); ok {
					return true
				}
				_, a, _ := peer.State()
				_, b, _ := c.State()
				if a.OutputReady+b.OutputReady == 0 {
					time.Sleep(time.Millisecond)
				}
				return false
			})
			v, e := c.TakeVisual()
			if e != nil {
				t.Fatal(e)
			}
			return v
		}
		var seq uint64
		for i := 0; i < 8; i++ {
			v := take()
			if v.Sequence() < seq || i == 0 && v.Sequence() != 1 {
				t.Fatal("wrong visual sequence", v.Sequence(), seq)
			}
			seq = v.Sequence()
			// Interactive pacing can supersede an incomplete exact
			// calibration frame, but must converge to the latest source.
			if seq == 5 && v.Mode == native.VisualLossless {
				if !bytes.Equal(v.Frame.Buffer.Pix, src.frames[4].Buffer.Pix) {
					t.Fatal("bad final reference")
				}
				return
			}
		}
		t.Fatal("adaptive host did not converge to exact final frame")
	})
}
