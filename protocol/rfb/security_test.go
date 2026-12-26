package rfb

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
)

// Independent OpenSSL DES-ECB vector, password "password" has reversed-bit
// key 0e86ceceeef64e26, challenge bytes 00..0f. This is not a self-roundtrip.
func TestVNCAuthKnownChallenge(t *testing.T) {
	var challenge [16]byte
	for i := range challenge {
		challenge[i] = byte(i)
	}
	r, e := vncResponse("password", challenge)
	if e != nil {
		t.Fatal(e)
	}
	want, _ := hex.DecodeString("b866924125c8eebb9debc1db61c538e2")
	if !bytes.Equal(r[:], want) {
		t.Fatalf("response %x", r)
	}
}
func TestVNCAuthProtocolVersions(t *testing.T) {
	for _, v := range []int{3, 7, 8} {
		for _, wrong := range []bool{false, true} {
			t.Run(fmt.Sprintf("3.%d/wrong=%v", v, wrong), func(t *testing.T) {
				a, b := net.Pipe()
				defer a.Close()
				defer b.Close()
				a.SetDeadline(time.Now().Add(time.Second))
				b.SetDeadline(time.Now().Add(time.Second))
				done := make(chan error, 1)
				go func() {
					done <- serverSecurity(a, v, ServerConfig{VNCPassword: "xY6$k2z!", AllowNone: true}, Limits{}.normalized())
				}()
				pw := "xY6$k2z!"
				if wrong {
					pw = "wrong!!!"
				}
				cErr := clientSecurity(b, v, Limits{}.normalized(), true, pw)
				sErr := <-done
				if wrong {
					if !errors.Is(cErr, ErrAuthentication) || !errors.Is(sErr, ErrAuthentication) {
						t.Fatalf("wrong password: %v/%v", cErr, sErr)
					}
				} else if cErr != nil || sErr != nil {
					t.Fatalf("correct password: %v/%v", cErr, sErr)
				}
			})
		}
	}
}
func TestVNCAuthLoopbackTCPAndNoDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b := picture(40, 32)
	d, _ := memory.New(b)
	defer d.Close()
	s := NewServer(d, ServerConfig{VNCPassword: "xY6$k2z!", AllowNone: true, ReadOnly: true})
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	done := make(chan error, 4)
	go func() {
		for i := 0; i < 3; i++ {
			c, e := ln.Accept()
			if e != nil {
				done <- e
				return
			}
			go func() { done <- s.ServeConn(ctx, c) }()
		}
	}()
	dial := func(cfg ClientConfig) (*Client, error) {
		conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
		if e != nil {
			return nil, e
		}
		return Connect(ctx, conn, cfg)
	}
	if _, e = dial(ClientConfig{VNCPassword: "wrong!!!"}); !errors.Is(e, ErrAuthentication) {
		t.Fatalf("wrong password accepted: %v", e)
	}
	if e = <-done; !errors.Is(e, ErrAuthentication) {
		t.Fatalf("server wrong password: %v", e)
	}
	if _, e = dial(ClientConfig{AllowNone: true}); !errors.Is(e, ErrSecurity) {
		t.Fatalf("None downgrade accepted: %v", e)
	}
	<-done
	c, e := dial(ClientConfig{VNCPassword: "xY6$k2z!", AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	u := request(t, c, b.Bounds(), false)
	assertPixels(t, b, u.Buffer)
	if e = c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 97, Down: true}); e != nil {
		t.Fatal(e)
	}
	select {
	case <-d.Events():
		t.Fatal("read-only viewer injected input")
	case <-time.After(30 * time.Millisecond):
	}
	c.Close()
	<-done
}
func TestVNCAuthRejectsNoneFromServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	d, _ := memory.New(picture(8, 8))
	defer d.Close()
	l, r := net.Pipe()
	go NewServer(d, ServerConfig{AllowNone: true}).ServeConn(ctx, l)
	if _, e := Connect(ctx, r, ClientConfig{AllowNone: true, VNCPassword: "password"}); !errors.Is(e, ErrSecurity) {
		t.Fatalf("credentialed client downgraded: %v", e)
	}
	for _, p := range []string{"123456789", "abc\x00def"} {
		if _, e := securityKind(true, p); !errors.Is(e, ErrSecurity) {
			t.Fatal("invalid password accepted")
		}
	}
}

func TestTruncateVNCPassword(t *testing.T) {
	for _, tc := range []struct {
		name, serverPassword string
		truncate             bool
		wantErr              error
	}{
		{"disabled", "password", false, ErrSecurity},
		{"enabled", "password", true, nil},
		{"wrong password", "notright", true, ErrAuthentication},
		{"None only", "", true, ErrSecurity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			mem, err := memory.New(picture(4, 4))
			if err != nil {
				t.Fatal(err)
			}
			defer mem.Close()
			a, b := net.Pipe()
			done := make(chan error, 1)
			go func() {
				done <- NewServer(mem, ServerConfig{AllowNone: true, VNCPassword: tc.serverPassword}).ServeConn(ctx, a)
			}()
			c, err := Connect(ctx, b, ClientConfig{AllowNone: true, VNCPassword: "password!", TruncateVNCPassword: tc.truncate})
			defer func() { b.Close(); <-done }()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Connect = %v, want %v", err, tc.wantErr)
			}
			if err == nil {
				defer c.Close()
				assertPixels(t, picture(4, 4), request(t, c, image.Rect(0, 0, 4, 4), false).Buffer)
			}
		})
	}
}
