// Package cli provides a host-owned RDP listener and certificate commands.
// It supports TLS Client Info validation or explicitly required CredSSP NLA.
package cli

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/cliconfig"
	"github.com/VaalaCat/go-desktop/protocol/rdp/nla"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
)

type options struct {
	listen, cert, key, user, domain, passFile, plaintext, display, backend, security string
	synthetic, input, viewOnly, noClipboard, resize, cursor, gfx, requirePassword    bool
	maxSession, handshake                                                            time.Duration
	outputSize                                                                       image.Point
}

func parse(args []string, stderr io.Writer) (o options, err error) {
	fs := flag.NewFlagSet("go-desktop rdp-serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.security, "security", "tls", "tls (Client Info password), nla (required modern CredSSP), auto (prefer NLA with explicit TLS fallback)")
	fs.StringVar(&o.listen, "listen", "127.0.0.1:3389", "TCP address (loopback by default)")
	fs.StringVar(&o.cert, "tls-cert", "", "optional TLS certificate PEM (with -tls-key)")
	fs.StringVar(&o.key, "tls-key", "", "optional TLS private key PEM (with -tls-cert)")
	fs.StringVar(&o.user, "username", "", "RDP account name with password (default desktop; not an OS login)")
	fs.StringVar(&o.domain, "domain", "", "exact RDP account domain (default empty)")
	fs.StringVar(&o.plaintext, "password", "", "application password (UTF-8)")
	fs.StringVar(&o.passFile, "password-file", "", "private file containing password")
	protocol := fs.String("protocol", "rdp", "rdp")
	fs.StringVar(&o.display, "display", "", "native display ID (default primary)")
	fs.StringVar(&o.backend, "backend", "auto", "native capture backend")
	fs.Bool("allow-remote", false, "deprecated; remote binding is allowed by default")
	fs.BoolVar(&o.synthetic, "synthetic", false, "serve isolated test pattern; no OS capture or input")
	fs.DurationVar(&o.handshake, "handshake-timeout", 15*time.Second, "maximum time until valid password (1s–30s)")
	fs.DurationVar(&o.maxSession, "max-session", time.Hour, "maximum connection lifetime (includes handshake, 1m–24h)")
	allowInput := fs.Bool("allow-input", true, "allow native input (default true for native)")
	fs.BoolVar(&o.viewOnly, "view-only", false, "disable native input, clipboard and resize")
	allowClipboard := fs.Bool("allow-clipboard", true, "allow native clipboard synchronization")
	fs.BoolVar(&o.resize, "allow-resize", false, "allow supported native display resolution changes (restored on close)")
	fs.BoolVar(&o.cursor, "independent-cursor", false, "request independent native cursor metadata")
	fs.IntVar(&o.outputSize.X, "output-width", 0, "fixed output width, 0 original (with output-height)")
	fs.IntVar(&o.outputSize.Y, "output-height", 0, "fixed output height (with output-width)")
	fs.BoolVar(&o.gfx, "lossless-gfx", false, "always use exact Planar in negotiated GFX (default adaptive mixed visuals)")
	if err = cliconfig.Parse(fs, args); err != nil {
		return
	}
	if o.outputSize != (image.Point{}) {
		if _, e := frame.NewViewport(o.outputSize, o.outputSize); e != nil {
			return o, e
		}
		if o.resize {
			return o, errors.New("fixed output size is independent of allow-resize; choose one")
		}
	}
	if *protocol != "rdp" {
		return o, errors.New("RDP server requires protocol rdp")
	}
	if fs.NArg() != 0 || (o.cert == "") != (o.key == "") || !validIdentity(o.user, true) || !validIdentity(o.domain, true) {
		err = errors.New("provide -tls-cert and -tls-key together; username and domain must be valid")
		return
	}
	explicitInput := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "allow-input" {
			explicitInput = true
		}
	})
	o.noClipboard = !*allowClipboard
	if o.synthetic && (o.display != "" || explicitInput && *allowInput || o.resize || o.cursor) || o.viewOnly && (explicitInput && *allowInput || o.resize) {
		err = errors.New("synthetic has no native display/input/resize/cursor, and -view-only conflicts with input/resize")
		return
	}
	o.input = !o.synthetic && !o.viewOnly && *allowInput
	if o.handshake < time.Second || o.handshake > 30*time.Second {
		return o, errors.New("handshake-timeout must be 1s–30s")
	}
	if o.maxSession < time.Minute || o.maxSession > 24*time.Hour {
		return o, errors.New("max-session must be 1m–24h")
	}
	if _, _, err = net.SplitHostPort(o.listen); err != nil {
		return
	}
	o.requirePassword = o.passFile != "" || o.plaintext != ""
	if o.requirePassword && o.user == "" {
		o.user = "desktop"
	}
	if !o.requirePassword && (o.user != "" || o.domain != "") {
		return o, errors.New("username/domain require a password source")
	}
	if o.security != "tls" && o.security != "nla" && o.security != "auto" {
		return o, errors.New("security must be tls, nla or auto")
	}
	if o.security == "nla" && !o.requirePassword {
		return o, errors.New("NLA requires an application password")
	}

	return
}

