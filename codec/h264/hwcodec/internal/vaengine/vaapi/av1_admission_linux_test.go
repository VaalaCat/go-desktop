//go:build linux && !android

package vaapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/av1"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/codec"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/vaapi/sys"
	"github.com/VaalaCat/go-desktop/media"
)

func av1AdmissionFixture(t *testing.T) (key, inter, show []byte) {
	t.Helper()
	b, e := os.ReadFile("../../../../../../protocol/scrcpy/testdata/source.av1")
	if e != nil {
		t.Fatal(e)
	}
	if len(b) != 1781 {
		t.Fatal("incorrect AV1 fixture length", len(b))
	}
	// Real first/second encoded pictures; show_existing_frame = 1,
	// frame_to_show_map_idx = 0, then trailing one bit. No new tiles.
	return b[:988], b[988:], av1.AppendOBU(nil, av1.OBUFrameHeader, []byte{0x88})
}

func TestAV1PreflightNoMutationOnErrAgain(t *testing.T) {
	key, _, show := av1AdmissionFixture(t)
	p := codec.Packet{Data: append(bytes.Clone(key), show...), PTS: 123}
	for _, native := range []bool{false, true} {
		d := newDecoder(codec.DecoderConfig{Codec: codec.AV1}, nil)
		d.nativeOutput = native
		d.flushed = true
		// The grouped packet produces two outputs. It cannot enter the
		// four-picture queue with three occupied positions.
		if native {
			d.nativePending = make([]nativeOutput, 3)
		} else {
			d.av1.frames = make([]*codec.Frame, 3)
		}
		before := d.av1.state
		if e := d.Send(context.Background(), p); !errors.Is(e, codec.ErrAgain) {
			t.Fatalf("native=%v expected backpressure, got %v", native, e)
		}
		if !reflect.DeepEqual(before, d.av1.state) || len(d.av1.seqPayload) != 0 || !d.flushed || !d.waitKeyframe || d.seq != nil {
			t.Fatal("ErrAgain consumed parser or decoder state", native)
		}
		if native && len(d.nativePending) != 3 || !native && len(d.av1.frames) != 3 {
			t.Fatal("queue changed")
		}
	}
	d := newDecoder(codec.DecoderConfig{Codec: codec.AV1}, nil)
	d.nativeOutput = true
	d.nativeLeases = 1
	// Even with room in the output queue, initial allocation/reconfiguration
	// waits for old native leases before changing parser state.
	if e := d.Send(context.Background(), p); !errors.Is(e, codec.ErrAgain) {
		t.Fatal("sequence lease backpressure", e)
	}
	if d.av1.state.Seq != nil || d.seq != nil {
		t.Fatal("configuration consumed")
	}
}

func TestAV1PreflightRejectsImpossiblePacketAndMalformedTail(t *testing.T) {
	key, _, show := av1AdmissionFixture(t)
	d := newDecoder(codec.DecoderConfig{Codec: codec.AV1}, nil)
	tooMany := bytes.Clone(key)
	for i := 0; i < outputSlack; i++ {
		tooMany = append(tooMany, show...)
	}
	if e := d.Send(context.Background(), codec.Packet{Data: tooMany}); !errors.Is(e, codec.ErrInvalidData) || errors.Is(e, codec.ErrAgain) {
		t.Fatal("impossible queue request must not retry forever", e)
	}
	// A complete real keyframe followed by empty/truncated frame header
	// must not submit the earlier picture or mutate the sequence.
	bad := append(bytes.Clone(key), av1.AppendOBU(nil, av1.OBUFrameHeader, nil)...)
	if e := d.Send(context.Background(), codec.Packet{Data: bad}); !errors.Is(e, codec.ErrInvalidData) {
		t.Fatal("malformed second picture accepted", e)
	}
	if d.seq != nil || d.av1.state.Seq != nil || len(d.av1.frames) != 0 {
		t.Fatal("bad packet consumed")
	}
}

