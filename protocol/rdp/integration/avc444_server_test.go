package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

// Independent test-only codec. Each returned AU is independently coded as an
// IDR with identical parameters, so the pair can also be decoded as one stream.
// This validates sample packing, standard wire framing and color, not hardware
// encoder performance/references. Production factory is one stateful encoder.
type planarOracle struct {
	tool                  string
	size                  image.Point
	calls, resets, closed *atomic.Int32
	failAt                int32
}

func (e *planarOracle) EncodeYCbCr(ctx context.Context, p *image.YCbCr, reset bool) ([]byte, error) {
	call := e.calls.Add(1)
	if reset {
		e.resets.Add(1)
	}
	if call == e.failAt {
		return nil, errors.New("injected auxiliary encode failure")
	}
	if p.Rect.Size() != e.size || p.Rect.Min != (image.Point{}) || p.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		return nil, errors.New("invalid oracle planes")
	}
	s := fmt.Sprintf("%dx%d", e.size.X, e.size.Y)
	cmd := exec.CommandContext(ctx, e.tool, "-nostdin", "-v", "error", "-f", "rawvideo", "-pix_fmt", "yuvj420p", "-color_range", "pc", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-s", s, "-i", "pipe:0", "-frames:v", "1", "-threads", "1", "-c:v", "libx264", "-pix_fmt", "yuvj420p", "-color_range", "pc", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-tune", "zerolatency", "-profile:v", "baseline", "-qp", "1", "-g", "1", "-f", "h264", "pipe:1")
	cmd.Stdin = bytes.NewReader(bytes.Join([][]byte{p.Y, p.Cb, p.Cr}, nil))
	return cmd.Output()
}
func (e *planarOracle) Close() error { e.closed.Add(1); return nil }

type planarOracleDecoder struct {
	tool string
	size image.Point
}

func (d *planarOracleDecoder) Decode(ctx context.Context, au []byte) (*image.YCbCr, error) {
	cmd := exec.CommandContext(ctx, d.tool, "-nostdin", "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-pix_fmt", "yuvj420p", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = bytes.NewReader(au)
	raw, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	w, h := d.size.X, d.size.Y
	area := w * h
	if len(raw) != area*3/2 {
		return nil, fmt.Errorf("bad decoded dimensions: %d (want %d)", len(raw), area*3/2)
	}
	p := image.NewYCbCr(image.Rectangle{Max: d.size}, image.YCbCrSubsampleRatio420)
	copy(p.Y, raw)
	copy(p.Cb, raw[area:])
	copy(p.Cr, raw[area+area/4:])
	return p, nil
}
func (d *planarOracleDecoder) Close() error { return nil }

func avc444Fixture(t *testing.T, variant bool) *frame.Buffer {
	t.Helper()
	b, err := frame.New(301, 179, 0)
	if err != nil {
		t.Fatal(err)
	}
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			// One red pixel and three blue pixels in every 2x2 group, strong
			// chroma variations distinguish 444 reconstruction from plain 420.
			r, g, bl := byte(35), byte(65), byte(220)
			if x&1 == 0 && y&1 == 0 {
				r, g, bl = 220, 40, 35
			}
			if variant {
				r, bl = bl, r
			}
			i := y*b.Stride + x*4
			b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = bl, g, r, 255
		}
	}
	return b
}