func validIdentity(s string, empty bool) bool {
	return (empty || len(s) > 0) && len(s) <= 128 && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n")
}

func readPassword(file, plaintext string) ([]byte, error) {
	var b []byte
	if file != "" && plaintext != "" {
		return nil, errors.New("set password or password-file, not both")
	}
	if file != "" {
		f, err := os.Open(file)
		if err != nil {
			return nil, errors.New("cannot open password file")
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("password file must be a private regular file (chmod 600 on Unix)")
		}
		b, err = io.ReadAll(io.LimitReader(f, 1025))
		if err != nil || len(b) > 1024 {
			return nil, errors.New("cannot read bounded password file")
		}
		// Drop only the conventional single file line ending. Spaces matter.
		if len(b) > 0 && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
			if len(b) > 0 && b[len(b)-1] == '\r' {
				b = b[:len(b)-1]
			}
		}
	} else {
		b = []byte(plaintext)
	}
	if len(b) == 0 || len(b) > 128 || !utf8.Valid(b) || strings.ContainsAny(string(b), "\x00\r\n") {
		return nil, errors.New("password must contain 1–128 UTF-8 bytes without NUL or newline")
	}
	return b, nil
}

func passwordDigest(file, plaintext string) ([32]byte, error) {
	b, err := readPassword(file, plaintext)
	if err != nil {
		return [32]byte{}, err
	}
	defer clear(b)
	return sha256.Sum256(b), nil
}

func credentialAuthorizer(username, domainName string, password [32]byte) func(context.Context, *server.ConnInfo) error {
	user := sha256.Sum256([]byte(username))
	domain := sha256.Sum256([]byte(domainName))
	return func(_ context.Context, info *server.ConnInfo) error {
		if info == nil {
			return errors.New("authorization rejected")
		}
		u, d, p := sha256.Sum256([]byte(info.User)), sha256.Sum256([]byte(info.Domain)), sha256.Sum256([]byte(info.Password))
		// Equal-time fixed-size comparisons; all three checks are evaluated.
		match := subtle.ConstantTimeCompare(user[:], u[:]) &
			subtle.ConstantTimeCompare(domain[:], d[:]) &
			subtle.ConstantTimeCompare(password[:], p[:])
		if match != 1 {
			return errors.New("authorization rejected")
		}
		return nil
	}
}

func testPattern() (*memory.Desktop, error) {
	b, err := frame.New(640, 360, 0)
	if err != nil {
		return nil, err
	}
	for y := 0; y < b.Height; y++ {
		row := b.Row(y, 0, b.Width)
		for x := 0; x < b.Width; x++ {
			blue, green, red := byte(64), byte(38), byte(25)
			if x >= 40 && x < 600 && y >= 40 && y < 320 {
				blue, green, red = 222, 240, 245
			}
			if x >= 80 && x < 300 && y >= 90 && y < 270 {
				blue, green, red = 192, 120, 30
			}
			off := x * 4
			row[off], row[off+1], row[off+2], row[off+3] = blue, green, red, 255
		}
	}
	return memory.NewOwned(b)
}

