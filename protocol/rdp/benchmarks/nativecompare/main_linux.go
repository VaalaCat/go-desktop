//go:build linux

// Diagnostic fixture ONLY: compares real TigerVNC and go-desktop RFB, and the
// independently implemented yardparty wire RDP server with gen2brain client,
// and the native Session lossless frame protocol.
// Requires an explicitly test-owned X server and loopback transport.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"math"
	"math/big"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func must(e error) {
	if e != nil {
		log.Fatal(e)
	}
}
func main() {
	if os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		log.Fatal("requires isolated X fixture")
	}
	if len(os.Args) < 2 {
		log.Fatal("serve, serve-session or bench")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	switch os.Args[1] {
	case "serve":
		must(serve(ctx, os.Args[2:]))
	case "serve-session":
		must(serveSession(ctx, os.Args[2:]))
	case "bench":
		must(bench(ctx, os.Args[2:]))
	default:
		log.Fatal("unknown mode")
	}
}
func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	port := fs.Int("port", 15996, "loopback")
	fps := fs.Float64("fps", 30, "capture ceiling")
	pinPath := fs.String("pin", "", "test pin file")
	trust := fs.Bool("trust-damage", false, "explicit trusted damage")
	coalesceDamage := fs.Bool("coalesce-damage", false, "explicit experimental X11 expensive-damage coalescing")
	losslessGFX := fs.Bool("lossless-gfx", false, "enable optional exact Yardparty GFX planar mode")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if *fps <= 0 || *fps > 120 {
		return errors.New("invalid capture FPS")
	}
	k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return e
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "isolated RDP comparison"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, e := x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k)
	if e != nil {
		return e
	}
	s := sha256.Sum256(der)
	if e = os.WriteFile(*pinPath, []byte(hex.EncodeToString(s[:])), 0600); e != nil {
		return e
	}
	eng, e := engine.Open(ctx, x11.NewProvider(x11.Options{FPS: *fps, TrustDamage: *trust, CoalesceExpensiveDamage: *coalesceDamage}), desktop.Spec{})
	if e != nil {
		return e
	}
	defer eng.Close()
	r, e := server.NewServer(server.ServerConfig{TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: k}}}, Authorize: func(_ context.Context, ci *server.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return errors.New("isolated auth denied")
		}
		return nil
	}, Open: func(context.Context, *server.ConnInfo) (desktop.Desktop, error) { return eng.Attach(false), nil }, MaxViewers: 1, LosslessGFX: *losslessGFX, FrameInterval: time.Duration(float64(time.Second) / *fps)})
	if e != nil {
		return e
	}
	ln, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if e != nil {
		return e
	}
	defer ln.Close()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	log.Printf("RDP ready %s", ln.Addr())
	for {
		conn, e := ln.Accept()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		if e = r.ServeConn(ctx, conn); e != nil && ctx.Err() == nil {
			log.Print(e)
		}
	}
}

type counter struct {
	net.Conn
	read atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, e := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, e
}

type viewer struct {
	name                             string
	pid                              int
	stream                           *counter
	rfb                              *rfb.Client
	rdp                              *client.Client
	ses                              *session.Client
	sessionCtx                       context.Context
	sessionPending                   chan sessionFrame
	last                             *frame.Buffer
	updates, intermediate            int64
	encodingCounts, initialEncodings map[int32]int64
	rfbProfile                       string
	lastRect                         bool
}

func (v *viewer) close() {
	if v.rfb != nil {
		v.rfb.Close()
	} else if v.rdp != nil {
		v.rdp.Close()
	} else if v.ses != nil {
		v.ses.Close()
	}
	v.stream.Close()
}
func (v *viewer) request(r image.Rectangle, incremental bool) error {
	if v.rfb != nil {
		return v.rfb.Request(r, incremental)
	} else if v.ses != nil {
		return v.requestSession()
	}
	return nil
}
func (v *viewer) read() (*frame.Buffer, error) {
	if v.rfb != nil {
		u, e := v.rfb.ReadUpdate()
		return u.Buffer, e
	}
	if v.ses != nil {
		return v.readSession()
	}
	f, e := v.rdp.ReadFrame(200 * time.Millisecond)
	return f.Buffer, e
}
func ticks(pid int) (int64, error) {
	p, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return 0, e
	}
	s := string(p)
	x := strings.Fields(s[strings.LastIndex(s, ")")+1:])
	a, _ := strconv.ParseInt(x[11], 10, 64)
	b, _ := strconv.ParseInt(x[12], 10, 64)
	return a + b, nil
}

