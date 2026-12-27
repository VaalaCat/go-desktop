package host

import (
	"bytes"
	"runtime"
	"testing"
	"time"
)

func TestFrameInfoReportsDecodedEncoding(t *testing.T) {
	const width, height = 512, 320
	base := bytes.Repeat([]byte{6, 10, 24, 255}, width*height)
	gradient, checker := bytes.Clone(base), bytes.Clone(base)
	for y := range height {
		for x := range width {
			i := (y*width + x) * 4
			gradient[i], gradient[i+1], gradient[i+2] = byte(x+y), byte(y*3+x/3), byte(x*2+y/3)
			if (x+y)%2 == 0 {
				checker[i], checker[i+1], checker[i+2] = 128, 160, 200
			}
		}
	}
	for _, tc := range []struct {
		name                   string
		quality                int
		wantExact, wantChanged string
	}{{"exact", 0, "Tight", "ZRLE"}, {"jpeg", 40, "Tight", "Tight JPEG"}} {
		t.Run(tc.name, func(t *testing.T) {
			server, err := NewServerWithOptions(256<<10, 0, width, height, true, MetadataOptions{AllowJPEG: true, Cursor: true})
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			peer, err := NewClientWithOptions(256<<10, 0, true, MetadataOptions{JPEGQuality: tc.quality, Cursor: true})
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			if f := peer.FrameInfo(); f.Encoding != "" {
				t.Fatalf("before first frame: %+v", f)
			}
			var incoming, outgoing []byte
			var buf [16 << 10]byte
			pump := func(dst, src *Session, pending *[]byte) {
				if len(*pending) == 0 {
					*pending = append((*pending)[:0], buf[:src.Drain(buf[:])]...)
				}
				if len(*pending) == 0 {
					return
				}
				n, _ := dst.Feed(*pending)
				*pending = (*pending)[n:]
			}
			next := func(after uint64) FrameInfo {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					if info := peer.FrameInfo(); info.Sequence > after {
						return info
					}
					pump(peer, server, &incoming)
					pump(server, peer, &outgoing)
					runtime.Gosched()
				}
				t.Fatal("frame not received")
				return FrameInfo{}
			}
			if err := server.PublishFrame(base, width, height); err != nil {
				t.Fatal(err)
			}
			first := next(0)
			if first.Encoding != tc.wantExact {
				t.Fatalf("first encoding: got %q want %q", first.Encoding, tc.wantExact)
			}
			changed := checker
			if tc.quality > 0 {
				changed = gradient
			}
			if err := server.PublishFrame(changed, width, height); err != nil {
				t.Fatal(err)
			}
			second := next(first.Sequence)
			if second.Encoding != tc.wantChanged {
				t.Fatalf("changed encoding: got %q want %q", second.Encoding, tc.wantChanged)
			}
		})
	}
}

func TestOnChangePublishesTerminalState(t *testing.T) {
	for _, tc := range []struct {
		name, bytes string
		want        Status
	}{
		{"closed", "", Closed},
		{"failed", "NOT A VALID RFB VERSION\n", Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewClient(128, 0, true)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			states := make(chan Status, 16)
			client.OnChange(func() {
				status, _, _ := client.State()
				client.Drain(make([]byte, 128))
				if status == tc.want {
					client.Close()
				}
				states <- status
			})
			wait := func(want Status) {
				t.Helper()
				timer := time.NewTimer(time.Second)
				defer timer.Stop()
				for {
					select {
					case st := <-states:
						if st == want {
							return
						}
					case <-timer.C:
						t.Fatalf("never received status %v", want)
					}
				}
			}
			wait(Connecting)
			if _, err := client.Feed([]byte(tc.bytes)); err != nil {
				t.Fatal(err)
			}
			client.EndInput()
			wait(tc.want)
		})
	}
}