// ownedView preserves authorized native interfaces and owns the underlying
// capture session. Capabilities are queried before enabling optional features.
type ownedView struct {
	desktop.Desktop
	session *godesktop.Session
	caps    desktop.Capabilities
}

func (v *ownedView) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return desktop.ReadPixels(ctx, v.Desktop)
}
func (v *ownedView) Close() error { return errors.Join(v.Desktop.Close(), v.session.Close()) }
func (v *ownedView) Input(ctx context.Context, event desktop.Event) error {
	if !v.caps.Input {
		return desktop.ErrUnsupportedInput
	}
	return v.Desktop.(desktop.InputSink).Input(ctx, event)
}
func (v *ownedView) TypeText(ctx context.Context, text string) error {
	if !v.caps.TextInput {
		return desktop.ErrUnsupportedInput
	}
	return v.Desktop.(desktop.TextSink).TypeText(ctx, text)
}
func (v *ownedView) ResetInput(ctx context.Context) error {
	if reset, ok := v.Desktop.(desktop.InputResetter); ok {
		return reset.ResetInput(ctx)
	}
	return nil
}
func (v *ownedView) Resize(ctx context.Context, size image.Point) error {
	if !v.caps.Resize {
		return errors.New("native resize unavailable")
	}
	r, ok := v.Desktop.(desktop.Resizer)
	if !ok {
		return desktop.ErrUnsupportedDisplayMode
	}
	return r.Resize(ctx, size)
}
func (v *ownedView) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if !v.caps.Cursor {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	return v.Desktop.(desktop.CursorSource).CursorSnapshot(ctx)
}
func openDesktop(ctx context.Context, o options) (desktop.Desktop, error) {
	if o.synthetic {
		d, e := testPattern()
		if e != nil || o.outputSize == (image.Point{}) {
			return d, e
		}
		defer d.Close()
		f, _, e := d.Snapshot(ctx)
		if e != nil {
			return nil, e
		}
		v, e := frame.NewViewport(f.Buffer.Bounds().Size(), o.outputSize)
		if e != nil {
			return nil, e
		}
		b, e := v.Render(f.Buffer)
		if e != nil {
			return nil, e
		}
		return memory.NewOwned(b.(*frame.Buffer))
	}
	opts := []godesktop.Option{godesktop.WithBackend(o.backend)}
	if o.display != "" {
		opts = append(opts, godesktop.WithDisplay(o.display))
	}
	if o.input {
		opts = append(opts, godesktop.WithInput())
	}
	if o.input && !o.noClipboard {
		opts = append(opts, godesktop.WithClipboard())
	}
	if o.resize {
		opts = append(opts, godesktop.WithResize())
	}
	if o.cursor {
		opts = append(opts, godesktop.WithSeparateCursor())
	}
	s, err := godesktop.Open(ctx, opts...)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (desktop.Desktop, error) { s.Close(); return nil, err }
	caps, err := s.Capabilities(ctx)
	if err != nil {
		return fail(err)
	}
	if o.input && !caps.Input {
		return fail(errors.New("native input permission/capability unavailable; use -view-only for capture only"))
	}
	if o.resize && !caps.Resize {
		return fail(errors.New("native resize capability unavailable"))
	}
	if o.cursor && !caps.Cursor {
		return fail(errors.New("independent cursor capability unavailable"))
	}
	v, err := s.AttachViewport(o.input, o.outputSize)
	if err != nil {
		return fail(err)
	}
	return &ownedView{Desktop: v, session: s, caps: caps}, nil
}

type preauthKey struct{}
type connectionState struct {
	stop    func() bool
	desktop desktop.Desktop
}

// DesktopServerOptions 配置 RDP 监听器和每个连接使用的桌面。
type DesktopServerOptions struct {
	Certificate                                                          tls.Certificate
	Username, Domain, Password, Security                                 string
	MaxViewers                                                           int
	FrameInterval, HandshakeTimeout, MaxSession                          time.Duration
	AllowInput, AllowClipboard, AllowResize, SeparateCursor, LosslessGFX bool
	OpenDesktop                                                          func(context.Context) (desktop.Desktop, error)
	// Optional hardware/video factories; unavailable or rejected peers retain
	// the normal progressive/planar graphics path.
	AVC420Encoder  h264.EncoderFactory
	AVC444Encoder  h264.YCbCrEncoderFactory
	PreferAVC444V2 bool
}