func (v *viewer) validateEncodingTrace() error {
	if v.rfbProfile != "strict-zrle" || v.rfb == nil {
		return nil
	}
	var zrle int64
	for _, trace := range []map[int32]int64{v.initialEncodings, v.encodingCounts} {
		for enc, count := range trace {
			if enc >= 0 && enc != rfb.EncodingZRLE && count > 0 {
				return fmt.Errorf("strict ZRLE: %s sent encoding %d (%d rectangles)", v.name, enc, count)
			}
			if enc == rfb.EncodingZRLE {
				zrle += count
			}
		}
	}
	if zrle == 0 {
		return errors.New("strict ZRLE: no ZRLE rectangles observed")
	}
	return nil
}

type result struct {
	Name, Scenario, Encoding                                            string
	Width, Height, Frames                                               int
	FPS, CPUPercent, CPUmsPerFrame, MeanMS, P95MS, P99MS, BytesPerFrame float64
	PaintMeanMS, PaintP95MS, PaintP99MS                                 float64
	PrepareMeanMS, PrepareP95MS, PrepareP99MS                           float64
	XCommitMeanMS, XCommitP95MS, XCommitP99MS                           float64
	PostPaintMeanMS, PostPaintP95MS, PostPaintP99MS                     float64
	ClientFixtureCPUmsPerFrame                                          float64
	ReceivedUpdates, IntermediateUpdates                                int64
	Bytes                                                               int64
	Exact                                                               bool
	IdleCPU                                                             float64
	IdleBytes                                                           int64
	Error                                                               string
	RFBProfile                                                          string `json:",omitempty"`
	RFBLastRect                                                         bool
	InitialEncodings, UpdateEncodings                                   map[int32]int64 `json:",omitempty"`
	SourceXCPUmsPerFrame, CombinedHostCPUmsPerFrame                     float64
	ServerIncludesX                                                     bool
}
type fixture struct {
	x         *xgb.Conn
	win       xproto.Window
	gc        xproto.Gcontext
	depth     byte
	buf       *frame.Buffer
	w, h      int
	preparing bool
	pending   []func()
}

