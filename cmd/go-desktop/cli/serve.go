package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/desktop"
	corecli "github.com/VaalaCat/go-desktop/internal/cli"
	rdpcli "github.com/VaalaCat/go-desktop/protocol/rdp/cli"
	rdpserver "github.com/VaalaCat/go-desktop/protocol/rdp/server"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/spf13/cobra"
)

const (
	defaultHTTPPort = "6080"
	defaultVNCPort  = "5900"
	defaultRDPPort  = "3389"
	defaultBindHost = "0.0.0.0"
)

type serveOptions struct {
	protocol, http, vncListen, rdpListen                   string
	password, vncPassword, rdpPassword, username           string
	tlsCert, tlsKey, webDir, backend, display, rdpSecurity string
	rdpVideo                                               string
	synthetic, viewOnly, explicitVNCPassword               bool
	width, height                                          int
	fps                                                    float64
}

func newServeCommand() *cobra.Command {
	var opt serveOptions
	cmd := &cobra.Command{
		Use: "serve", Short: "Share one desktop through Web, VNC, and RDP",
		Long: "Share the local desktop through Web, VNC, and RDP. Use --synthetic for an interactive demo without local desktop access.\nListeners are open on all IPv4 interfaces by default. Without a password, anyone who can reach them can connect.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// 1. 仅当协议没有显式密码参数时，使用通用密码。
			opt.explicitVNCPassword = cmd.Flags().Changed("vnc-password")
			if !opt.explicitVNCPassword {
				opt.vncPassword = opt.password
			}
			if !cmd.Flags().Changed("rdp-password") {
				opt.rdpPassword = opt.password
			}
			return serveDesktop(cmd.Context(), opt, cmd.OutOrStdout())
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opt.protocol, "protocol", "all", "desktop protocol: all, vnc (rfb), or rdp")
	flags.BoolVar(&opt.synthetic, "synthetic", false, "share an interactive synthetic desktop instead of the local desktop")
	flags.StringVar(&opt.http, "http", net.JoinHostPort(defaultBindHost, defaultHTTPPort), "Web listen address (empty disables Web)")
	flags.StringVar(&opt.vncListen, "vnc-listen", net.JoinHostPort(defaultBindHost, defaultVNCPort), "TCP VNC listen address (empty disables TCP VNC)")
	flags.StringVar(&opt.rdpListen, "rdp-listen", net.JoinHostPort(defaultBindHost, defaultRDPPort), "TCP RDP listen address (empty disables RDP)")
	flags.StringVar(&opt.password, "password", "", "shared VNC/Web and RDP password (empty means no password)")
	flags.StringVar(&opt.vncPassword, "vnc-password", "", "override the VNC/Web password (1–8 bytes)")
	flags.StringVar(&opt.rdpPassword, "rdp-password", "", "override the RDP password")
	flags.StringVar(&opt.username, "username", "desktop", "RDP application username")
	flags.BoolVar(&opt.viewOnly, "view-only", false, "disable remote input and clipboard")
	flags.StringVar(&opt.tlsCert, "tls-cert", "", "PEM certificate for RDP and HTTPS (RDP generates one if unset)")
	flags.StringVar(&opt.tlsKey, "tls-key", "", "PEM private key for --tls-cert")
	flags.StringVar(&opt.webDir, "web-dir", "", "serve Web assets from this directory instead of the embedded assets")
	flags.StringVar(&opt.backend, "backend", "auto", "local capture backend")
	flags.StringVar(&opt.display, "display", "", "local display ID (empty selects the default display)")
	flags.IntVar(&opt.width, "width", 1280, "synthetic desktop width")
	flags.IntVar(&opt.height, "height", 720, "synthetic desktop height")
	flags.Float64Var(&opt.fps, "fps", 30, "capture frames per second")
	flags.StringVar(&opt.rdpSecurity, "rdp-security", "auto", "RDP security: auto, tls, or nla")
	flags.StringVar(&opt.rdpVideo, "rdp-video", "auto", "RDP photo/video encoding: auto (verified hardware AVC420), avc444 (verified hardware dual-view), off (progressive/planar)")
	return cmd
}

