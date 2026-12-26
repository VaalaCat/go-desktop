// Controlled X11 fixture benchmark. Run ONLY against a newly created,
// authenticated test-owned X server, never the user's existing desktop.
// TigerVNC is the X server and integrated VNC server; go-desktop uses XGB to
// capture that same X server. Tiger CPU includes X rendering, so process CPU
// values are not a pure encoder comparison. Same viewer, frames and timing.
package main

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"image"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type counter struct {
	io.ReadWriteCloser
	read atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, e := c.ReadWriteCloser.Read(p)
	c.read.Add(int64(n))
	return n, e
}

type view struct {
	name   string
	client *rfb.Client
	stream *counter
	pid    int
	cpu0   int64
	bytes0 int64
	lat    []time.Duration
}

func ticks(pid int) int64 {
	p, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	must(e)
	s := string(p)
	idx := strings.LastIndex(s, ")")
	f := strings.Fields(s[idx+1:])
	a, e := strconv.ParseInt(f[11], 10, 64)
	must(e)
	b, e := strconv.ParseInt(f[12], 10, 64)
	must(e)
	return a + b
}
func must(e error) {
	if e != nil {
		log.Fatal(e)
	}
}
func main() {
	if os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" || len(os.Args) != 3 {
		log.Fatal("requires explicit test-owned X fixture and two process IDs")
	}
	pid1, e := strconv.Atoi(os.Args[1])
	must(e)
	pid2, e := strconv.Atoi(os.Args[2])
	must(e)
	hzraw, e := exec.Command("getconf", "CLK_TCK").Output()
	must(e)
	hz, e := strconv.Atoi(strings.TrimSpace(string(hzraw)))
	must(e)
	x, e := xgb.NewConnDisplay(os.Getenv("DISPLAY"))
	must(e)
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x)
	if root.WidthInPixels != 1920 || root.HeightInPixels != 1080 {
		log.Fatal("wrong fixture size")
	}
	win, e := xproto.NewWindowId(x)
	must(e)
	must(xproto.CreateWindowChecked(x, root.RootDepth, win, root.Root, 0, 0, 1920, 1080, 0, xproto.WindowClassInputOutput, root.RootVisual, xproto.CwBackPixel, []uint32{0x172c42}).Check())
	must(xproto.MapWindowChecked(x, win).Check())
	gc, e := xproto.NewGcontextId(x)
	must(e)
	must(xproto.CreateGCChecked(x, gc, xproto.Drawable(win), xproto.GcForeground, []uint32{0xe1eef9}).Check())
	must(xproto.PolyFillRectangleChecked(x, xproto.Drawable(win), gc, []xproto.Rectangle{{X: 80, Y: 80, Width: 1760, Height: 880}}).Check())
	must(xproto.ChangeGCChecked(x, gc, xproto.GcForeground, []uint32{0x294a60}).Check())
	var lines []xproto.Rectangle
	for y := 150; y < 800; y += 24 {
		lines = append(lines, xproto.Rectangle{X: 130, Y: int16(y), Width: 950, Height: 8})
	}
	must(xproto.PolyFillRectangleChecked(x, xproto.Drawable(win), gc, lines).Check())
	colorA, colorB := uint32(0x20466b), uint32(0x136f63)
	paint := func(col uint32) {
		must(xproto.ChangeGCChecked(x, gc, xproto.GcForeground, []uint32{col}).Check())
		must(xproto.PolyFillRectangleChecked(x, xproto.Drawable(win), gc, []xproto.Rectangle{{X: 1300, Y: 300, Width: 256, Height: 128}}).Check())
		_, e = xproto.GetInputFocus(x).Reply()
		must(e)
	}
	paint(colorA)
	time.Sleep(150 * time.Millisecond)
	bounds := image.Rect(0, 0, 1920, 1080)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	for _, enc := range []string{"zrle", "tight"} {
		var views []*view
		for i, a := range []string{"127.0.0.1:15998", "127.0.0.1:15997"} {
			conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", a)
			must(e)
			stream := &counter{ReadWriteCloser: conn}
			cfg := rfb.ClientConfig{AllowNone: true, DisableTight: enc == "zrle", DisableZRLE: enc == "tight", PreferTight: enc == "tight"}
			c, e := rfb.Connect(ctx, stream, cfg)
			must(e)
			pid := []int{pid1, pid2}[i]
			v := &view{name: []string{"TigerVNC", "go-desktop"}[i], client: c, stream: stream, pid: pid}
			must(c.Request(bounds, false))
			u, e := c.ReadUpdate()
			must(e)
			if got := u.Buffer.Row(330, 1330, 1); got[0] != byte(colorA&255) || got[1] != byte(colorA>>8&255) || got[2] != byte(colorA>>16) {
				log.Fatal(v.name, "initial pixel mismatch", got)
			}
			fmt.Printf("%s %s initial bytes incl handshake=%d\n", v.name, enc, stream.read.Load())
			views = append(views, v)
		}
		for _, v := range views {
			must(v.client.Request(bounds, true))
			v.cpu0 = ticks(v.pid)
			v.bytes0 = v.stream.read.Load()
		}
		type result struct {
			v  *view
			at time.Time
		}
		expect := func(col uint32) chan result {
			done := make(chan result, len(views))
			for _, v := range views {
				go func(v *view) {
					for {
						u, e := v.client.ReadUpdate()
						must(e)
						p := u.Buffer.Row(330, 1330, 1)
						if p[0] == byte(col&255) && p[1] == byte(col>>8&255) && p[2] == byte(col>>16) {
							done <- result{v, time.Now()}
							return
						}
						must(v.client.Request(bounds, true))
					}
				}(v)
			}
			return done
		}
		// Actual readers remain blocked on the pending update during idle, so a
		// wire-byte count of zero measures the real data path, not unread buffers.
		done := expect(colorB)
		idleStart := time.Now()
		time.Sleep(time.Second)
		for _, v := range views {
			fmt.Printf("%s %s idle bytes=%d CPU=%.2f%%\n", v.name, enc, v.stream.read.Load()-v.bytes0, float64(ticks(v.pid)-v.cpu0)/float64(hz)/time.Since(idleStart).Seconds()*100)
			v.cpu0 = ticks(v.pid)
			v.bytes0 = v.stream.read.Load()
		}
		start := time.Now()
		const frames = 60
		for i := 0; i < frames; i++ {
			col := colorB
			if i%2 == 1 {
				col = colorA
			}
			if i > 0 {
				done = expect(col)
			}
			begin := time.Now()
			paint(col)
			for range views {
				res := <-done
				res.v.lat = append(res.v.lat, res.at.Sub(begin))
				must(res.v.client.Request(bounds, true))
			}
			if delta := 33*time.Millisecond - time.Since(begin); delta > 0 {
				time.Sleep(delta)
			}
		}

		elapsed := time.Since(start)
		for _, v := range views {
			var avg time.Duration
			for _, x := range v.lat {
				avg += x
			}
			avg /= time.Duration(len(v.lat))
			fmt.Printf("%s %s frames=%d elapsed=%s bytes=%d bytes/frame=%.1f CPU=%.2f%% avg paint-to-decode=%.2fms\n", v.name, enc, frames, elapsed.Round(time.Millisecond), v.stream.read.Load()-v.bytes0, float64(v.stream.read.Load()-v.bytes0)/frames, float64(ticks(v.pid)-v.cpu0)/float64(hz)/elapsed.Seconds()*100, float64(avg)/float64(time.Millisecond))
			v.client.Close()
		}
		paint(colorA)
		time.Sleep(150 * time.Millisecond)
	}
}