func newFixture() (*fixture, error) {
	x, e := xgb.NewConnDisplay(os.Getenv("DISPLAY"))
	if e != nil {
		return nil, e
	}
	root := xproto.Setup(x).DefaultScreen(x)
	w, h := int(root.WidthInPixels), int(root.HeightInPixels)
	if w < 640 || h < 480 || w > 3840 || h > 2160 {
		x.Close()
		return nil, errors.New("unexpected fixture resolution")
	}
	win, e := xproto.NewWindowId(x)
	if e != nil {
		return nil, e
	}
	if e = xproto.CreateWindowChecked(x, root.RootDepth, win, root.Root, 0, 0, uint16(w), uint16(h), 0, xproto.WindowClassInputOutput, root.RootVisual, xproto.CwBackPixel, []uint32{0x182b42}).Check(); e != nil {
		return nil, e
	}
	if e = xproto.MapWindowChecked(x, win).Check(); e != nil {
		return nil, e
	}
	gc, e := xproto.NewGcontextId(x)
	if e != nil {
		return nil, e
	}
	if e = xproto.CreateGCChecked(x, gc, xproto.Drawable(win), xproto.GcForeground, []uint32{0}).Check(); e != nil {
		return nil, e
	}
	b, e := frame.New(w, h, 0)
	if e != nil {
		return nil, e
	}
	f := &fixture{x: x, win: win, gc: gc, depth: root.RootDepth, buf: b, w: w, h: h}
	f.fill(b.Bounds(), 0x182b42)
	for y := 16; y < h; y += 16 {
		col := uint32(0x305060 + ((y * 127) & 0x5f7f9f))
		f.fill(image.Rect(64, y, w-64, min(h, y+8)), col)
	}
	_, e = xproto.GetInputFocus(x).Reply()
	return f, e
}
func (f *fixture) fill(r image.Rectangle, color uint32) {
	r = r.Intersect(f.buf.Bounds())
	if r.Empty() {
		return
	}
	f.emit(func() {
		xproto.ChangeGC(f.x, f.gc, xproto.GcForeground, []uint32{color})
		xproto.PolyFillRectangle(f.x, xproto.Drawable(f.win), f.gc, []xproto.Rectangle{{X: int16(r.Min.X), Y: int16(r.Min.Y), Width: uint16(r.Dx()), Height: uint16(r.Dy())}})
	})
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := f.buf.Row(y, r.Min.X, r.Dx())
		for i := 0; i < len(row); i += 4 {
			row[i], row[i+1], row[i+2], row[i+3] = byte(color), byte(color>>8), byte(color>>16), 255
		}
	}
}
func (f *fixture) draw(scenario string, i int) error {
	switch scenario {
	case "patch":
		color := uint32(0x20466b)
		if i%2 == 0 {
			color = 0x136f63
		}
		f.fill(image.Rect(f.w-380, 250, f.w-124, 378), color)
		f.fill(image.Rect(120, f.h-180, 152, f.h-148), color^0x33a521)
	case "scroll", "scroll-13", "full-scroll", "full-scroll-13":
		r := image.Rect(64, 64, f.w-64, f.h-64)
		if scenario == "full-scroll" || scenario == "full-scroll-13" {
			r = f.buf.Bounds()
		}
		dy := 16
		if scenario == "scroll-13" || scenario == "full-scroll-13" {
			dy = 13
		}
		f.emit(func() {
			xproto.CopyArea(f.x, xproto.Drawable(f.win), xproto.Drawable(f.win), f.gc, int16(r.Min.X), int16(r.Min.Y+dy), int16(r.Min.X), int16(r.Min.Y), uint16(r.Dx()), uint16(r.Dy()-dy))
		})
		for y := r.Min.Y; y < r.Max.Y-dy; y++ {
			copy(f.buf.Row(y, r.Min.X, r.Dx()), f.buf.Row(y+dy, r.Min.X, r.Dx()))
		}
		f.fill(image.Rect(r.Min.X, r.Max.Y-dy, r.Max.X, r.Max.Y), uint32(0x20466b+(i*33031)&0xffffff))
	case "video":
		// 640x360 deterministic textured motion, not synthetic random noise.
		w, h := min(640, f.w-64), min(360, f.h-64)
		x0, y0 := 32, 32
		data := make([]byte, w*h*4)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				j := (y*w + x) * 4
				data[j] = byte((x + i*7) ^ y)
				data[j+1] = byte(y*2 + i*3)
				data[j+2] = byte(x/2 + y/3 + i*11)
				data[j+3] = 255
			}
		}
		// <= 240 KiB per X11 request; no BIG-REQUESTS needed.
		rows := max(1, 240*1024/(w*4))
		for y := 0; y < h; y += rows {
			z := min(y+rows, h)
			f.emit(func() {
				xproto.PutImage(f.x, xproto.ImageFormatZPixmap, xproto.Drawable(f.win), f.gc, uint16(w), uint16(z-y), int16(x0), int16(y0+y), 0, f.depth, data[y*w*4:z*w*4])
			})
			for j := y; j < z; j++ {
				copy(f.buf.Row(y0+j, x0, w), data[j*w*4:(j+1)*w*4])
			}
		}
	case "full", "flat", "dense":
		// Deterministic full-screen mixed-entropy motion. Four equally sized
		// spatial classes: moving gradient, scrolling UI-style geometric
		// bands, textured/edge-heavy pattern, and high-entropy per-pixel
		// hash. Every quadrant varies its channels on every paint. This
		// is a reproducible synthetic stress workload, not actual video.
		w, h := f.w, f.h
		for y := 0; y < h; y++ {
			row := f.buf.Row(y, 0, w)
			for x := 0; x < w; x++ {
				j := x * 4
				var bl, g, r byte
				switch {
				case scenario == "flat" && (x < w/4 || x >= w/2 || y < h/3 || y >= 2*h/3):
					// Majority of a dirty screen is one solid color; the texture island
					// prevents a single fill encoding for the entire update.
					bl, g, r = byte(i*3+31), byte(i*5+61), byte(i*7+89)
				case scenario == "flat":
					bl, g, r = byte(x+y+i*11), byte(x*i+y*3), byte((x*y)>>5+i*13)
				case scenario != "dense" && y < h/2 && x < w/2:
					bl, g, r = byte((x+i*7)^y), byte(y*2+i*3), byte(x/2+y/3+i*11)
				case scenario != "dense" && y < h/2:
					// Geometric UI-like bands and moving window edges.
					cell := ((x+i*13)/32 + ((y+i*7)/16)*3) % 13
					bl, g, r = byte(cell*17+i*5), byte(cell*11+i*3), byte(cell*7+i*13)
				case scenario != "dense" && x < w/2:
					// Mixed local spatial detail with edge transitions.
					v := ((x + i*9) ^ ((y + i*5) * 3)) + ((x * y) >> 5)
					bl, g, r = byte(v), byte((v>>2)+x+i*7), byte((v>>4)^y^(i*17))
				default:
					// Intentionally incompressible component with a fixed
					// integer hash and frame-dependent seed, not a random
					// benchmark dependent on host RNG or input files.
					v := uint32(x) + uint32(y)*0x9e3779b1 + uint32(i+1)*0x85ebca6b
					v ^= v >> 16
					v *= 0x7feb352d
					v ^= v >> 15
					v *= 0x846ca68b
					v ^= v >> 16
					bl, g, r = byte(v), byte(v>>8), byte(v>>16)
				}
				row[j], row[j+1], row[j+2], row[j+3] = bl, g, r, 255
			}
		}
		// Expected pixels are already tightly packed; avoid an unnecessary
		// second 33 MiB generator allocation. X requests stay below 240KiB.
		rows := max(1, 240*1024/(w*4))
		for y := 0; y < h; y += rows {
			z := min(y+rows, h)
			// Copy the region payload logically before the final marker is
			// prepared? Its final color appearing a tiny bit early is safe:
			// marker request is still emitted in sequence and the final
			// image is exactly the same target. No concurrent buffer writes.
			f.emit(func() {
				xproto.PutImage(f.x, xproto.ImageFormatZPixmap, xproto.Drawable(f.win), f.gc, uint16(w), uint16(z-y), 0, int16(y), 0, f.depth, f.buf.Pix[y*f.buf.Stride:z*f.buf.Stride])
			})
		}
	default:
		return errors.New("unknown scenario")
	}
	f.fill(image.Rect(0, 0, 12, 12), uint32(i+1)*8191&0xffffff)
	if f.preparing {
		return nil
	}
	_, e := xproto.GetInputFocus(f.x).Reply()
	return e
}

