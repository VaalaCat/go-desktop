// Package cli implements stdio, capture, and display commands.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/cliconfig"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
	"github.com/VaalaCat/go-desktop/transport/websocket"
)

type command struct {
	stdin  io.ReadCloser
	stdout io.WriteCloser
	stderr io.Writer
	log    *log.Logger
	video  VideoFactories
}

// Child stderr and the CLI logger can write concurrently to the host's writer.
type diagnosticWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *diagnosticWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Write(p)
}

// Run executes one core CLI command with the host's streams and video factories.
func Run(ctx context.Context, args []string, stdin io.ReadCloser, stdout io.WriteCloser, stderr io.Writer, video VideoFactories) error {
	if len(args) == 0 {
		return fmt.Errorf("missing command")
	}
	if _, file := stderr.(*os.File); !file {
		stderr = &diagnosticWriter{out: stderr}
	}
	c := command{stdin: stdin, stdout: stdout, stderr: stderr, log: log.New(stderr, "", log.LstdFlags|log.Lmicroseconds), video: video}
	switch args[0] {
	case "serve-stdio":
		return c.serveSyntheticStdio(ctx, args[1:])
	case "capture":
		return c.capture(ctx, args[1:])
	case "capture-stdio":
		return c.captureStdio(ctx, args[1:])
	case "displays":
		return c.listNative(ctx, args[1:])
	case "native-stdio":
		return c.serveNativeStdio(ctx, args[1:])
	case "video-capabilities":
		return c.videoCapabilities(ctx, args[1:])
	case "video-check":
		return c.videoCheck(ctx, args[1:])
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func (c *command) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	return fs
}

func (c *command) serveSyntheticStdio(parent context.Context, args []string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	fs := c.flags("serve-stdio")
	auth := addVNCAuthFlags(fs)
	tlsFlags := addVNCTLSFlags(fs)
	input := fs.Bool("allow-input", true, "allow input on the synthetic fixture")
	clipboard := fs.Bool("allow-clipboard", false, "explicitly enable synthetic in-memory clipboard only")
	fs.String("listen", "127.0.0.1:5900", "unused on stdio")
	httpAddr := fs.String("http", "", "unused on stdio")
	fs.String("web-dir", "", "unused on stdio")
	encoding := fs.String("encoding", "auto", "auto, raw, zrle or tight")
	jpegQuality := fs.Int("jpeg-quality", 0, "lossy JPEG quality ceiling (1–100; 0 protocol default)")
	allowJPEG := fs.Bool("allow-jpeg", false, "RFB: allow negotiated Tight JPEG for dynamic high-color updates; default exact")
	width := fs.Int("width", 640, "synthetic width")
	height := fs.Int("height", 360, "synthetic height")
	fps := fs.Int("fps", 5, "synthetic animation FPS; 0 is static")
	proto := fs.String("protocol", "rfb", "rfb or session (stdio only)")
	videoMode := fs.String("video", "off", "off, h264, adaptive, region, multi or multi-adaptive (Session); optional hardware build")
	bitrate := fs.Int("bitrate", 4_000_000, "video bit/s")
	codecs := fs.String("codecs", "", "ordered Session video codecs (default h264,h265,av1)")
	pictureLatency := fs.Duration("picture-latency", 0, "Session auto: automatic when omitted; explicit duration favors latency (e.g. 120ms); explicit 0 disables latency objective")
	videoNode := fs.String("video-render-node", "", "explicit Linux hardware codec render node")
	if e := cliconfig.Parse(fs, args); e != nil {
		return e
	}
	// Visit includes command flags, environment and JSON resolved by
	// cliconfig; preserve explicit off/zero at every configuration level.
	if *proto == "session" && !flagWasSet(fs, "video") {
		*videoMode = "auto"
	}

	if *jpegQuality < 0 || *jpegQuality > 100 {
		return fmt.Errorf("jpeg-quality must be 0..100")
	}
	if *jpegQuality > 0 && (*proto == "rfb" && !*allowJPEG || *proto == "session" && *videoMode != "auto") {
		return fmt.Errorf("jpeg-quality requires -allow-jpeg (RFB) or -video auto (Session)")
	}
	if err := tlsFlags.validateStdio(); err != nil {
		return err
	}
	if *proto != "rfb" && *proto != "session" {
		return fmt.Errorf("unknown protocol %q", *proto)
	}
	if err := validatePictureLatency(*proto, *videoMode, *pictureLatency); err != nil {
		return err
	}
	if *allowJPEG && (*proto != "rfb" || *encoding == "raw" || *encoding == "zrle") {
		return fmt.Errorf("allow-jpeg requires RFB with Tight or auto encoding")
	}
	if err := validateVideoFlags(*proto, *videoMode, *codecs, *videoNode); err != nil {
		return err
	}
	if *proto == "session" && (*httpAddr != "" || (*videoMode != "off" && *videoMode != "auto" && *videoMode != "adaptive" && *videoMode != "region" && *videoMode != "multi" && *videoMode != "multi-adaptive") || *encoding != "auto") {
		return fmt.Errorf("synthetic session requires stdio and video off, auto, adaptive, region, multi, or multi-adaptive (no native surfaces)")
	}
	if *proto == "session" && auth.hasCredentials() {
		return fmt.Errorf("Session trusted stdio does not accept VNC credentials")
	}
	cfg := rfb.ServerConfig{AllowJPEG: *allowJPEG, JPEGQuality: *jpegQuality, Name: "go-desktop · synthetic desktop", ReadOnly: !*input, AllowClipboard: *clipboard}
	if *proto == "rfb" {
		if e := auth.stdioServer(&cfg); e != nil {
			return e
		}
	}
	if *fps < 0 || *fps > 60 {
		return fmt.Errorf("fps must be 0..60")
	}
	b, e := frame.New(*width, *height, 0)
	if e != nil {
		return e
	}
	paint(b, 0)
	d, e := memory.New(b)
	if e != nil {
		return e
	}
	defer d.Close()
	var source desktop.Source = d
	if *clipboard {
		source = newSyntheticClipboard(d)
	}
	var tasks sync.WaitGroup
	defer func() { cancel(); tasks.Wait() }()
	tasks.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case evt := <-d.Events():
				switch evt.Kind {
				case desktop.Key:
					c.log.Printf("synthetic key keysym=%#x down=%v", evt.Keysym, evt.Down)
				case desktop.Pointer:
					c.log.Printf("synthetic pointer x=%d y=%d buttons=%d", evt.Position.X, evt.Position.Y, evt.Buttons)
				case desktop.Clipboard:
					c.log.Printf("synthetic clipboard (%d bytes)", len(evt.Text))
				}
			}
		}
	})
	if *fps > 0 {
		tasks.Go(func() {
			tick := time.NewTicker(time.Second / time.Duration(*fps))
			defer tick.Stop()
			i := 0
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					i++
					paint(b, i)
					_ = d.Publish(b)
				}
			}
		})
	}
	if *proto == "session" {
		scfg := session.ServerConfig{JPEGQuality: *jpegQuality, TrustedStream: true, AllowInput: *input, AllowClipboard: *clipboard}
		if err := configureSessionVideo(ctx, &scfg, c.video, c.log, *videoMode, *codecs, *videoNode, float64(max(1, *fps)), *bitrate); err != nil {
			return err
		}
		if *videoMode == "auto" && flagWasSet(fs, "picture-latency") {
			scfg.Pacing.TargetPictureLatency = *pictureLatency
			scfg.Pacing.DisablePictureLatency = *pictureLatency == 0
		}
		return c.servePeerStdio(ctx, source, scfg)
	}
	if *videoMode == "native" || *videoMode == "native-adaptive" || *videoMode == "native-region" {
		return fmt.Errorf("synthetic source has no native surface")
	}
	if err := configureServerVideo(&cfg, c.video, *videoMode, float64(max(1, *fps)), *bitrate); err != nil {
		return err
	}
	if err := serverEncoding(&cfg, *encoding); err != nil {
		return err
	}
	return c.serveStdio(ctx, source, cfg)
}

