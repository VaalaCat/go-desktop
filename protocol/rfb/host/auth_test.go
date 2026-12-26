package host

import (
	"context"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

func TestAuthenticatedHostDoesNotDowngrade(t *testing.T) {
	const secret = "Q7d!2mXe" // test-owned fixture
	for _, tc := range []struct {
		name, password string
		none, want     bool
	}{
		{"correct", secret, false, true}, {"wrong", "Wrong123", false, false}, {"no downgrade", secret, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			server, _, err := newSession(127, 10000)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			b, _ := frame.New(8, 8, 0)
			d, e := memory.New(b)
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			cfg := rfb.ServerConfig{AllowNone: tc.none}
			if !tc.none {
				cfg.VNCPassword = secret
			}
			done := make(chan error, 1)
			go func() { done <- rfb.NewServer(d, cfg).ServeConn(ctx, server.stream); server.stream.Close() }()
			client, e := NewClientWithPassword(127, 10000, tc.password, MetadataOptions{})
			if e != nil {
				t.Fatal(e)
			}
			defer client.Close()
			var ab, ba []byte
			pump := func(a, b *Session, p *[]byte) {
				if len(*p) == 0 {
					var out [17]byte
					n := a.Drain(out[:])
					*p = append((*p)[:0], out[:n]...)
				}
				if len(*p) > 0 {
					n, _ := b.Feed(*p)
					*p = (*p)[n:]
				}
			}
			for {
				pump(server, client, &ab)
				pump(client, server, &ba)
				st, _, _ := client.State()
				if st == Ready {
					if !tc.want {
						t.Fatal("authentication bypassed")
					}
					if client.FrameInfo().Sequence > 0 {
						break
					}
				}
				if st == Failed || st == Closed {
					if tc.want {
						_, _, e = client.State()
						t.Fatal(e)
					}
					break
				}
				if ctx.Err() != nil {
					t.Fatal("handshake timed out", tc.name)
				}
				// If a failed peer closed its write stream, signal EOF to the caller.
				if len(ab) == 0 {
					select {
					case <-done:
						client.EndInput()
					default:
					}
				}
				time.Sleep(time.Microsecond)
			}
		})
	}
	for _, bad := range []string{"", "123456789", "a\x00b"} {
		if c, e := NewClientWithPassword(128, 10000, bad, MetadataOptions{}); e == nil {
			c.Close()
			t.Fatal("invalid password accepted")
		}
	}
}