// serveDesktop 启动共享桌面和各网络监听器，任一监听器退出时停止服务。
func serveDesktop(parent context.Context, opt serveOptions, stdout io.Writer) error {
	// 1. 选择协议和监听地址，校验密码与 TLS 配置。
	switch opt.protocol {
	case "all":
	case "vnc", "rfb":
		opt.rdpListen = ""
	case "rdp":
		opt.vncListen = ""
	default:
		return errors.New("--protocol must be all, vnc (rfb), or rdp")
	}
	nativeWeb := opt.protocol == "all" && opt.http != ""
	serveVNC := opt.protocol != "rdp" && (opt.vncListen != "" || opt.http != "")
	if !serveVNC && opt.rdpListen == "" {
		return errors.New("enable at least one listener for a desktop protocol: Web VNC, TCP VNC, or TCP RDP")
	}
	if serveVNC && opt.vncPassword != "" {
		if err := corecli.ValidateVNCPassword(opt.vncPassword); err != nil {
			if !nativeWeb || opt.vncListen != "" || opt.explicitVNCPassword {
				return fmt.Errorf("VNC: %w; use --vnc-password to override --password", err)
			}
			serveVNC = false
		}
	}
	if (opt.tlsCert == "") != (opt.tlsKey == "") {
		return errors.New("--tls-cert and --tls-key must be supplied together")
	}
	if !(opt.fps > 0 && opt.fps <= 120) {
		return errors.New("--fps must be in (0, 120]")
	}
	frameInterval := time.Duration(float64(time.Second) / opt.fps)
	if frameInterval <= 0 {
		return errors.New("--fps is too small to represent the frame interval")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	webListener, err := listenDesktop(ctx, opt.http, defaultHTTPPort)
	if err != nil {
		return fmt.Errorf("Web listener: %w", err)
	}
	if webListener != nil {
		defer webListener.Close()
	}
	vncListener, err := listenDesktop(ctx, opt.vncListen, defaultVNCPort)
	if err != nil {
		return fmt.Errorf("VNC listener: %w", err)
	}
	if vncListener != nil {
		defer vncListener.Close()
	}
	rdpListener, err := listenDesktop(ctx, opt.rdpListen, defaultRDPPort)
	if err != nil {
		return fmt.Errorf("RDP listener: %w", err)
	}
	if rdpListener != nil {
		defer rdpListener.Close()
	}

	lan := lanIPv4()
	var certificate tls.Certificate
	info := desktopInfo{Mode: "native", ViewOnly: opt.viewOnly}
	var webPassword string
	switch opt.protocol {
	case "all":
		info.Protocol, info.WSPath = "native", "/vnc"
		info.AuthPath, info.SessionPath, info.PreviewPath = "/api/auth", "/session", "/session/preview"
		webPassword = opt.password
		if webPassword == "" {
			webPassword = opt.vncPassword
		}
	case "vnc", "rfb":
		info.Protocol, info.WSPath, webPassword = "rfb", "/vnc", opt.vncPassword
	case "rdp":
		info.Protocol = "rdp"
	}
	info.PasswordRequired = webPassword != ""
	if info.PasswordRequired {
		info.AuthPath = "/api/auth"
	}
	if opt.tlsCert != "" || rdpListener != nil {
		host, _, _ := net.SplitHostPort(opt.rdpListen)
		if ip := net.ParseIP(host); host == "" || ip.IsUnspecified() {
			host = "localhost"
			if lan != "" {
				host = lan
			}
		}
		certificate, err = rdpcli.LoadCertificate(host, opt.tlsCert, opt.tlsKey)
		if err != nil {
			return err
		}
	}

	// 2. 打开一份桌面采集，按协议分配视图。
	openOptions := []godesktop.Option{godesktop.WithFPS(opt.fps)}
	if opt.synthetic {
		info.Mode = "synthetic"
		openOptions = append(openOptions, godesktop.WithProvider(syntheticProvider{width: opt.width, height: opt.height, frameInterval: frameInterval}))
	} else {
		openOptions = append(openOptions, godesktop.WithBackend(opt.backend), godesktop.WithOptionalCapabilities())
		if opt.display != "" {
			openOptions = append(openOptions, godesktop.WithDisplay(opt.display))
		}
	}
	if !opt.viewOnly {
		openOptions = append(openOptions, godesktop.WithInput(), godesktop.WithClipboard())
		if !opt.synthetic {
			openOptions = append(openOptions, godesktop.WithResize())
		}
	}
	var sess *godesktop.Session
	var rdpPlanar h264.YCbCrEncoderFactory
	rdpGraphics := "adaptive progressive / planar"
	switch opt.rdpVideo {
	case "", "auto", "avc444", "off":
	default:
		return errors.New("--rdp-video must be auto, avc444, or off")
	}
	if rdpListener != nil && !opt.synthetic && opt.rdpVideo != "off" {
		// Probe a private synthetic picture, not user desktop content. Hardware
		// availability alone is insufficient for the RDP packed color convention.
		var probeErr error
		rdpPlanar, probeErr = hwcodec.VerifiedYCbCrEncoderFactory(ctx, hwcodec.Options{FPS: opt.fps, Bitrate: 4_000_000})
		if probeErr != nil {
			rdpGraphics += " (hardware range probe unavailable)"
		} else {
			rdpGraphics = "adaptive hardware AVC420 / planar"
			if opt.rdpVideo == "avc444" {
				rdpGraphics = "adaptive hardware AVC444 / AVC420 / planar"
			}
		}
	}
	var rdp444 h264.YCbCrEncoderFactory
	if opt.rdpVideo == "avc444" {
		rdp444 = rdpPlanar
	}
	var rdpServer *rdpcli.DesktopServer
	if rdpListener != nil {
		info.RDPPort = rdpListener.Addr().(*net.TCPAddr).Port
		info.RDPUsername = opt.username
		info.RDPFingerprint = rdpcli.CertificateFingerprint(certificate)
		rdpServer, err = rdpcli.NewDesktopServer(rdpcli.DesktopServerOptions{
			Certificate: certificate, Username: opt.username, Password: opt.rdpPassword, Security: opt.rdpSecurity,
			AllowInput: !opt.viewOnly, AllowClipboard: !opt.viewOnly,
			FrameInterval:  frameInterval,
			AVC420Encoder:  rdpserver.AVC420FromYCbCr(rdpPlanar),
			AVC444Encoder:  rdp444,
			PreferAVC444V2: rdp444 != nil,
			OpenDesktop:    func(context.Context) (desktop.Desktop, error) { return sess.Attach(!opt.viewOnly) },
		})
		if err != nil {
			return err
		}
		defer rdpServer.Close()
	}
	sess, err = godesktop.Open(ctx, openOptions...)
	if err != nil {
		return fmt.Errorf("open %s desktop: %w", info.Mode, err)
	}
	defer sess.Close()
	captureView, err := sess.Attach(false)
	if err != nil {
		return err
	}
	defer captureView.Close()
	firstFrame, captureChanged, err := desktop.ReadPixels(ctx, captureView)
	if err != nil {
		return fmt.Errorf("read desktop size: %w", err)
	}
	var vncServer *rfb.Server
	if serveVNC {
		view, err := sess.Attach(!opt.viewOnly)
		if err != nil {
			return err
		}
		defer view.Close()
		vncServer = newDesktopVNCServer(view, info.Mode, opt.vncPassword, opt.viewOnly)
	}
	if vncListener != nil {
		info.VNCPort = vncListener.Addr().(*net.TCPAddr).Port
	}
	var webTLS *tls.Config
	webScheme := "http"
	if opt.tlsCert != "" && webListener != nil {
		webTLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
		webScheme = "https"
	}

	// 3. 报告实际监听地址并运行已启用的服务。
	var summary strings.Builder
	size := firstFrame.Buffer.Bounds().Size()
	fmt.Fprintf(&summary, "Sharing %s desktop (%dx%d, view-only=%t)\n", info.Mode, size.X, size.Y, opt.viewOnly)
	for _, endpoint := range []struct {
		name, scheme string
		listener     net.Listener
	}{{"Web", webScheme, webListener}, {"VNC", "vnc", vncListener}, {"RDP", "rdp", rdpListener}} {
		if endpoint.listener == nil {
			continue
		}
		addr := endpoint.listener.Addr().(*net.TCPAddr)
		fmt.Fprintf(&summary, "%s listening: %s://%s", endpoint.name, endpoint.scheme, addr)
		if lan != "" && addr.IP.IsUnspecified() && addr.IP.To4() != nil {
			fmt.Fprintf(&summary, " (LAN: %s://%s:%d)", endpoint.scheme, lan, addr.Port)
		}
		fmt.Fprintln(&summary)
	}
	if rdpListener != nil {
		fmt.Fprintln(&summary, "RDP certificate:", info.RDPFingerprint)
		fmt.Fprintln(&summary, "RDP graphics:", rdpGraphics)
	}
	if nativeWeb && !serveVNC {
		fmt.Fprintln(&summary, "VNC WebSocket disabled: set --vnc-password to enable VNC with a separate password")
	}
	switch {
	case (!serveVNC || opt.vncPassword == "") && (!nativeWeb || webPassword == "") && (rdpListener == nil || opt.rdpPassword == ""):
		fmt.Fprintln(&summary, "Auth: none (pass --password to require authentication)")
	default:
		if serveVNC && opt.vncPassword == "" {
			fmt.Fprintln(&summary, "VNC auth: none (pass --vnc-password to require authentication)")
		}
		if nativeWeb && webPassword == "" {
			fmt.Fprintln(&summary, "Web auth: none (pass --password to require authentication)")
		}
		if rdpListener != nil && opt.rdpPassword == "" {
			fmt.Fprintln(&summary, "RDP auth: none (pass --rdp-password to require authentication)")
		}
	}
	if _, err := io.WriteString(stdout, summary.String()); err != nil {
		return err
	}
	var tasks sync.WaitGroup
	finished := make(chan error, 4)
	defer func() { cancel(); tasks.Wait() }()
	if !opt.synthetic {
		tasks.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-captureChanged:
				}
				_, changed, err := desktop.ReadPixels(ctx, captureView)
				if err != nil {
					if ctx.Err() == nil {
						finished <- fmt.Errorf("native desktop capture stopped: %w", err)
					}
					return
				}
				captureChanged = changed
			}
		})
	}
	if webListener != nil {
		tasks.Go(func() {
			finished <- serveWeb(ctx, webListener, webTLS, vncServer, sess, info, opt.webDir, webPassword, opt.fps)
		})
	}
	if vncListener != nil {
		tasks.Go(func() { finished <- serveTCPVNC(ctx, vncListener, vncServer) })
	}
	if rdpListener != nil {
		tasks.Go(func() { finished <- rdpServer.Serve(ctx, rdpListener) })
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-finished:
		return err
	}
}