// paint intentionally keeps most of the scene unchanged. No OS screen access.
func paint(b *frame.Buffer, step int) {
	img := image.NewNRGBA(b.Bounds())
	draw.Draw(img, img.Bounds(), &image.Uniform{C: color.NRGBA{R: 16, G: 35, B: 54, A: 255}}, image.Point{}, draw.Src)
	w, h := b.Width, b.Height
	rect := func(r image.Rectangle, c color.NRGBA) {
		draw.Draw(img, r.Intersect(img.Bounds()), &image.Uniform{C: c}, image.Point{}, draw.Src)
	}
	rect(image.Rect(0, 0, w, max(1, h/12)), color.NRGBA{R: 29, G: 70, B: 102, A: 255})
	rect(image.Rect(w/14, h/6, w*13/14, h*5/6), color.NRGBA{R: 236, G: 244, B: 250, A: 255})
	for y := h / 4; y < h*3/5; y += max(1, h/16) {
		rect(image.Rect(w/9, y, w*3/5, y+max(1, h/60)), color.NRGBA{R: 69, G: 107, B: 140, A: 255})
	}
	rect(image.Rect(w*2/3, h/4, w*8/9, h*3/5), color.NRGBA{R: 197, G: 220, B: 238, A: 255})
	x := w/9 + (step*max(1, w/160))%max(1, w*2/3)
	rect(image.Rect(x, h*2/3, x+max(1, w/11), h*3/4), color.NRGBA{R: 25, G: 126, B: 161, A: 255})
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*img.Stride + x*4
			j := y*b.Stride + x*4
			b.Pix[j] = img.Pix[i+2]
			b.Pix[j+1] = img.Pix[i+1]
			b.Pix[j+2] = img.Pix[i]
			b.Pix[j+3] = 255
		}
	}
}
func (c *command) capture(ctx context.Context, args []string) error {
	fs := c.flags("capture")
	addr := fs.String("addr", "127.0.0.1:5900", "trusted host:port or ws(s):// URL")
	out := fs.String("out", "frame.png", "output PNG")
	auth := addVNCAuthFlags(fs)
	encoding := fs.String("encoding", "auto", "auto, raw, zrle or tight")
	proto := fs.String("protocol", "rfb", "rfb or session")
	videoMode := fs.String("video", "off", "off, h264, multi, native-multi or multi-adaptive (Session)")
	codecs := fs.String("codecs", "", "ordered Session video codecs (default h264,h265,av1)")
	videoNode := fs.String("video-render-node", "", "explicit Linux hardware codec render node")
	if e := cliconfig.Parse(fs, args); e != nil {
		return e
	}
	if err := validateVideoFlags(*proto, *videoMode, *codecs, *videoNode); err != nil {
		return err
	}
	if *videoMode == "auto" {
		return fmt.Errorf("auto video requires native-stdio -protocol session")
	}
	if *videoMode == "native-multi-adaptive" {
		return fmt.Errorf("native-multi-adaptive is a server mode; capture with -video multi-adaptive for CPU composition")
	}
	if *videoMode == "native-multi" && !strings.HasSuffix(strings.ToLower(*out), ".json") {
		return fmt.Errorf("native-multi requires -out report.json (native lease metadata, not PNG)")
	}
	var rfbAuth rfb.ClientConfig
	if *proto == "rfb" {
		var e error
		rfbAuth, e = auth.client(*addr)
		if e != nil {
			return e
		}
	} else if !*auth.trustedNone || auth.hasCredentials() {
		return fmt.Errorf("Session capture requires explicit -trusted-none on caller-owned trusted transport; VNC credentials do not apply")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var conn io.ReadWriteCloser
	var e error
	if strings.HasPrefix(*addr, "ws://") || strings.HasPrefix(*addr, "wss://") {
		conn, e = websocket.Dial(ctx, *addr, nil)
	} else {
		conn, e = (&net.Dialer{}).DialContext(ctx, "tcp", *addr)
	}
	if e != nil {
		return e
	}
	return c.captureWithProtocol(ctx, conn, *out, *encoding, *videoMode, *proto, *codecs, *videoNode, rfbAuth)
}
func (c *command) captureStream(ctx context.Context, conn io.ReadWriteCloser, out, encoding, videoMode string, cfg rfb.ClientConfig) error {
	if err := configureClientVideo(&cfg, c.video, videoMode); err != nil {
		conn.Close()
		return err
	}
	if err := clientEncoding(&cfg, encoding); err != nil {
		conn.Close()
		return err
	}
	peer, e := rfb.Connect(ctx, conn, cfg)
	if e != nil {
		return e
	}
	defer peer.Close()
	info := peer.Info()
	if e = peer.Request(image.Rect(0, 0, info.Width, info.Height), false); e != nil {
		return e
	}
	u, e := peer.ReadUpdate()
	if e != nil {
		return e
	}
	if u.Resized {
		if e = peer.Request(u.Buffer.Bounds(), false); e != nil {
			return e
		}
		u, e = peer.ReadUpdate()
		if e != nil {
			return e
		}
	}
	if e = saveFrame(u.Buffer, out); e != nil {
		return e
	}
	c.log.Printf("captured %s (%dx%d), %d rectangles, to %s", info.Name, u.Buffer.Width, u.Buffer.Height, len(u.Damage), out)
	return nil
}
func saveFrame(b *frame.Buffer, out string) error {
	if e := b.Validate(0); e != nil {
		return e
	}
	img := image.NewNRGBA(b.Bounds())
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			i := y*b.Stride + x*4
			j := y*img.Stride + x*4
			img.Pix[j] = b.Pix[i+2]
			img.Pix[j+1] = b.Pix[i+1]
			img.Pix[j+2] = b.Pix[i]
			img.Pix[j+3] = 255
		}
	}
	f, e := os.Create(out)
	if e != nil {
		return e
	}
	e = png.Encode(f, img)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return nil
}