// Build expected immutable pixels and an ordered X-request plan before any
// viewer goroutine compares against them. Readers can then drain transport
// concurrently with actual drawing, instead of intentionally letting the
// socket fill until all X painting completes.
func (f *fixture) emit(fn func()) {
	if f.preparing {
		f.pending = append(f.pending, fn)
	} else {
		fn()
	}
}
func (f *fixture) prepare(scenario string, i int) error {
	f.preparing = true
	f.pending = f.pending[:0]
	err := f.draw(scenario, i)
	f.preparing = false
	return err
}
func (f *fixture) commit() error {
	for _, fn := range f.pending {
		fn()
	}
	clear(f.pending)
	f.pending = f.pending[:0]
	_, err := xproto.GetInputFocus(f.x).Reply()
	return err
}

func exact(a, b *frame.Buffer) bool {
	if a == nil || a.Bounds() != b.Bounds() {
		return false
	}
	if a.Stride == b.Stride {
		return bytes.Equal(a.Pix[:a.Stride*a.Height], b.Pix[:b.Stride*b.Height])
	}
	for y := 0; y < a.Height; y++ {
		if !bytes.Equal(a.Row(y, 0, a.Width), b.Row(y, 0, b.Width)) {
			return false
		}
	}
	return true
}
func waitExact(ctx context.Context, v *viewer, want *frame.Buffer) (time.Time, error) {
	for {
		if e := ctx.Err(); e != nil {
			return time.Time{}, e
		}
		deadline := time.Now().Add(20 * time.Second)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		v.stream.SetReadDeadline(deadline)
		b, e := v.read()
		if errors.Is(e, client.ErrNoUpdate) {
			continue
		}
		at := time.Now()
		if e != nil {
			return at, e
		}
		v.updates++
		if exact(b, want) {
			v.last = b
			return at, nil
		}
		v.intermediate++
		if e = v.request(want.Bounds(), true); e != nil {
			return at, e
		}
	}
}
func snapshotPNG(path string, b *frame.Buffer) error {
	if path == "" {
		return nil
	}
	im := image.NewNRGBA(b.Bounds())
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			p := b.Row(y, x, 1)
			j := y*im.Stride + x*4
			im.Pix[j], im.Pix[j+1], im.Pix[j+2], im.Pix[j+3] = p[2], p[1], p[0], 255
		}
	}
	f, e := os.Create(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return png.Encode(f, im)
}
func bench(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	enc := fs.String("encoding", "tight", "tight or zrle")
	rfbProfile := fs.String("rfb-profile", "legacy", "legacy (single preferred codec + CopyRect), strict-zrle (no competing pixel codecs or CopyRect; fail on non-ZRLE rectangle), normal-lossless (Tight + ZRLE + CopyRect)")
	lastRect := fs.Bool("rfb-lastrect", false, "advertise LastRect capability")
	scenario := fs.String("scenario", "patch", "patch scroll scroll-13 full-scroll full-scroll-13 video full flat dense")
	frameTimeout := fs.Duration("frame-timeout", 30*time.Second, "exact frame timeout")
	frames := fs.Int("frames", 30, "number")
	fps := fs.Float64("fps", 30, "target maximum paints/sec")
	only := fs.String("only", "all", "all/tiger/vaala/rdp/rdp-gfx/session")
	tpid := fs.Int("tiger-pid", 0, "pid")
	vpid := fs.Int("godesktop-pid", 0, "pid")
	rpid := fs.Int("rdp-pid", 0, "pid optional")
	spid := fs.Int("session-pid", 0, "session fixture pid")
	pinPath := fs.String("pin", "", "RDP pin path")
	out := fs.String("png", "", "actual last SDK framebuffer")
	sourceClock := fs.Bool("source-clock", false, "independent source clock, one isolated endpoint")
	ageBudget := fs.Duration("age-budget", 100*time.Millisecond, "on-time source age threshold and drain window")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if *frameTimeout <= 0 || *frameTimeout > time.Minute || *frames < 1 || *frames > 300 || *tpid == 0 || ((*only == "vaala" || *only == "all") && *vpid == 0) || ((*only == "rdp" || *only == "rdp-gfx" || *only == "all") && *rpid == 0) || (*only == "session" && *spid == 0) || *fps <= 0 || *fps > 120 || (*only != "all" && *only != "tiger" && *only != "vaala" && *only != "rdp" && *only != "rdp-gfx" && *only != "session") {
		return errors.New("invalid fixture arguments")
	}
	if (*rfbProfile != "legacy" && *rfbProfile != "strict-zrle" && *rfbProfile != "normal-lossless") || (*rfbProfile == "strict-zrle" && *enc != "zrle") {
		return errors.New("invalid RFB encoding profile")
	}
	if *sourceClock && (*only == "all" || *ageBudget <= 0 || *ageBudget > 10*time.Second) {
		return errors.New("clock comparison requires one endpoint and bounded age budget")
	}
	rawHz, e := exec.Command("getconf", "CLK_TCK").Output()
	if e != nil {
		return e
	}
	hz, _ := strconv.ParseFloat(strings.TrimSpace(string(rawHz)), 64)
	f, e := newFixture()
	if e != nil {
		return e
	}
	defer f.x.Close()
	var views []*viewer
	defer func() {
		for _, v := range views {
			v.close()
		}
	}()
	for i, port := range []int{15998, 15997, 15996, 15995} {
		if i == 3 && *only != "session" {
			continue
		}
		if *only != "all" && *only != []string{"tiger", "vaala", "rdp", "session"}[i] && !(*only == "rdp-gfx" && i == 2) {
			continue
		}
		if i == 2 && *rpid == 0 {
			continue
		}
		conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if e != nil {
			return e
		}
		stream := &counter{Conn: conn}
		v := &viewer{name: []string{"TigerVNC", "go-desktop", "Yardparty-RDP", "go-desktop-Session"}[i], pid: []int{*tpid, *vpid, *rpid, *spid}[i], stream: stream}
		if i < 2 {
			v.rfbProfile, v.lastRect = *rfbProfile, *lastRect
			v.encodingCounts = make(map[int32]int64)
			cfg := rfb.ClientConfig{AllowNone: true, DisableTight: *enc == "zrle", DisableZRLE: *enc == "tight", PreferTight: *enc == "tight", EnableLastRect: *lastRect, ObserveEncoding: func(enc int32) { v.encodingCounts[enc]++ }}
			if *rfbProfile == "strict-zrle" {
				cfg.DisableTight, cfg.DisableZRLE, cfg.DisableCopyRect = true, false, true
			}
			if *rfbProfile == "normal-lossless" {
				cfg.DisableTight, cfg.DisableZRLE = false, false
			}
			v.rfb, e = rfb.Connect(ctx, stream, cfg)
		} else if i == 3 {
			v.sessionCtx = ctx
			v.ses, e = connectSession(ctx, stream, *pinPath)
		} else {
			pin, err := os.ReadFile(*pinPath)
			if err != nil {
				return err
			}
			v.rdp, e = client.Connect(ctx, stream, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: string(pin), Width: f.w, Height: f.h, DisableGFX: *only != "rdp-gfx"})
		}
		if e != nil {
			stream.Close()
			return fmt.Errorf("%s connect: %w", v.name, e)
		}
		views = append(views, v)
		if e = v.request(f.buf.Bounds(), false); e != nil {
			return e
		}
		init, cancel := context.WithTimeout(ctx, *frameTimeout)
		_, e = waitExact(init, v, f.buf)
		cancel()
		if e != nil {
			return fmt.Errorf("%s initial exact: %w", v.name, e)
		}
		if v.rfb != nil {
			v.initialEncodings = v.encodingCounts
			v.encodingCounts = make(map[int32]int64)
		}
		if v.rdp != nil && (*only == "rdp-gfx") != v.rdp.GFXActive() {
			return fmt.Errorf("RDP requested mode %q, negotiated GFX=%t", *only, v.rdp.GFXActive())
		}
	}
	idleCPU := make([]float64, len(views))
	idleBytes := make([]int64, len(views))
	startCPU := make([]int64, len(views))
	startBytes := make([]int64, len(views))
	lats := make([][]time.Duration, len(views))
	postLats := make([][]time.Duration, len(views))
	paintLats := make([]time.Duration, 0, *frames)
	prepareLats := make([]time.Duration, 0, *frames)
	commitLats := make([]time.Duration, 0, *frames)
	for i, v := range views {
		if e = v.request(f.buf.Bounds(), true); e != nil {
			return e
		}
		startCPU[i], _ = ticks(v.pid)
		startBytes[i] = v.stream.read.Load()
	}
	start := time.Now()
	time.Sleep(2 * time.Second)
	for i, v := range views {
		c, _ := ticks(v.pid)
		idleCPU[i] = float64(c-startCPU[i]) / hz / time.Since(start).Seconds() * 100
		idleBytes[i] = v.stream.read.Load() - startBytes[i]
		startCPU[i] = c
		startBytes[i] = v.stream.read.Load()
	}
	for _, v := range views {
		v.updates, v.intermediate = 0, 0
	}
	clientStart, _ := ticks(os.Getpid())
	if *sourceClock {
		return runClock(ctx, views[0], f, *scenario, *enc, *frames, *fps, hz, *ageBudget, startCPU[0], startBytes[0], clientStart, *tpid)
	}
	sourceStart, e := ticks(*tpid)
	if e != nil {
		return e
	}
	started := time.Now()
	for n := 0; n < *frames; n++ {
		begin := time.Now()
		if e = f.prepare(*scenario, n); e != nil {
			return e
		}
		prepared := time.Now()
		prepareLats = append(prepareLats, prepared.Sub(begin))
		type one struct {
			i  int
			at time.Time
			e  error
		}
		done := make(chan one, len(views))
		sub, stop := context.WithTimeout(ctx, *frameTimeout)
		for i, v := range views {
			go func(i int, v *viewer) { at, e := waitExact(sub, v, f.buf); done <- one{i, at, e} }(i, v)
		}
		if e = f.commit(); e != nil {
			stop()
			return e
		}
		committed := time.Now()
		commitLats = append(commitLats, committed.Sub(prepared))
		paintLats = append(paintLats, committed.Sub(begin))
		var first error
		for range views {
			r := <-done
			if r.e != nil {
				first = errors.Join(first, fmt.Errorf("%s frame %d exact verification: %w", views[r.i].name, n, r.e))
				continue
			}
			lats[r.i] = append(lats[r.i], r.at.Sub(begin))
			postLats[r.i] = append(postLats[r.i], r.at.Sub(committed))
		}
		stop()
		if first != nil {
			return first
		}
		for _, v := range views {
			if e = v.request(f.buf.Bounds(), true); e != nil {
				return e
			}
		}
		if delay := time.Duration(float64(time.Second) / *fps) - time.Since(begin); delay > 0 {
			time.Sleep(delay)
		}
	}
	elapsed := time.Since(started)
	clientEnd, _ := ticks(os.Getpid())
	sourceEnd, e := ticks(*tpid)
	if e != nil {
		return e
	}
	pm, p95, p99 := latencyMetrics(paintLats)
	prepMean, prep95, prep99 := latencyMetrics(prepareLats)
	commitMean, commit95, commit99 := latencyMetrics(commitLats)
	for i, v := range views {
		c, _ := ticks(v.pid)
		sent := v.stream.read.Load() - startBytes[i]
		mean, p95full, p99full := latencyMetrics(lats[i])
		postMean, post95, post99 := latencyMetrics(postLats[i])
		n := len(lats[i])
		r := result{Name: v.name, Scenario: *scenario, Encoding: *enc, Width: f.w, Height: f.h, Frames: n, FPS: float64(n) / elapsed.Seconds(), CPUPercent: float64(c-startCPU[i]) / hz / elapsed.Seconds() * 100, CPUmsPerFrame: float64(c-startCPU[i]) / hz * 1000 / float64(n), MeanMS: mean, P95MS: p95full, P99MS: p99full, PaintMeanMS: pm, PaintP95MS: p95, PaintP99MS: p99, PrepareMeanMS: prepMean, PrepareP95MS: prep95, PrepareP99MS: prep99, XCommitMeanMS: commitMean, XCommitP95MS: commit95, XCommitP99MS: commit99, PostPaintMeanMS: postMean, PostPaintP95MS: post95, PostPaintP99MS: post99, ClientFixtureCPUmsPerFrame: float64(clientEnd-clientStart) / hz * 1000 / float64(n), ReceivedUpdates: v.updates, IntermediateUpdates: v.intermediate, Bytes: sent, BytesPerFrame: float64(sent) / float64(n), IdleCPU: idleCPU[i], IdleBytes: idleBytes[i], Exact: true}

		r.ServerIncludesX = v.pid == *tpid
		r.SourceXCPUmsPerFrame = float64(sourceEnd-sourceStart) / hz * 1000 / float64(n)
		r.CombinedHostCPUmsPerFrame = r.CPUmsPerFrame
		if !r.ServerIncludesX {
			r.CombinedHostCPUmsPerFrame += r.SourceXCPUmsPerFrame
		}
		if v.ses != nil {
			r.Encoding = sessionEncoding(v.ses)
		}
		if v.rdp != nil {
			r.Encoding = "RDP/TLS legacy bitmap"
			if v.rdp.GFXActive() {
				r.Encoding = "RDP/GFX/TLS lossless planar"
			}
		}
		r.RFBProfile, r.RFBLastRect, r.InitialEncodings, r.UpdateEncodings = v.rfbProfile, v.lastRect, v.initialEncodings, v.encodingCounts
		if e := json.NewEncoder(os.Stdout).Encode(r); e != nil {
			return e
		}
		if e := v.validateEncodingTrace(); e != nil {
			return e
		}
	}
	if *out != "" {
		for _, v := range views {
			if v.name == "go-desktop" || *only != "all" {
				return snapshotPNG(*out, v.last)
			}
		}
	}
	return nil
}

// Nearest-rank percentiles: index ceil(p*n)-1. P99 with fewer than 100
// samples is the observed max, not a stable estimate of population tail.
func latencyMetrics(ds []time.Duration) (mean, p95, p99 float64) {
	if len(ds) == 0 {
		return
	}
	var sum time.Duration
	for _, d := range ds {
		sum += d
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	percentile := func(p float64) float64 { return ms(ds[int(math.Ceil(p*float64(len(ds))))-1]) }
	return ms(sum) / float64(len(ds)), percentile(.95), percentile(.99)
}

var _ io.Reader = (*counter)(nil)