func TestAV1MultiOutputFakeDriver(t *testing.T) {
	if os.Getenv("GO_DESKTOP_OWNED_FAKE_VA") != "1" {
		t.Skip("requires isolated libva fake driver")
	}
	key, _, show := av1AdmissionFixture(t)
	if e := sys.Load(); e != nil {
		t.Fatal(e)
	}
	fd, e := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer fd.Close()
	displayID := sys.GetDisplayDRM(int32(fd.Fd()))
	if displayID == 0 {
		t.Fatal("fake VA display")
	}
	var major, minor int32
	if st := sys.Initialize(displayID, &major, &minor); st != 0 {
		t.Fatalf("fake display init %d", st)
	}
	defer sys.Terminate(displayID)
	ctx := context.Background()
	for _, native := range []bool{false, true} {
		name := "cpu-output"
		if native {
			name = "native-output"
		}
		t.Run(name, func(t *testing.T) {
			bridge, e := NewNativeVideoDecoder(displayID, media.AV1, 1000000)
			if e != nil {
				t.Fatal(e)
			}
			d := bridge.d
			d.nativeOutput = native
			defer d.Close()
			group := append(bytes.Clone(key), show...)
			group = append(group, show...)
			p := codec.Packet{Data: append(bytes.Clone(show), show...), PTS: 2}
			if e = d.Send(ctx, codec.Packet{Data: group, PTS: 1}); e != nil {
				t.Fatal("three-picture packet failed", e)
			}
			before := d.av1.state
			if e = d.Send(ctx, p); !errors.Is(e, codec.ErrAgain) {
				t.Fatalf("expected whole packet blocked, got %v", e)
			}
			if !reflect.DeepEqual(before, d.av1.state) {
				t.Fatal("blocked packet mutated parser")
			}
			var held []NativePicture
			for i := 0; i < 3; i++ {
				if native {
					pic, e := bridge.ReceiveNative(ctx)
					if e != nil {
						t.Fatal(e)
					}
					if pic.PTS != 1 || pic.Width != 160 || pic.Height != 96 {
						t.Fatal("native first outputs", pic)
					}
					if i > 0 && pic.ID != held[0].ID {
						t.Fatal("show_existing did not retain same reference")
					}
					held = append(held, pic)
				} else {
					f, e := d.Receive(ctx)
					if e != nil {
						t.Fatal(e)
					}
					if f.PTS != 1 || f.Width != 160 || f.Height != 96 {
						t.Fatal("CPU first outputs", f.PTS, f.Width, f.Height)
					}
					f.Release()
				}
			}
			if native {
				// Draining transfers ownership to the caller, not capacity
				// back to the decoder until those surface leases are closed.
				if e = d.Send(ctx, p); !errors.Is(e, codec.ErrAgain) {
					t.Fatal("native lease backpressure missing", e)
				}
				for _, v := range held {
					v.Release()
					v.Release()
				}
			}
			if e = d.Send(ctx, p); e != nil {
				t.Fatal("exact unconsumed retry failed", e)
			}
			for i := 0; i < 2; i++ {
				if native {
					v, e := bridge.ReceiveNative(ctx)
					if e != nil || v.PTS != 2 {
						t.Fatal("retry native output", v, e)
					}
					v.Release()
				} else {
					v, e := d.Receive(ctx)
					if e != nil || v.PTS != 2 {
						t.Fatal("retry CPU output", v, e)
					}
					v.Release()
				}
			}
			if e = d.Flush(ctx); e != nil {
				t.Fatal(e)
			}
			if native {
				if _, e = bridge.ReceiveNative(ctx); !errors.Is(e, io.EOF) {
					t.Fatal("unexpected extra native output", e)
				}
			} else {
				if _, e = d.Receive(ctx); !errors.Is(e, io.EOF) {
					t.Fatal("unexpected extra CPU output", e)
				}
			}
			if e = d.Close(); e != nil {
				t.Fatal(e)
			}
		})
	}
}