func serverEncoding(c *rfb.ServerConfig, s string) error {
	switch s {
	case "auto":
	case "raw":
		c.DisableZRLE = true
		c.DisableTight = true
		c.DisableCopyRect = true
	case "zrle":
		c.DisableTight = true
	case "tight":
		c.DisableZRLE = true
	default:
		return fmt.Errorf("unknown encoding %q", s)
	}
	return nil
}
func clientEncoding(c *rfb.ClientConfig, s string) error {
	switch s {
	case "auto":
	case "raw":
		c.DisableZRLE = true
		c.DisableTight = true
		c.DisableCopyRect = true
	case "zrle":
		c.DisableTight = true
	case "tight":
		c.DisableZRLE = true
		c.PreferTight = true
	default:
		return fmt.Errorf("unknown encoding %q", s)
	}
	return nil
}

// protocolStdio joins host-provided streams, rejecting terminal output.
func (c *command) protocolStdio() (*stdio.Stream, error) {
	if file, ok := c.stdout.(*os.File); ok {
		st, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if st.Mode()&os.ModeCharDevice != 0 {
			return nil, fmt.Errorf("stdio: stdout must be a binary pipe, not an interactive terminal")
		}
	}
	return stdio.New(c.stdin, c.stdout)
}

func (c *command) serveStdio(ctx context.Context, d desktop.Source, cfg rfb.ServerConfig) error {
	conn, err := c.protocolStdio()
	if err != nil {
		return err
	}
	c.log.Print("RFB stdio (binary stdout, trusted caller-owned channel, no listener)")
	return rfb.NewServer(d, cfg).ServeConn(ctx, conn)
}
func (c *command) captureStdio(parent context.Context, args []string) error {
	fs := c.flags("capture-stdio")
	out := fs.String("out", "frame.png", "output PNG")
	encoding := fs.String("encoding", "auto", "auto, raw, zrle or tight")
	proto := fs.String("protocol", "rfb", "rfb or session")
	videoMode := fs.String("video", "off", "off, h264, adaptive, region, multi, native-multi or multi-adaptive (Session)")
	codecs := fs.String("codecs", "", "ordered Session video codecs (default h264,h265,av1)")
	videoNode := fs.String("video-render-node", "", "explicit Linux hardware codec render node")
	if e := cliconfig.Parse(fs, args); e != nil {
		return e
	}
	if err := validateVideoFlags(*proto, *videoMode, *codecs, *videoNode); err != nil {
		return err
	}
	if *videoMode == "auto" {
		return fmt.Errorf("auto video requires native-stdio -protocol session")
	}
	if *videoMode == "native-multi-adaptive" {
		return fmt.Errorf("native-multi-adaptive is a server mode; capture with -video multi-adaptive for CPU composition")
	}
	if *videoMode == "native-multi" && !strings.HasSuffix(strings.ToLower(*out), ".json") {
		return fmt.Errorf("native-multi requires -out report.json (native lease metadata, not PNG)")
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return fmt.Errorf("capture-stdio: supply command and arguments after -- (e.g. ssh -T host go-desktop native-stdio)")
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	// Bound Wait when a descendant inherits the stderr pipe.
	cmd.WaitDelay = time.Second
	cmd.Stderr = c.stderr
	w, e := cmd.StdinPipe()
	if e != nil {
		return e
	}
	r, e := cmd.StdoutPipe()
	if e != nil {
		w.Close()
		return e
	}
	if e = cmd.Start(); e != nil {
		w.Close()
		r.Close()
		return e
	}
	conn, _ := stdio.New(r, w)
	e = c.captureWithProtocol(ctx, conn, *out, *encoding, *videoMode, *proto, *codecs, *videoNode, rfb.ClientConfig{AllowNone: true})
	_ = conn.Close()
	// EOF gives the child an opportunity to release a virtual display and
	// pressed input. Kill only if that graceful shutdown does not finish.
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case waitErr := <-done:
		return errors.Join(e, waitErr)
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		return errors.Join(e, fmt.Errorf("stdio: child did not exit after EOF, forced shutdown"))
	}
}

