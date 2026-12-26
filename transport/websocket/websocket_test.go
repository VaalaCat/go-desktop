//go:build !js && !wasip1

package websocket_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/transport/websocket"
)

func TestWebSocketRFB(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	b, _ := frame.New(31, 12, 0)
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i] = byte(i)
		b.Pix[i+3] = 255
	}
	d, _ := memory.New(b)
	defer d.Close()
	s := rfb.NewServer(d, rfb.ServerConfig{AllowNone: true})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, e := websocket.Accept(r.Context(), w, r, nil)
		if e != nil {
			return
		}
		_ = s.ServeConn(ctx, conn)
	}))
	defer server.Close()
	conn, e := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if e != nil {
		t.Fatal(e)
	}
	c, e := rfb.Connect(ctx, conn, rfb.ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if e = c.Request(b.Bounds(), false); e != nil {
		t.Fatal(e)
	}
	u, e := c.ReadUpdate()
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(b.Pix, u.Buffer.Pix) {
		t.Fatal("WebSocket pixels mismatch")
	}
}
