// Package websocket adapts binary WebSocket messages to an ordered byte stream.
// RFB itself has no WebSocket dependency.
package websocket

import (
	"context"
	"io"
	"net/http"

	ws "github.com/coder/websocket"
)

func Dial(ctx context.Context, url string, opts *ws.DialOptions) (io.ReadWriteCloser, error) {
	c, _, e := ws.Dial(ctx, url, opts)
	if e != nil {
		return nil, e
	}
	return ws.NetConn(ctx, c, ws.MessageBinary), nil
}

// Accept uses coder/websocket's origin checks by default. The caller MUST
// authenticate/authorize the HTTP request before upgrading outside trusted tests.
func Accept(ctx context.Context, w http.ResponseWriter, r *http.Request, opts *ws.AcceptOptions) (io.ReadWriteCloser, error) {
	c, e := ws.Accept(w, r, opts)
	if e != nil {
		return nil, e
	}
	return ws.NetConn(ctx, c, ws.MessageBinary), nil
}