// newDesktopVNCServer 配置 Web 和 TCP VNC 共用的桌面服务。
func newDesktopVNCServer(view desktop.Source, mode, password string, viewOnly bool) *rfb.Server {
	// 1. 根据启动选项开启认证和输入，根据客户端协商开启 JPEG。
	return rfb.NewServer(view, rfb.ServerConfig{
		AllowNone:      password == "",
		VNCPassword:    password,
		Name:           "go-desktop " + mode,
		ReadOnly:       viewOnly,
		AllowTypeText:  !viewOnly,
		AllowClipboard: !viewOnly,
		AllowJPEG:      true,
	})
}

// listenDesktop 绑定指定地址；默认端口已占用时保留主机地址并自动选端口。
func listenDesktop(ctx context.Context, address, defaultPort string) (net.Listener, error) {
	// 1. 解析地址并选择监听网络。
	if address == "" {
		return nil, nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	network := "tcp"
	if net.ParseIP(host).To4() != nil {
		network = "tcp4"
	}
	// 2. 仅在默认端口已被占用时重新绑定。
	cfg := net.ListenConfig{}
	ln, err := cfg.Listen(ctx, network, address)
	const wsaAddressInUse = syscall.Errno(10048)
	if port == defaultPort && (errors.Is(err, syscall.EADDRINUSE) || runtime.GOOS == "windows" && errors.Is(err, wsaAddressInUse)) {
		return cfg.Listen(ctx, network, net.JoinHostPort(host, "0"))
	}
	return ln, err
}

func lanIPv4() string {
	addresses, _ := net.InterfaceAddrs()
	for _, address := range addresses {
		if ip, ok := address.(*net.IPNet); ok && ip.IP.To4() != nil && ip.IP.IsGlobalUnicast() {
			return ip.IP.String()
		}
	}
	return ""
}

func serveTCPVNC(ctx context.Context, listener net.Listener, server *rfb.Server) error {
	// 1. 在服务停止时关闭监听器和活跃连接。
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	var viewers sync.WaitGroup
	defer func() { cancel(); viewers.Wait() }()
	// 2. 将连接交给共享的 VNC 服务。
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		viewers.Go(func() { _ = server.ServeConn(ctx, conn) })
	}
}
