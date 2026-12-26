package scrcpy

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type oneByte struct{ io.ReadCloser }

func (r oneByte) Read(b []byte) (int, error) { return r.ReadCloser.Read(b[:min(len(b), 1)]) }

func fixture(t *testing.T) []byte {
	t.Helper()
	b, e := os.ReadFile("testdata/stream-v5.2.bin")
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func TestUpstreamVideoWire(t *testing.T) {
	ctx := context.Background()
	v, e := OpenVideo(ctx, oneByte{io.NopCloser(bytes.NewReader(fixture(t)))}, VideoOptions{ServerVersion: Version, ForwardDummy: true})
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	if v.DeviceName() != "fixture-device" {
		t.Fatal(v.DeviceName())
	}
	wants := []PacketKind{SessionPacket, ConfigPacket, FramePacket, FramePacket, SessionPacket, ConfigPacket, FramePacket}
	for i, kind := range wants {
		p, e := v.NextPacket(ctx)
		if e != nil || p.Kind != kind {
			t.Fatalf("packet %d kind=%v e=%v", i, p.Kind, e)
		}
		gen := uint64(1)
		if i >= 4 {
			gen = 2
		}
		if p.Session.Generation != gen || p.Session.Size != image.Pt(320, 180) || p.Session.ClientResized != (i >= 4) {
			t.Fatalf("packet %d %+v", i, p.Session)
		}
		if p.Kind == FramePacket {
			pts := int64(1_000_000)
			if i == 3 {
				pts = 1_100_000
			} else if i == 6 {
				pts = 1_200_000
			}
			if p.PTS != pts || p.Keyframe != (i != 3) {
				t.Fatalf("packet metadata %+v", p)
			}
		}
	}
	if _, e = v.NextPacket(ctx); !errors.Is(e, io.EOF) {
		t.Fatalf("EOF: %v", e)
	}
	if _, e = v.NextPacket(ctx); !errors.Is(e, io.ErrClosedPipe) {
		t.Fatalf("terminal: %v", e)
	}
}

func TestUpstreamSamplesAndIndependentDecode(t *testing.T) {
	ctx := context.Background()
	r, e := OpenSamples(ctx, oneByte{io.NopCloser(bytes.NewReader(fixture(t)[1:]))}, VideoOptions{ServerVersion: Version})
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	source, e := os.ReadFile("testdata/source.h264")
	if e != nil {
		t.Fatal(e)
	}
	// Source has AUD then SPS/PPS, upstream prepends SPS/PPS ahead of AU.
	key := append(append(append([]byte{}, source[6:40]...), source[:6]...), source[40:1322]...)
	var merged bytes.Buffer
	for i, want := range [][]byte{key, source[1322:], key} {
		s, e := r.Next(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if !bytes.Equal(s.Data, want) || s.PTS != 1_000_000+int64(i)*100_000 || s.TimeScale != 1_000_000 ||
			s.HasDTS || s.Keyframe != (i != 1) || s.Discontinuity != (i != 1) ||
			s.Codec != "h264" || s.Validate(defaultPacketBytes) != nil {
			t.Fatalf("sample %d bad metadata/data", i)
		}
		if r.Session().Generation != uint64(1+i/2) {
			t.Fatal(r.Session())
		}
		merged.Write(s.Data)
	}
	if _, e = r.Next(ctx); !errors.Is(e, io.EOF) {
		t.Fatal(e)
	}
	if _, e = exec.LookPath("ffmpeg"); e != nil {
		t.Log("FFmpeg unavailable; byte-exact samples verified")
		return
	}
	// Decode independently, comparing display output to the known source.
	run := func(data []byte) []string {
		t.Helper()
		cmd := exec.Command("ffmpeg", "-v", "error", "-f", "h264", "-i", "pipe:0", "-f", "framemd5", "-")
		cmd.Stdin = bytes.NewReader(data)
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("%v: %s", e, out)
		}
		var hashes []string
		for line := range strings.SplitSeq(string(out), "\n") {
			if line != "" && !strings.HasPrefix(line, "#") {
				ss := strings.Split(line, ",")
				hashes = append(hashes, strings.TrimSpace(ss[len(ss)-1]))
			}
		}
		return hashes
	}
	want := run(source)
	got := run(merged.Bytes())
	if len(want) != 2 || len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[0] {
		t.Fatalf("decoded hashes want %v got %v", want, got)
	}
	t.Logf("upstream Streamer fixture decoded 3 pictures; source hashes %v", got)
	if path := os.Getenv("GO_DESKTOP_SCRCPY_EVIDENCE"); path != "" {
		if e = os.WriteFile(path, merged.Bytes(), 0600); e != nil {
			t.Fatal(e)
		}
	}

}

func header(tag uint64, n uint32) []byte {
	var b [12]byte
	binary.BigEndian.PutUint64(b[:8], tag)
	binary.BigEndian.PutUint32(b[8:], n)
	return b[:]
}
func sessionHeader(w, h uint32) []byte { return header(flagSession|uint64(w), h) }
func makeVideo(h ...[]byte) []byte {
	b := append(make([]byte, 64), []byte("h264")...)
	for _, p := range h {
		b = append(b, p...)
	}
	return b
}

func TestMalformedVideo(t *testing.T) {
	ctx := context.Background()
	good := sessionHeader(320, 180)
	cases := []struct {
		name string
		wire []byte
		err  error
	}{
		{"missing session", makeVideo(header(0, 4)), ErrProtocol},
		{"unknown session flag", makeVideo(header(flagSession|(2<<32)|320, 180)), ErrProtocol},
		{"oversize dims", makeVideo(sessionHeader(20000, 100)), ErrProtocol},
		{"oversize pixels", makeVideo(sessionHeader(8192, 8192)), ErrProtocol},
		{"invalid config flags", makeVideo(good, header(flagConfig|flagKey, 8)), ErrProtocol},
		{"zero length", makeVideo(good, header(0, 0)), ErrProtocol},
		{"oversize length", makeVideo(good, header(0, ^uint32(0))), ErrProtocol},
		{"partial header", makeVideo(good, []byte{0, 1}), io.ErrUnexpectedEOF},
		{"no body", makeVideo(good, header(0, 4)), io.ErrUnexpectedEOF},
		{"partial body", makeVideo(good, header(0, 4), []byte{0, 0}), io.ErrUnexpectedEOF},
		{"avcc", makeVideo(good, header(0, 6), []byte{0, 0, 0, 2, 0x65, 1}), ErrProtocol},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, e := OpenVideo(ctx, io.NopCloser(bytes.NewReader(tc.wire)), VideoOptions{ServerVersion: Version})
			if e != nil {
				t.Fatal(e)
			}
			defer v.Close()
			for {
				_, e = v.NextPacket(ctx)
				if e != nil {
					break
				}
			}
			if !errors.Is(e, tc.err) {
				t.Fatalf("want %v, got %v", tc.err, e)
			}
			if _, e = v.NextPacket(ctx); !errors.Is(e, io.ErrClosedPipe) {
				t.Fatal(e)
			}
		})
	}
}