// DesktopServer 持有 RDP 连接配置和应用凭据。
type DesktopServer struct {
	server                       *server.Server
	authenticator                *nla.PasswordAuthenticator
	maxViewers                   int
	handshakeTimeout, maxSession time.Duration
}

// NewDesktopServer 创建用于独立桌面视图的 RDP 服务。
func NewDesktopServer(o DesktopServerOptions) (*DesktopServer, error) {
	// 1. 校验 RDP 账户和安全模式，加载应用密码。
	if !validIdentity(o.Username, o.Password == "") || !validIdentity(o.Domain, true) {
		return nil, errors.New("RDP username and domain must be valid")
	}
	if o.Security != "tls" && o.Security != "nla" && o.Security != "auto" {
		return nil, errors.New("RDP security must be tls, nla or auto")
	}
	if o.Security == "nla" && o.Password == "" {
		return nil, errors.New("RDP NLA requires an application password")
	}
	openDesktop := o.OpenDesktop
	if openDesktop == nil {
		return nil, errors.New("RDP requires a desktop opener")
	}
	var authenticate server.Authenticator
	var nlaAuth *nla.PasswordAuthenticator
	var authorize func(context.Context, *server.ConnInfo) error
	if o.Password != "" {
		secret, err := readPassword("", o.Password)
		if err != nil {
			return nil, err
		}
		defer clear(secret)
		authorize = credentialAuthorizer(o.Username, o.Domain, sha256.Sum256(secret))
		if o.Security != "tls" {
			nlaAuth, err = nla.NewPasswordAuthenticator(o.Username, o.Domain, string(secret))
			if err != nil {
				return nil, err
			}
			authenticate = nlaAuth
		}
	}
	if o.MaxViewers == 0 {
		o.MaxViewers = 8
	}
	if o.HandshakeTimeout == 0 {
		o.HandshakeTimeout = 15 * time.Second
	}
	if o.MaxSession == 0 {
		o.MaxSession = time.Hour
	}

	// 2. 配置连接授权、桌面和剪贴板。
	cfg := server.ServerConfig{
		MaxViewers:    o.MaxViewers,
		FrameInterval: o.FrameInterval,
		RequireNLA:    o.Security == "nla",
		NLA:           authenticate,
		TLSConfig:     &tls.Config{Certificates: []tls.Certificate{o.Certificate}, MinVersion: tls.VersionTLS12},
		Authorize: func(ctx context.Context, info *server.ConnInfo) error {
			if authorize != nil {
				if err := authorize(ctx, info); err != nil {
					return err
				}
			}
			if !ctx.Value(preauthKey{}).(*connectionState).stop() {
				return errors.New("authorization deadline expired")
			}
			return nil
		},
		Open: func(ctx context.Context, _ *server.ConnInfo) (desktop.Desktop, error) {
			d, err := openDesktop(ctx)
			if err == nil {
				ctx.Value(preauthKey{}).(*connectionState).desktop = d
			}
			return d, err
		},
		AllowInput:          o.AllowInput,
		AllowResize:         o.AllowResize,
		SeparateCursor:      o.SeparateCursor,
		LosslessGFX:         o.LosslessGFX,
		AVC420Encoder:       o.AVC420Encoder,
		AVC444Encoder:       o.AVC444Encoder,
		PreferAVC444V2:      o.PreferAVC444V2,
		AllowImageClipboard: o.AllowClipboard,
	}
	if o.AllowClipboard {
		cfg.TextClipboard = func(ctx context.Context, _ *server.ConnInfo) (server.Clipboard, error) {
			d := ctx.Value(preauthKey{}).(*connectionState).desktop
			if v, ok := d.(*ownedView); ok {
				if !v.caps.Clipboard {
					return server.Clipboard{}, nil
				}
				d = v.Desktop
			}
			source, _ := d.(desktop.ClipboardSource)
			sink, _ := d.(desktop.ClipboardSink)
			return server.Clipboard{Source: source, Sink: sink}, nil
		}
	}
	s, err := server.NewServer(cfg)
	if err != nil {
		if nlaAuth != nil {
			nlaAuth.Close()
		}
		return nil, err
	}
	return &DesktopServer{server: s, authenticator: nlaAuth, maxViewers: o.MaxViewers, handshakeTimeout: o.HandshakeTimeout, maxSession: o.MaxSession}, nil
}