func (c *command) captureWithProtocol(ctx context.Context, conn io.ReadWriteCloser, out, encoding, videoMode, proto, codecs, node string, rfbAuth rfb.ClientConfig) error {
	switch proto {
	case "rfb":
		return c.captureStream(ctx, conn, out, encoding, videoMode, rfbAuth)
	case "session":
		if encoding != "auto" {
			conn.Close()
			return fmt.Errorf("session does not use RFB encoding flags")
		}
		if multiMode(videoMode) {
			return c.captureMulti(ctx, conn, out, videoMode, codecs, node)
		}
		requested := session.FeatureFrames
		if videoMode == "adaptive" || videoMode == "region" {
			requested = session.FeatureHybridVisual | session.FeatureFrames
			if videoMode == "region" {
				requested |= session.FeatureRegionVisual
			}
		} else if videoMode == "h264" {
			if c.video.Decoder == nil {
				conn.Close()
				return fmt.Errorf("H264 decoder requires hardware-enabled CLI")
			}
			requested = session.FeatureNativeVideo
		} else if videoMode != "off" {
			conn.Close()
			return fmt.Errorf("unknown video mode %q", videoMode)
		}
		peer, e := session.Connect(ctx, conn, session.ClientConfig{TrustedStream: true, Requested: requested})
		if e != nil {
			return e
		}
		defer peer.Close()
		if videoMode == "adaptive" || videoMode == "region" {
			v, e := peer.NextVisual(ctx)
			if e != nil {
				return e
			}
			if v.Mode == session.VisualLossless {
				return saveFrame(v.Frame.Buffer, out)
			}
			if c.video.Decoder == nil {
				return fmt.Errorf("adaptive video frame requires hardware decoder")
			}
			d, e := c.video.Decoder(ctx, v.Video.Size)
			if e != nil {
				return e
			}
			defer d.Close()
			f, e := d.Decode(ctx, v.Video.AnnexB)
			if e != nil {
				return e
			}
			if f == nil || f.Bounds().Size() != v.Video.Size {
				return fmt.Errorf("adaptive video wrong dimensions")
			}
			if v.Mode == session.VisualRegion {
				base := v.Frame.Buffer.Clone()
				for y := 0; y < v.Region.Dy(); y++ {
					copy(base.Row(v.Region.Min.Y+y, v.Region.Min.X, v.Region.Dx()), f.Row(y, 0, f.Width))
				}
				return saveFrame(base, out)
			}
			return saveFrame(f, out)
		}
		if videoMode == "h264" {
			p, e := peer.NextVideo(ctx)
			if e != nil {
				return e
			}
			d, e := c.video.Decoder(ctx, p.Size)
			if e != nil {
				return e
			}
			defer d.Close()
			reconstructed, e := d.Decode(ctx, p.AnnexB)
			if e != nil {
				return e
			}
			if reconstructed == nil || reconstructed.Bounds().Size() != p.Size {
				return fmt.Errorf("session video decoded wrong dimensions")
			}
			return saveFrame(reconstructed, out)
		}
		f, e := peer.NextFrame(ctx)
		if e != nil {
			return e
		}
		c.log.Printf("captured go-desktop Session %dx%d, seq=%d", f.Buffer.Width, f.Buffer.Height, f.Sequence)
		return saveFrame(f.Buffer, out)
	default:
		conn.Close()
		return fmt.Errorf("unknown protocol %q", proto)
	}
}
