//go:build darwin

package main

import (
	"context"
	"errors"
	"os"

	"github.com/VaalaCat/go-desktop/backend/darwin/nativecapture"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

func serveNative(ctx context.Context, id string) (err error) {
	d, e := nativecapture.NewProvider(nativecapture.Options{FPS: 30, ShowsCursor: true}).Open(ctx, desktop.Spec{DisplayID: id})
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	stream, e := stdio.New(os.Stdin, os.Stdout)
	if e != nil {
		return e
	}
	return rfb.NewServer(d, rfb.ServerConfig{AllowNone: true, ReadOnly: true, H264SurfaceEncoder: hwcodec.SurfaceEncoderFactory(hwcodec.Options{FPS: 30, Bitrate: 6_000_000})}).ServeConn(ctx, stream)
}