func TestRealRDPAVC444Server(t *testing.T) {
	tool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("independent codec unavailable")
	}
	for _, tc := range []struct {
		name           string
		v2, peer, fail bool
	}{
		{"v1", false, true, false}, {"v2", true, true, false}, {"no-capability", true, false, false}, {"partial-pair-failure", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			a, b := avc444Fixture(t, false), avc444Fixture(t, true)
			mem, err := memory.New(a)
			if err != nil {
				t.Fatal(err)
			}
			defer mem.Close()
			tlsCfg, pin := cert(t)
			var factories, calls, resets, closed atomic.Int32
			size := image.Pt(304, 192)
			if tc.v2 {
				size.X = 320
			}
			s, err := server.NewServer(server.ServerConfig{
				TLSConfig: tlsCfg, Authorize: func(context.Context, *yard.ConnInfo) error { return nil },
				Open:           func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return mem, nil },
				PreferAVC444V2: tc.v2,
				FullVideo:      true, AVC444Encoder: func(_ context.Context, got image.Point) (h264.YCbCrEncoder, error) {
					factories.Add(1)
					if got != size {
						return nil, fmt.Errorf("negotiated wrong mode/geometry: %v want %v", got, size)
					}
					var failAt int32
					if tc.fail {
						failAt = 2
					}
					return &planarOracle{tool, size, &calls, &resets, &closed, failAt}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			done := make(chan error, 1)
			go func() {
				conn, e := ln.Accept()
				if e == nil {
					e = s.ServeConn(ctx, fragmentConn{conn})
				}
				done <- e
			}()
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			cfg := client.ClientConfig{Username: "fixture", Password: "test", CertificateFingerprint: pin, Width: 301, Height: 179}
			if tc.peer {
				cfg.H264Decoder = func(context.Context) (h264.YCbCrDecoder, error) { return &planarOracleDecoder{tool, size}, nil }
			}
			c, err := client.Connect(ctx, fragmentConn{conn}, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			wantAVC := tc.peer && !tc.fail
			wait := func(want *frame.Buffer, count uint64) {
				t.Helper()
				for ctx.Err() == nil {
					f, e := c.ReadFrame(150 * time.Millisecond)
					if errors.Is(e, client.ErrNoUpdate) {
						continue
					}
					if e != nil {
						t.Fatalf("read error %v factories=%d calls=%d decoded=%d", e, factories.Load(), calls.Load(), c.GFXVideoUpdates())
					}
					if f.Buffer.Bounds() != want.Bounds() || c.GFXVideoUpdates() < count {
						t.Logf("frame mismatch rect %v vs %v decoded %d need %d factories %d calls %d", f.Buffer.Bounds(), want.Bounds(), c.GFXVideoUpdates(), count, factories.Load(), calls.Load())
						continue
					}
					good := true
					if !wantAVC {
						good = bytes.Equal(f.Buffer.Pix, want.Pix)
					} else {
						// Sample all four chroma positions, interior and odd edge.
						for _, pt := range []image.Point{{42, 42}, {43, 42}, {42, 43}, {43, 43}, {298, 176}, {299, 177}, {300, 178}} {
							p, q := f.Buffer.Row(pt.Y, pt.X, 1), want.Row(pt.Y, pt.X, 1)
							for i := range 3 {
								delta := int(p[i]) - int(q[i])
								if delta < -8 || delta > 8 {
									good = false
								}
							}
							if !good {
								t.Logf("444 color mismatch at %v got %v want %v", pt, p, q)
								break
							}
						}
					}
					if good {
						return
					}
				}
				t.Fatal("missing expected reconstructed frame")
			}
			count := uint64(0)
			if wantAVC {
				count = 2
			}
			wait(a, count)
			if err = mem.Publish(b); err != nil {
				t.Fatal(err)
			}
			wait(b, count*2)
			if wantAVC {
				if factories.Load() != 1 || calls.Load() != 4 || resets.Load() != 1 || c.GFXVideoUpdates() != 4 {
					t.Fatal("pair lifecycle", factories.Load(), calls.Load(), resets.Load(), c.GFXVideoUpdates())
				}
			} else {
				if c.GFXVideoUpdates() != 0 {
					t.Fatal("unnegotiated/partial AVC picture sent")
				}
				if tc.fail && (factories.Load() != 1 || calls.Load() != 2 || closed.Load() != 1) {
					t.Fatal("partial pair failure lifecycle")
				}
				if !tc.peer && factories.Load() != 0 {
					t.Fatal("encoder opened without peer capability")
				}
			}
			c.Close()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("connection did not close")
			}
			if wantAVC && closed.Load() != 1 {
				t.Fatal("encoder leaked")
			}
			t.Logf("AVC444 %s verified color and wire path; decoded pictures=%d", tc.name, c.GFXVideoUpdates())
		})
	}
}