// Close 清理 NLA 凭据，在监听器退出后调用。
func (s *DesktopServer) Close() {
	// 1. 清理当前服务的密码验证器。
	if s.authenticator != nil {
		s.authenticator.Close()
	}
}

// Serve 接收 RDP 连接，在取消时关闭监听器并等待连接退出。
func (s *DesktopServer) Serve(parent context.Context, ln net.Listener) error {
	// 1. 管理监听器和连接的生命周期。
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	defer ln.Close()
	slots := make(chan struct{}, s.maxViewers)
	var tasks sync.WaitGroup
	defer func() { cancel(); tasks.Wait() }()

	// 2. 在连接限额内处理客户端握手和桌面会话。
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			tasks.Go(func() {
				defer func() { <-slots }()
				defer conn.Close()
				sessionCtx, cancel := context.WithTimeout(ctx, s.maxSession)
				defer cancel()
				timer := time.AfterFunc(s.handshakeTimeout, func() { conn.Close() })
				defer timer.Stop()
				sessionCtx = context.WithValue(sessionCtx, preauthKey{}, &connectionState{stop: timer.Stop})
				_ = s.server.ServeConn(sessionCtx, conn)
			})
		default:
			conn.Close()
		}
	}
}

// Run 运行独立的 RDP 服务或生成证书。
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	// 1. 读取命令参数和 RDP TLS 身份。
	if len(args) > 0 && args[0] == "cert" {
		return generateCertificate(args[1:], stdout, stderr)
	}
	o, err := parse(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(o.listen)
	cert, err := LoadCertificate(host, o.cert, o.key)
	if err != nil {
		return err
	}
	password := o.plaintext
	if o.passFile != "" {
		secret, err := readPassword(o.passFile, o.plaintext)
		if err != nil {
			return err
		}
		password = string(secret)
		clear(secret)
	}

	// 2. 准备连接服务并启动监听。
	s, err := NewDesktopServer(DesktopServerOptions{
		Certificate: cert, Username: o.user, Domain: o.domain, Password: password, Security: o.security,
		MaxViewers: 1, HandshakeTimeout: o.handshake, MaxSession: o.maxSession,
		AllowInput: o.input, AllowClipboard: o.input && !o.noClipboard, AllowResize: o.resize,
		SeparateCursor: o.cursor, LosslessGFX: o.gfx,
		OpenDesktop: func(ctx context.Context) (desktop.Desktop, error) { return openDesktop(ctx, o) },
	})
	if err != nil {
		return err
	}
	defer s.Close()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", o.listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	mode := "native read-only"
	if o.synthetic {
		mode = "synthetic read-only"
	} else if o.input {
		mode = "native control requested (clipboard if supported)"
	}
	authMode := "no password configured"
	if o.requirePassword {
		authMode = "TLS Client Info password authentication"
	}
	if s.authenticator != nil {
		if o.security == "nla" {
			authMode = "CredSSP NTLMv2 (required)"
		} else {
			authMode = "CredSSP NTLMv2 preferred; TLS password fallback allowed"
		}
	}
	if _, err := fmt.Fprintf(stdout, "RDP listening: %s\nCertificate SHA256: %s\nMode: %s (%s)\n", ln.Addr(), strings.TrimPrefix(CertificateFingerprint(cert), "SHA256:"), mode, authMode); err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

func (v *ownedView) ScrollCapabilities() desktop.ScrollUnit {
	if !v.caps.Input {
		return 0
	}
	return desktop.ScrollCapabilities(v.Desktop)
}
