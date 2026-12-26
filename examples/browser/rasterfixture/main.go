// Owned stdio fixture for the browser WASM mixed raster smoke test. No OS
// input or capture, network listener, or private data.
package main

import (
	"context"
	"log"
	"math/rand/v2"
	"os"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

func picture(step int) *frame.Buffer {
	f, e := frame.New(384, 256, 0)
	if e != nil {
		panic(e)
	}
	for i := 0; i < len(f.Pix); i += 4 {
		f.Pix[i], f.Pix[i+1], f.Pix[i+2], f.Pix[i+3] = 25, 30, 35, 255
	}
	if step == 0 {
		return f
	}
	r := rand.New(rand.NewPCG(uint64(step), 42))
	for y := 0; y < 256; y++ {
		row := f.Row(y, 128, 256)
		for i := 0; i < len(row); i += 4 {
			v := r.Uint32()
			row[i], row[i+1], row[i+2] = byte(v), byte(v>>8), byte(v>>16)
		}
	}
	for y := 8; y < 20; y++ {
		row := f.Row(y, 8, 12)
		for i := 0; i < len(row); i += 4 {
			row[i+2] = byte(80 + step*40)
		}
	}
	return f
}
func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, e := memory.NewOwned(picture(0))
	if e != nil {
		log.Fatal(e)
	}
	defer d.Close()
	conn, e := stdio.New(os.Stdin, os.Stdout)
	if e != nil {
		log.Fatal(e)
	}
	go func() {
		step := 0
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-d.Events():
				if ev.Kind == desktop.Key && ev.Down {
					step++
					if e := d.PublishOwned(picture(step)); e != nil {
						cancel()
						return
					}
				}
			}
		}
	}()
	s := session.NewServer(d, session.ServerConfig{TrustedStream: true, AllowInput: true, AllowJPEG: true, Hybrid: &session.AdaptiveVideoPolicy{}})
	if e = s.ServeConn(ctx, conn); e != nil && ctx.Err() == nil {
		log.Print(e)
	}
}