func TestHandshakeLimits(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		wire []byte
		opts VideoOptions
		err  error
	}{
		{makeVideo(), VideoOptions{ServerVersion: "5.1"}, ErrProtocol},
		{makeVideo(), VideoOptions{ServerVersion: Version, ForwardDummy: true}, ErrProtocol}, // framing shifted; codec ID invalid or truncated
		{append(make([]byte, 64), 0, 0, 0, 0), VideoOptions{ServerVersion: Version}, ErrDisabled},
		{append(make([]byte, 64), 0, 0, 0, 1), VideoOptions{ServerVersion: Version}, ErrServerConfig},
		{append(make([]byte, 64), []byte("h265")...), VideoOptions{ServerVersion: Version}, ErrProtocol},
	} {
		_, e := OpenVideo(ctx, io.NopCloser(bytes.NewReader(tc.wire)), tc.opts)
		if !errors.Is(e, tc.err) && !(tc.opts.ForwardDummy && errors.Is(e, io.ErrUnexpectedEOF)) {
			t.Fatalf("want %v got %v", tc.err, e)
		}
	}
}

func TestCombinedLimitAndReset(t *testing.T) {
	ctx := context.Background()
	good := sessionHeader(320, 180)
	config := []byte{0, 0, 1, 0x67, 1, 2}
	key := []byte{0, 0, 1, 0x65, 1, 2}
	buf := makeVideo(good, header(flagConfig, 6), config, header(flagKey, 6), key)
	r, e := OpenSamples(ctx, io.NopCloser(bytes.NewReader(buf)), VideoOptions{ServerVersion: Version, MaxPacketBytes: 8})
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if _, e = r.Next(ctx); !errors.Is(e, ErrProtocol) {
		t.Fatal(e)
	}
	// Config from a former session must never leak into a new one.
	buf = makeVideo(good, header(flagConfig, 6), config, good, header(10, 6), key, header(flagKey|20, 6), key)
	r, e = OpenSamples(ctx, io.NopCloser(bytes.NewReader(buf)), VideoOptions{ServerVersion: Version, MaxPacketBytes: 8})
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	s, e := r.Next(ctx)
	if e != nil || !bytes.Equal(s.Data, key) || s.PTS != 20 || !s.Discontinuity {
		t.Fatalf("reset: %v %v", s, e)
	}
}

func TestVideoCancellationClosesPartialRead(t *testing.T) {
	ctx := context.Background()
	a, b := net.Pipe()
	defer b.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = b.Write(makeVideo())
		_, _ = b.Write([]byte{0x80, 0, 0})
		var bb [1]byte
		_, _ = b.Read(bb[:])
	}()
	v, e := OpenVideo(ctx, a, VideoOptions{ServerVersion: Version})
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, e = v.NextPacket(readCtx); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("peer not released")
	}
	if _, e = v.NextPacket(ctx); !errors.Is(e, io.ErrClosedPipe) {
		t.Fatal(e)
	}
}

func TestCancelledBeforeReadDoesNotConsume(t *testing.T) {
	ctx := context.Background()
	v, e := OpenVideo(ctx, io.NopCloser(bytes.NewReader(fixture(t))), VideoOptions{ServerVersion: Version, ForwardDummy: true})
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = v.NextPacket(c); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if p, e := v.NextPacket(ctx); e != nil || p.Kind != SessionPacket {
		t.Fatal(p, e)
	}
}

func FuzzVideo(f *testing.F) {
	f.Add(sessionHeader(320, 180))
	f.Add([]byte{0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, b []byte) {
		v, e := OpenVideo(context.Background(), io.NopCloser(bytes.NewReader(makeVideo(b))), VideoOptions{ServerVersion: Version, MaxPacketBytes: 2048})
		if e != nil {
			t.Fatal(e)
		}
		defer v.Close()
		for i := 0; i < 32; i++ {
			if _, e = v.NextPacket(context.Background()); e != nil {
				return
			}
		}
	})
}
