package cli

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/transport/websocket"
)

type desktopInfo struct {
	Mode             string `json:"mode"`
	Protocol         string `json:"protocol"`
	ViewOnly         bool   `json:"view_only"`
	PasswordRequired bool   `json:"password_required"`
	AuthPath         string `json:"auth_path"`
	SessionPath      string `json:"session_path"`
	PreviewPath      string `json:"preview_path"`
	WSPath           string `json:"ws_path"`
	VNCPort          int    `json:"vnc_port"`
	RDPPort          int    `json:"rdp_port"`
	RDPUsername      string `json:"rdp_username"`
	RDPFingerprint   string `json:"rdp_fingerprint"`
}

// serveWeb 运行桌面 Web 页面、服务信息和 VNC WebSocket。
func serveWeb(parent context.Context, listener net.Listener, tlsConfig *tls.Config, vnc *rfb.Server, sess *godesktop.Session, info desktopInfo, webDir, password string, fps float64) error {
	// 1. 挂载 Web 资源和服务信息。
	ctx, cancel := context.WithCancel(parent)
	mux := http.NewServeMux()
	mux.Handle("/", webFiles(webDir))
	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(info)
	})

	// 2. 跟踪不再由 HTTP 服务持有的升级连接。
	var webViewers sync.WaitGroup
	var viewersMu sync.Mutex
	trackWebSocket := func(handle http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			viewersMu.Lock()
			if ctx.Err() != nil {
				viewersMu.Unlock()
				http.Error(w, "Server is shutting down", http.StatusServiceUnavailable)
				return
			}
			webViewers.Add(1)
			viewersMu.Unlock()
			defer webViewers.Done()
			if !sameOrigin(r) {
				http.Error(w, "WebSocket origin does not match this server", http.StatusForbidden)
				return
			}
			handle(w, r)
		}
	}
	if info.WSPath != "" {
		mux.HandleFunc("GET "+info.WSPath, trackWebSocket(func(w http.ResponseWriter, r *http.Request) {
			if vnc == nil {
				http.Error(w, "VNC WebSocket is disabled; configure --vnc-password", http.StatusServiceUnavailable)
				return
			}
			conn, err := websocket.Accept(ctx, w, r, nil)
			if err == nil {
				_ = vnc.ServeConn(ctx, conn)
			}
		}))
	}
	var auth *webAuth
	if info.PasswordRequired {
		auth = newWebAuth(password)
		mux.HandleFunc("POST "+info.AuthPath, auth.login)
	}
	if info.SessionPath != "" {
		native := newWebDesktop(ctx, sess, auth, info.ViewOnly, info.Mode == "synthetic", fps)
		mux.HandleFunc("GET "+info.SessionPath, trackWebSocket(native.serveSession))
		mux.HandleFunc("GET "+info.PreviewPath, trackWebSocket(native.servePreview))
	}
	defer func() {
		viewersMu.Lock()
		cancel()
		viewersMu.Unlock()
		webViewers.Wait()
	}()

	// 3. 运行 HTTP 或 HTTPS，随服务一起退出。
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { server.Close() })
	defer stop()
	if tlsConfig != nil {
		listener = tls.NewListener(listener, tlsConfig)
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == scheme && strings.EqualFold(u.Host, r.Host)
}

func webFiles(webDir string) http.Handler {
	if webDir != "" {
		return http.FileServer(http.Dir(webDir))
	}
	assets, ok := embeddedWebFS()
	if !ok {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><html lang="en"><meta charset="utf-8"><title>go-desktop</title><h1>go-desktop</h1><p>This binary does not include the Web viewer. Run <code>bash scripts/build-web.sh</code> and start the server with <code>--web-dir dist/web</code>, or run <code>bash scripts/build-release.sh</code> for a single binary with the viewer embedded.</p></html>`)
		})
		return mux
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(assets))
	mux.HandleFunc("GET /go-desktop-browser.wasm", func(w http.ResponseWriter, r *http.Request) {
		f, err := assets.Open("go-desktop-browser.wasm.gz")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		serveWASM(w, r, f)
	})
	return mux
}

func serveWASM(w http.ResponseWriter, r *http.Request, f fs.File) {
	w.Header().Set("Content-Type", "application/wasm")
	w.Header().Set("Vary", "Accept-Encoding")
	if acceptsGzip(r.Header.Values("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		if stat, err := f.Stat(); err == nil {
			w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
		}
		if r.Method != http.MethodHead {
			io.Copy(w, f)
		}
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	decoded, err := gzip.NewReader(f)
	if err != nil {
		http.Error(w, "Cannot decompress embedded WebAssembly", http.StatusInternalServerError)
		return
	}
	defer decoded.Close()
	io.Copy(w, decoded)
}

func acceptsGzip(headers []string) bool {
	for _, value := range headers {
		for coding := range strings.SplitSeq(value, ",") {
			name, param, _ := strings.Cut(coding, ";")
			if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
				continue
			}
			quality, ok := strings.CutPrefix(strings.TrimSpace(param), "q=")
			if !ok {
				return true
			}
			q, err := strconv.ParseFloat(quality, 64)
			return err == nil && q > 0 && q <= 1
		}
	}
	return false
}
